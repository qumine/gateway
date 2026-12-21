package dataplane

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/qumine/gateway/routing"
)

// datagram is one UDP datagram with the address it came from or goes to.
type datagram struct {
	addr netip.AddrPort
	b    []byte
}

// memPacketConn is the relay's socket in memory: the test pushes the
// clients' datagrams into in and reads the relay's from out.
type memPacketConn struct {
	in, out   chan datagram
	closed    chan struct{}
	closeOnce sync.Once
}

func newMemPacketConn() *memPacketConn {
	return &memPacketConn{
		in: make(chan datagram, 64), out: make(chan datagram, 64), closed: make(chan struct{})}
}

func (c *memPacketConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	select {
	case d := <-c.in:
		return copy(b, d.b), d.addr, nil
	case <-c.closed:
		return 0, netip.AddrPort{}, net.ErrClosed
	}
}

func (c *memPacketConn) WriteToUDPAddrPort(b []byte, addr netip.AddrPort) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	c.out <- datagram{addr, bytes.Clone(b)}
	return len(b), nil
}

func (c *memPacketConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

func (c *memPacketConn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *memPacketConn) send(from string, b []byte) {
	c.in <- datagram{netip.MustParseAddrPort(from), b}
}
func udpAddr(s string) net.Addr                                      { return net.UDPAddrFromAddrPort(netip.MustParseAddrPort(s)) }
func (c *memConn) RemoteAddr() net.Addr                              { return c.remote }
func (c *memConn) LocalAddr() net.Addr                               { return udpAddr("10.1.0.1:40000") }
func (c *memConn) SetDeadline(time.Time) error                       { return nil }
func (c *memConn) SetReadDeadline(time.Time) error                   { return nil }
func (c *memConn) SetWriteDeadline(time.Time) error                  { return nil }
func (c *memConn) reply(b []byte)                                    { c.in <- b }
func (n *memNet) dial(_ context.Context, a string) (net.Conn, error) { return n.add(a), nil }

// memConn is a session's socket to a backend in memory.
type memConn struct {
	remote    net.Addr
	in, out   chan []byte
	closed    chan struct{}
	closeOnce sync.Once
}

func (c *memConn) Read(b []byte) (int, error) {
	select {
	case d := <-c.in:
		return copy(b, d), nil
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *memConn) Write(b []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}
	c.out <- bytes.Clone(b)
	return len(b), nil
}

func (c *memConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

// memNet hands out the sessions' sockets.
type memNet struct {
	mu    sync.Mutex
	conns []*memConn
}

func (n *memNet) add(a string) *memConn {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := &memConn{remote: udpAddr(a), in: make(chan []byte, 64), out: make(chan []byte, 64), closed: make(chan struct{})}
	n.conns = append(n.conns, c)
	return c
}

func (n *memNet) all() []*memConn {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.conns)
}

// bindingRequest is a STUN Binding Request (RFC 8489) with a USERNAME,
// followed by a SOFTWARE attribute of software's length if it is not 0.
func bindingRequest(username string, software ...int) []byte {
	attr := binary.BigEndian.AppendUint16(nil, 0x0006)
	attr = binary.BigEndian.AppendUint16(attr, uint16(len(username)))
	attr = append(attr, username...)
	for len(attr)%4 != 0 {
		attr = append(attr, 0)
	}
	for _, n := range software {
		attr = binary.BigEndian.AppendUint16(attr, 0x8022)
		attr = binary.BigEndian.AppendUint16(attr, uint16(n))
		attr = append(attr, make([]byte, (n+3)&^3)...)
	}
	b := binary.BigEndian.AppendUint16(nil, 0x0001)
	b = binary.BigEndian.AppendUint16(b, uint16(len(attr)))
	b = binary.BigEndian.AppendUint32(b, 0x2112A442)
	b = append(b, "txid12345678"...)
	return append(b, attr...)
}

type relayTest struct {
	hooks *fakeHooks
	pc    *memPacketConn
	net   *memNet
	b     *Bedrock
	r     *relay
	conns *sync.WaitGroup
	cut   *atomic.Int64
	hard  context.CancelFunc
}

// newRelayTest serves a relay on an in-memory socket. Tests that use it run
// in a synctest bubble.
func newRelayTest(t *testing.T, opts BedrockOptions) *relayTest {
	rt := &relayTest{hooks: &fakeHooks{}, pc: newMemPacketConn(), net: &memNet{},
		conns: &sync.WaitGroup{}, cut: &atomic.Int64{}}
	opts.AdvertiseAddresses = advertise
	opts.Hooks = rt.hooks
	opts.DialUDP = rt.net.dial
	opts.Log = slog.New(slog.DiscardHandler)
	rt.b = NewBedrock(&fakeRouter{b: map[string]*routing.Binding{"play.example.com": bedrockBinding("srv", true)}}, opts)
	hard, cancel := context.WithCancel(context.Background())
	rt.hard = cancel
	rt.r = rt.b.newRelay(hard, rt.pc, bedrockListenerPort, rt.conns, rt.cut)
	go rt.r.serve()
	t.Cleanup(func() {
		rt.r.stop()
		cancel()
		rt.conns.Wait()
		synctest.Wait()
	})
	return rt
}

func testPending(host, ip string) pending {
	return pending{host: host, bedrockPair: bedrockPair{signalingEndpoint, mediaEndpoint},
		route: routing.RouteRef{UID: "uid-srv"}, client: netip.MustParseAddr(ip)}
}

func (rt *relayTest) register(t *testing.T, ufrag, client string) {
	t.Helper()
	if err := rt.r.register(t.Context(), ufrag, testPending("play.example.com", client)); err != nil {
		t.Fatal(err)
	}
}

// out returns the datagrams the relay sent to clients since the last call.
func (rt *relayTest) out() []datagram {
	synctest.Wait()
	var got []datagram
	for {
		select {
		case d := <-rt.pc.out:
			got = append(got, d)
		default:
			return got
		}
	}
}

func received(c *memConn) [][]byte {
	synctest.Wait()
	var got [][]byte
	for {
		select {
		case d := <-c.out:
			got = append(got, d)
		default:
			return got
		}
	}
}

func TestRelayBindsAndCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := newRelayTest(t, BedrockOptions{CountDelay: 30 * time.Second})
		rt.register(t, "SrvUfragXyZ1", "198.51.100.20")
		client := "198.51.100.20:50000"

		// Before a Binding Request, nothing is relayed.
		rt.pc.send(client, []byte{0x16, 0xfe, 0xfd, 0, 0})
		stun := bindingRequest("SrvUfragXyZ1:Cl1E")
		rt.pc.send(client, stun)
		synctest.Wait()
		conns := rt.net.all()
		if len(conns) != 1 || conns[0].remote.String() != mediaEndpoint.String() {
			t.Fatalf("sessions' sockets = %v", conns)
		}
		up := conns[0]
		if got := received(up); len(got) != 1 || !bytes.Equal(got[0], stun) {
			t.Fatalf("backend got %q, want the Binding Request alone", got)
		}
		// Later datagrams of the client, STUN or not, go to its backend.
		rt.pc.send(client, make([]byte, 1501))
		rt.pc.send(client, []byte("dtls"))
		if got := received(up); len(got) != 1 || string(got[0]) != "dtls" {
			t.Errorf("backend got %q, want the datagram of at most 1500 bytes alone", got)
		}
		// The backend's go to the client.
		up.reply([]byte("answer"))
		if got := rt.out(); len(got) != 1 || string(got[0].b) != "answer" || got[0].addr.String() != client {
			t.Errorf("client got %v", got)
		}
		// The username fragment binds once.
		rt.pc.send("198.51.100.20:50001", stun)
		synctest.Wait()
		if n := len(rt.net.all()); n != 1 {
			t.Errorf("sessions = %d after a second Binding Request from another address", n)
		}
		// The session is counted once it lasted the count delay.
		if _, counted, _ := rt.hooks.get(); counted != 0 {
			t.Errorf("counted before the delay")
		}
		synctest.Sleep(30 * time.Second)
		if _, counted, active := rt.hooks.get(); counted != 1 || active != 1 {
			t.Errorf("counted %d, active %d after the delay", counted, active)
		}
	})
}

func TestRelayDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := newRelayTest(t, BedrockOptions{})
		rt.register(t, "SrvUfragXyZ1", "198.51.100.20")
		for _, d := range [][]byte{
			bindingRequest("OtherUfrag:Cl1E"),         // unknown username fragment
			bindingRequest("SrvUfragXyZ1"),            // no client half
			{0x17, 0xfe, 0xfd},                        // DTLS
			bindingRequest("SrvUfragXyZ1:Cl1E", 1500), // too large
		} {
			rt.pc.send("198.51.100.20:50000", d)
		}
		synctest.Wait()
		if n := len(rt.net.all()); n != 0 {
			t.Errorf("sessions = %d", n)
		}
		// A stopped relay binds nothing.
		rt.r.stop()
		rt.pc.send("198.51.100.20:50000", bindingRequest("SrvUfragXyZ1:Cl1E"))
		synctest.Wait()
		if n := len(rt.net.all()); n != 0 || !rt.pc.isClosed() {
			t.Errorf("sessions = %d, socket closed %v after stop", n, rt.pc.isClosed())
		}
	})
}

// Compare deltas because the process registry also serves other relay tests.
func resultCounts(t *testing.T, family string) map[string]float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]float64{}
	for _, f := range families {
		if f.GetName() == family {
			for _, m := range f.Metric {
				counts[m.Label[0].GetValue()] = m.GetCounter().GetValue()
			}
		}
	}
	return counts
}

func TestRelayExpiry(t *testing.T) {
	before := resultCounts(t, "qumine_gateway_bedrock_joins_total")
	synctest.Test(t, func(t *testing.T) {
		rt := newRelayTest(t, BedrockOptions{CountDelay: time.Second})
		rt.register(t, "PendingOnly", "198.51.100.30")
		rt.register(t, "SrvUfragXyZ1", "198.51.100.20")
		client := "198.51.100.20:50000"
		rt.pc.send(client, bindingRequest("SrvUfragXyZ1:Cl1E"))
		synctest.Wait()
		up := rt.net.all()[0]
		_ = received(up)

		// Consent checks keep a session alive, in either direction.
		for range 4 {
			time.Sleep(25 * time.Second)
			rt.pc.send(client, []byte("check"))
			if got := received(up); len(got) != 1 {
				t.Fatalf("backend got %q", got)
			}
		}
		time.Sleep(25 * time.Second)
		up.reply([]byte("check"))
		synctest.Wait()
		if _, _, active := rt.hooks.get(); active != 1 || len(rt.out()) != 1 {
			t.Fatalf("session ended while in use (active %d)", active)
		}
		// The pending registration expired long ago.
		rt.r.mu.Lock()
		_, ok := rt.r.pending["PendingOnly"]
		rt.r.mu.Unlock()
		if ok {
			t.Error("a pending registration outlived pendingTTL")
		}
		// After a minute without a datagram, the session ends.
		synctest.Sleep(sessionIdleTimeout - sweepInterval)
		if _, _, active := rt.hooks.get(); active != 1 {
			t.Fatal("session ended before its idle timeout")
		}
		synctest.Sleep(2 * sweepInterval)
		if _, _, active := rt.hooks.get(); active != 0 {
			t.Error("idle session still counted")
		}
		rt.pc.send(client, []byte("late"))
		if got := received(up); len(got) != 0 {
			t.Errorf("relayed %q after the session ended", got)
		}
		if l := rt.b.limits; l.total != 0 || len(l.byIP) != 0 {
			t.Errorf("limits = %d %v", l.total, l.byIP)
		}
	})
	after := resultCounts(t, "qumine_gateway_bedrock_joins_total")
	if after["expired"]-before["expired"] != 1 || after["bound"]-before["bound"] != 1 {
		t.Fatalf("expected one expiry and one bound session: %v -> %v", before, after)
	}
}

func TestRelayLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := newRelayTest(t, BedrockOptions{MaxSessions: 3, MaxSessionsPerIP: 2})
		reg := func(ufrag, ip string) error {
			return rt.r.register(t.Context(), ufrag, testPending("play.example.com", ip))
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := rt.r.register(ctx, "Canceled", pending{client: netip.MustParseAddr("198.51.100.20")}); err != context.Canceled {
			t.Fatalf("canceled registration: %v", err)
		}
		if err := reg("UfragA", "198.51.100.20"); err != nil {
			t.Fatal(err)
		}
		if err := reg("UfragB", "198.51.100.20"); err != nil {
			t.Fatal(err)
		}
		if err := reg("UfragC", "198.51.100.20"); err != errClientFull {
			t.Errorf("third from one IP: %v", err)
		}
		if err := reg("UfragC", "198.51.100.21"); err != nil {
			t.Fatal(err)
		}
		if err := reg("UfragD", "198.51.100.22"); err != errRelayFull {
			t.Errorf("fourth in all: %v", err)
		}
		// A session keeps its slot; its end frees it.
		rt.pc.send("198.51.100.20:50000", bindingRequest("UfragA:Cl1E"))
		synctest.Wait()
		if err := reg("UfragA", "198.51.100.21"); err != errUfragTaken {
			t.Errorf("duplicate active fragment: %v", err)
		}
		if err := reg("UfragD", "198.51.100.20"); err != errClientFull {
			t.Errorf("with a session and a pending join: %v", err)
		}
		rt.net.all()[0].Close()
		synctest.Wait()
		if err := reg("UfragA", "198.51.100.20"); err != nil {
			t.Errorf("after the session ended: %v", err)
		}
	})
}

// On shutdown, a stopped relay keeps relaying its sessions until hard ends
// them, then closes its socket.
func TestRelayStopKeepsSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := newRelayTest(t, BedrockOptions{})
		rt.register(t, "SrvUfragXyZ1", "198.51.100.20")
		rt.register(t, "Waiting", "198.51.100.21")
		client := "198.51.100.20:50000"
		rt.pc.send(client, bindingRequest("SrvUfragXyZ1:Cl1E"))
		synctest.Wait()
		up := rt.net.all()[0]
		_ = received(up)

		rt.r.stop()
		rt.pc.send("198.51.100.21:50000", bindingRequest("Waiting:Cl1E"))
		rt.pc.send(client, []byte("still"))
		if got := received(up); len(got) != 1 || string(got[0]) != "still" {
			t.Errorf("backend got %q after stop", got)
		}
		if n := len(rt.net.all()); n != 1 || rt.pc.isClosed() {
			t.Errorf("sessions = %d, socket closed %v", n, rt.pc.isClosed())
		}
		// Revived, it serves again.
		if !rt.r.revive() {
			t.Fatal("revive failed with a session left")
		}
		rt.r.stop()
		rt.hard()
		rt.conns.Wait()
		synctest.Wait()
		if !rt.pc.isClosed() || rt.cut.Load() != 1 {
			t.Errorf("socket closed %v, cut %d", rt.pc.isClosed(), rt.cut.Load())
		}
		if rt.r.revive() {
			t.Error("revived a closed relay")
		}
	})
}

func TestRelayHostRemovedDuringDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := newRelayTest(t, BedrockOptions{MaxSessions: 2})
		router := rt.b.router.(*fakeRouter)
		router.set("other.example.com", bedrockBinding("srv", true))
		const ip = "198.51.100.20"
		rt.register(t, "PlayUfrag", ip)
		if err := rt.r.register(t.Context(), "OtherUfrag", testPending("other.example.com", ip)); err != nil {
			t.Fatal(err)
		}
		rt.b.opts.DialUDP = func(ctx context.Context, addr string) (net.Conn, error) {
			router.set("play.example.com", nil)
			return rt.net.dial(ctx, addr)
		}
		rt.pc.send(ip+":50000", bindingRequest("PlayUfrag:Cl1E"))
		rt.pc.send(ip+":50001", bindingRequest("OtherUfrag:Cl1E"))
		synctest.Wait()
		conns := rt.net.all()
		if len(conns) != 2 || len(received(conns[0])) != 0 || len(received(conns[1])) != 1 {
			t.Fatal("only the remaining hostname should forward STUN")
		}
		select {
		case <-conns[0].closed:
		default:
			t.Fatal("stale socket left open")
		}
		rt.register(t, "PlayUfrag", ip)
	})
}
