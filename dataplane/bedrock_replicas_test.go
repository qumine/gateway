package dataplane

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qumine/gateway/routing"
)

// TestBedrockReplicas runs the experimental topology entirely on loopback.
func TestBedrockReplicas(t *testing.T) {
	type world struct {
		host  string
		sdp   *sdpBackend
		media *net.UDPConn
	}
	newWorld := func(host string) world {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return world{host, newSDPBackend(t), c}
	}
	play, other := newWorld("play.example.com"), newWorld("other.example.com")

	type replica struct {
		addr      netip.AddrPort
		plane     *Dataplane
		stop      context.CancelFunc
		upstreams chan net.Conn
		done      chan struct{}
	}
	start := func(port int32) *replica {
		input := func(w world) routing.Input {
			return bedrockInput(port, w.sdp.srv.Listener.Addr().(*net.TCPAddr).Port, w.media.LocalAddr().(*net.UDPAddr).Port)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ip := netip.MustParseAddr("127.0.0.1")
		r := &replica{netip.AddrPortFrom(ip, uint16(port)), nil, cancel, make(chan net.Conn, 8), make(chan struct{})}
		log := slog.New(slog.DiscardHandler)
		hooks := &fakeHooks{}
		r.plane = New(Options{BindAddress: ip.String(), ShutdownTimeout: 10 * time.Second, Log: log,
			Java: JavaOptions{Hooks: hooks, Log: log},
			Bedrock: BedrockOptions{Hooks: hooks, Log: log, AdvertiseAddresses: []netip.Addr{ip}, AdvertisePort: uint16(port),
				DialUDP: func(ctx context.Context, address string) (net.Conn, error) {
					c, err := (&net.Dialer{}).DialContext(ctx, "udp", address)
					if err == nil {
						r.upstreams <- c
					}
					return c, err
				}}})
		r.plane.Apply(twoBedrockWorlds(t, input(play), input(other)))
		r.plane.SetServing(time.Now().Add(time.Hour))
		go func() {
			defer close(r.done)
			if err := r.plane.Run(ctx); err != nil {
				t.Error(err)
			}
		}()
		t.Cleanup(func() {
			cancel()
			for {
				select {
				case c := <-r.upstreams:
					c.Close()
				case <-r.done:
					return
				}
			}
		})
		waitChanged(t, r.plane, "replica bind", func() bool { err, ok := r.plane.Binds()[port]; return ok && err == nil })
		return r
	}
	a, b := start(freeBedrockPort(t)), start(freeBedrockPort(t))
	// One public TCP socket. Force a fresh connection for each offer and
	// alternate targets independently of Host and the client's source IP.
	var draining atomic.Bool
	var next atomic.Uint32
	front := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		target := b
		if !draining.Load() && next.Add(1)%2 == 1 {
			target = a
		}
		p.Out.URL.Scheme, p.Out.URL.Host = "http", target.addr.String()
	}})
	defer front.Close()

	type client struct {
		world  world
		socket *net.UDPConn
		ice    []byte
	}
	join := func(w world, owner *replica, id string) client {
		t.Helper()
		w.sdp.mu.Lock()
		w.sdp.answer = strings.Replace(strings.Join(answerLines, "\r\n")+"\r\n", "SrvUfragXyZ1", id, 1)
		w.sdp.mu.Unlock()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, front.URL+"/v1/join/"+id, strings.NewReader(offer))
		if err != nil {
			t.Fatal(err)
		}
		req.Host, req.Close = w.host, true
		req.Header.Set("Content-Type", "application/sdp")
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		answer := string(body)
		if err != nil || res.StatusCode != http.StatusOK || !strings.Contains(answer, "a=ice-ufrag:"+id+"\r\n") || strings.Count(answer, "a=candidate:") != 1 {
			t.Fatalf("%s: %d %q %v", id, res.StatusCode, answer, err)
		}
		_, line, _ := strings.Cut(answer, "a=candidate:")
		fields := strings.Fields(line)
		if len(fields) < 8 {
			t.Fatal(answer)
		}
		addr, err := netip.ParseAddrPort(net.JoinHostPort(fields[4], fields[5]))
		if err != nil || addr != owner.addr {
			t.Fatalf("%s candidate %v, want %v", id, addr, owner.addr)
		}
		c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(addr))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		t.Logf("%s %s via %s -> %s", id, w.host, c.LocalAddr(), addr)
		return client{w, c, bindingRequest(id + ":Cl1E")}
	}
	roundTrip := func(c client, data []byte) {
		t.Helper()
		buf := make([]byte, 2048)
		if _, err := c.socket.Write(data); err != nil {
			t.Fatal(err)
		}
		m := c.world.media
		_ = m.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, from, err := m.ReadFromUDP(buf)
		if err != nil || string(buf[:n]) != string(data) {
			t.Fatalf("%s backend got %q: %v", c.world.host, buf[:n], err)
		}
		reply := c.world.host + string(data)
		if _, err = m.WriteToUDP([]byte(reply), from); err != nil {
			t.Fatal(err)
		}
		_ = c.socket.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, err = c.socket.Read(buf)
		if err != nil || string(buf[:n]) != reply {
			t.Fatalf("%s client got %q: %v", c.world.host, buf[:n], err)
		}
	}

	one, two := join(play, a, "PlayOne"), join(other, b, "OtherTwo")
	// Send A's check to B from the same tuple that will bind to OtherTwo.
	// If B accepts it, the subsequent exchange reaches the wrong world.
	if _, err := two.socket.Write(one.ice); err != nil {
		t.Fatal(err)
	}
	roundTrip(two, two.ice)
	roundTrip(one, one.ice)
	three, four := join(other, a, "OtherThree"), join(play, b, "PlayFour")
	roundTrip(four, four.ice)
	roundTrip(three, three.ice)

	draining.Store(true)
	a.plane.Apply(&routing.Snapshot{})
	waitChanged(t, a.plane, "A signaling withdrawal", func() bool { return len(a.plane.Binds()) == 0 })
	if conn, err := net.DialTimeout("tcp", a.addr.String(), time.Second); err == nil {
		conn.Close()
		t.Fatal("A still accepts signaling")
	}
	a.stop()
	five := join(play, b, "PlayFive")
	roundTrip(one, []byte("A play during drain"))
	roundTrip(five, five.ice)
	roundTrip(two, []byte("B other"))
	roundTrip(three, []byte("A other during drain"))
	roundTrip(four, []byte("B play"))
	// End both upstream reads deterministically instead of waiting for
	// the production idle sweep. Run must finish before its hard deadline.
	for range 2 {
		select {
		case c := <-a.upstreams:
			c.Close()
		case <-time.After(time.Second):
			t.Fatal("missing A session")
		}
	}
	select {
	case <-a.done:
	case <-time.After(3 * time.Second):
		t.Fatal("A did not drain")
	}
	pc, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(a.addr))
	if err != nil {
		t.Fatal(err)
	}
	pc.Close()
	// Reuse the endpoint only after the previous owner has exited.
	replacement := start(int32(a.addr.Port()))
	draining.Store(false)
	six := join(other, replacement, "OtherSix")
	roundTrip(six, six.ice)
	roundTrip(five, []byte("new after A exited"))
	roundTrip(two, []byte("existing after A exited"))
}
