package dataplane

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"k8s.io/apimachinery/pkg/types"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/mctest"
	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/proxyproto"
	"github.com/qumine/gateway/routing"
)

type fakeRouter struct {
	mu         sync.Mutex
	b          map[string]*routing.Binding
	notServing bool
}

func (f *fakeRouter) Route(_ int32, host string) (*routing.Binding, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notServing {
		return nil, false
	}
	return f.b[host], true
}

func (f *fakeRouter) set(host string, b *routing.Binding) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.b[host] = b
}

type fakeHooks struct {
	mu      sync.Mutex
	wakes   int
	counted int
	active  int
}

func (h *fakeHooks) WakeRequested(routing.RouteRef) { h.mu.Lock(); h.wakes++; h.mu.Unlock() }
func (h *fakeHooks) SessionCounted(routing.RouteRef) func() {
	h.mu.Lock()
	h.counted++
	h.active++
	h.mu.Unlock()
	return func() { h.mu.Lock(); h.active--; h.mu.Unlock() }
}
func (h *fakeHooks) get() (int, int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wakes, h.counted, h.active
}

var (
	listenerPort = int32(25565)
	// endpoint is where bindings with a ready backend point; the test's
	// Dial decides what answers there.
	endpoint = netip.MustParseAddrPort("10.0.0.1:25565")
)

// admitAndServe serves conn like the data plane's accept loop.
func admitAndServe(ctx, hard context.Context, j *Java, conn net.Conn) {
	if p := j.admit(); p != nil {
		p.serveConn(ctx, hard, conn, listenerPort)
	}
}

// connect serves one in-memory connection with j and returns the client's
// end. Tests that use it run in a synctest bubble.
func connect(ctx context.Context, t *testing.T, j *Java) net.Conn {
	client, conn := mctest.Pipe()
	go func() {
		defer conn.Close()
		admitAndServe(ctx, t.Context(), j, conn)
	}()
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func binding(name string, ready bool) *routing.Binding {
	b := &routing.Binding{
		Route:   routing.RouteRef{Namespace: "t", Name: name, UID: "uid-" + types.UID(name)},
		Backend: &routing.Backend{Resolved: true},
		Unavailable: &gatewayv1alpha1.UnavailableResponse{
			MOTD: "§7Sleeping\n§8Join to wake me up", DisconnectMessage: "Starting.\nTry again soon.", WakeOnJoin: true,
		},
	}
	if ready {
		b.Backend.Endpoints = []netip.AddrPort{endpoint}
	}
	return b
}

func TestProxyStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := new(mctest.Backend)
		r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": binding("srv", true)}}
		j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, Dial: backend.Dial, Log: slog.New(slog.DiscardHandler)})
		floodgate := "play.example.com\x00"
		floodgate += strings.Repeat("f", 246-len(floodgate))
		for i, c := range []struct {
			name, address string
			protocol      int32
		}{
			{"1.7.2 modern handshake", "Play.Example.com.", 4},
			{"forge", "Play.Example.com.\x00FML2\x00", 404},
			{"frame starting like a legacy ping", floodgate, 767},
			{"Floodgate player data", "play.example.com\x00^Floodgate^" + strings.Repeat("A", 2000), 767},
			{"26.4 properties", "Play.Example.com.?_o=other.example.com:25565&_id=abc", 778},
		} {
			want := mctest.Handshake(c.address, c.protocol, minecraft.IntentStatus)
			res, err := mctest.Ping(connect(t.Context(), t, j), c.address, c.protocol)
			if err != nil {
				t.Fatalf("%s (% x): %v", c.name, want[:3], err)
			}
			if res.Status.Description.Text != mctest.BackendMOTD || !res.Pong || res.Status.Players.Online != 1 {
				t.Errorf("%s: status = %+v", c.name, res)
			}
			got := backend.WaitReceived(t, i+1, len(want))
			if got.Proxy != nil {
				t.Errorf("%s: PROXY header sent although the route does not ask for it", c.name)
			}
			// The backend sees the handshake exactly as the client sent it.
			if !bytes.HasPrefix(got.Bytes, want) {
				t.Errorf("%s: backend received %q, want prefix %q", c.name, got.Bytes, want)
			}
		}
	})
}

// TestProxyLoginWithProxyProtocol runs on real sockets: the PROXY header
// carries their addresses.
func TestProxyLoginWithProxyProtocol(t *testing.T) {
	backend := mctest.NewBackend(t)
	b := binding("srv", false)
	b.Backend.Endpoints = []netip.AddrPort{backend.Addr()}
	b.ProxyProtocol = gatewayv1alpha1.ProxyProtocolV2
	j := NewJava(&fakeRouter{b: map[string]*routing.Binding{"play.example.com": b}}, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler)})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		admitAndServe(t.Context(), t.Context(), j, conn)
	}()
	c, err := mctest.Dial(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// A protocol unknown to the hold table still reaches a ready backend.
	sent := mctest.Handshake("play.example.com?_id=example", 0x40000001, minecraft.IntentLogin)
	sent = append(sent, mctest.LoginStart("Steve", [16]byte{9})...)
	sent = append(sent, mctest.EncryptionResponse()...)
	sent = append(sent, bytes.Repeat([]byte{0xEE}, 50000)...) // "encrypted" traffic
	go func() { _, _ = c.Write(sent) }()
	echo := make([]byte, len(sent))
	if _, err := io.ReadFull(c, echo); err != nil {
		t.Fatalf("reading echo: %v", err)
	}
	if !bytes.Equal(echo, sent) {
		t.Error("bytes changed on the way")
	}
	got := backend.WaitReceived(t, 1, len(sent))
	if got.Proxy == nil || got.Proxy.Source.String() != c.LocalAddr().String() || got.Proxy.Destination.String() != c.RemoteAddr().String() {
		t.Errorf("PROXY header = %+v, want %s -> %s", got.Proxy, c.LocalAddr(), c.RemoteAddr())
	}
	if !bytes.Equal(got.Bytes, sent) {
		t.Error("backend received different bytes")
	}
}

// TestCountedConnections checks that only a login that stays open a minute
// after its Encryption Response counts, until it closes: logins that never
// authenticate must not keep a server awake.
func TestCountedConnections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := new(mctest.Backend)
		hooks := &fakeHooks{}
		r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": binding("srv", true)}}
		j := NewJava(r, JavaOptions{Dial: backend.Dial, Hooks: hooks, Log: slog.New(slog.DiscardHandler)})
		login := func(encrypted bool) net.Conn {
			c := connect(t.Context(), t, j)
			msg := append(mctest.Handshake("play.example.com", 767, minecraft.IntentLogin), mctest.LoginStart("x", [16]byte{})...)
			if encrypted {
				msg = append(msg, mctest.EncryptionResponse()...)
			}
			go func() { _, _ = c.Write(msg) }()
			if _, err := io.ReadFull(c, make([]byte, len(msg))); err != nil {
				t.Fatalf("reading echo: %v", err)
			}
			return c
		}

		_ = login(false)        // never authenticates
		_ = login(true).Close() // leaves at once
		_, _ = mctest.Ping(connect(t.Context(), t, j), "play.example.com", 767)
		player := login(true)
		synctest.Sleep(time.Minute - time.Millisecond)
		if _, n, _ := hooks.get(); n != 0 {
			t.Fatalf("%d connections counted before a minute passed", n)
		}
		synctest.Sleep(time.Millisecond)
		if _, n, a := hooks.get(); n != 1 || a != 1 {
			t.Fatalf("counted %d, active %d; want the player's connection", n, a)
		}
		_ = player.Close()
		synctest.Wait()
		if _, n, a := hooks.get(); n != 1 || a != 0 {
			t.Errorf("counted %d, active %d after the player left", n, a)
		}
	})
}

func checkIncrease(t *testing.T, counter prometheus.Counter, want float64) {
	t.Helper()
	var before dto.Metric
	if err := counter.Write(&before); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var after dto.Metric
		if err := counter.Write(&after); err != nil {
			t.Fatal(err)
		}
		if got := after.GetCounter().GetValue() - before.GetCounter().GetValue(); got != want {
			t.Errorf("%v increased by %v, want %v", after.Label, got, want)
		}
	})
}

func TestUnavailable(t *testing.T) {
	checkIncrease(t, dialFailures.WithLabelValues("java", "timeout"), 4)
	checkIncrease(t, handshakes.WithLabelValues("status", resultUnavailable), 6)
	checkIncrease(t, handshakes.WithLabelValues("login", resultUnavailable), 6)
	checkIncrease(t, handshakes.WithLabelValues("transfer", resultNoRoute), 1)
	synctest.Test(t, func(t *testing.T) {
		drained := binding("drained", true)
		drained.Drain = true
		drained.Unavailable.StartupMessage = "Starting now"
		dead := binding("dead", false)
		// Two timed-out dials exhaust the handshake deadline. The status
		// exchange still needs its own deadline to return a pong.
		dead.Backend.Endpoints = []netip.AddrPort{netip.MustParseAddrPort("10.0.0.2:25565"), netip.MustParseAddrPort("10.0.0.4:25565")}
		draining := binding("draining", false)
		draining.Backend.Endpoints = []netip.AddrPort{netip.MustParseAddrPort("10.0.0.3:25565")}
		silent := binding("silent", false)
		silent.Unavailable = nil
		unresolved := binding("unresolved", false)
		unresolved.Backend.Resolved = false
		noWake := binding("nowake", false)
		noWake.Unavailable.WakeOnJoin = false
		r := &fakeRouter{b: map[string]*routing.Binding{
			"drained.example.com": drained, "empty.example.com": binding("empty", false), "dead.example.com": dead,
			"draining.example.com": draining, "silent.example.com": silent, "unresolved.example.com": unresolved,
			"nowake.example.com": noWake,
		}}
		hooks := &fakeHooks{}
		backend := new(mctest.Backend)
		j := NewJava(r, JavaOptions{Hooks: hooks, Log: slog.New(slog.DiscardHandler), Dial: func(ctx context.Context, address string) (net.Conn, error) {
			switch address {
			case dead.Backend.Endpoints[0].String(), dead.Backend.Endpoints[1].String():
				<-ctx.Done()
				return nil, ctx.Err()
			case draining.Backend.Endpoints[0].String():
				// A snapshot that drains the route takes effect during the dial.
				d := *draining
				d.Drain = true
				r.set("draining.example.com", &d)
			}
			return backend.Dial(ctx, address)
		}})

		for _, host := range []string{"drained", "empty", "dead", "unresolved", "draining", "nowake"} {
			host += ".example.com"
			r.set("draining.example.com", draining)
			res, err := mctest.Ping(connect(t.Context(), t, j), host, 4242)
			if err != nil {
				t.Fatalf("%s: %v", host, err)
			}
			if res.Status.Version.Protocol != 4242 || res.Status.Players.Max != 0 || res.Status.Players.Online != 0 ||
				res.Status.Description.Text != "§7Sleeping\n§8Join to wake me up" || !res.Pong {
				t.Errorf("%s: status = %+v", host, res)
			}
			r.set("draining.example.com", draining)
			msg, err := mctest.Join(connect(t.Context(), t, j), host)
			want := "Starting.\nTry again soon."
			if host == "drained.example.com" {
				want = "Starting now"
			}
			if err != nil || msg != want {
				t.Errorf("%s: disconnect = %q, %v", host, msg, err)
			}
		}
		synctest.Wait()
		if w, _, _ := hooks.get(); w != 5 {
			t.Errorf("wake requests = %d, want 5 (one per join with wakeOnJoin, none per ping)", w)
		}
		// The draining route was dialed for the ping and the join, and
		// nothing was forwarded.
		if got := backend.Received(); len(got) != 2 || len(got[0].Bytes)+len(got[1].Bytes) != 0 {
			t.Errorf("backend received %+v", got)
		}
		for _, intent := range []minecraft.Intent{minecraft.IntentStatus, minecraft.IntentLogin, minecraft.IntentTransfer} {
			if err := mctest.ExpectClosed(connect(t.Context(), t, j), "silent.example.com", intent); err != nil {
				t.Errorf("route without unavailable response, %v: %v", intent, err)
			}
			if err := mctest.ExpectClosed(connect(t.Context(), t, j), "unknown.example.com", intent); err != nil {
				t.Errorf("unknown hostname, %v: %v", intent, err)
			}
		}
	})
}

// TestStateAfterTheDial: a connection is answered from the state after the
// dial. A replica that stopped serving meanwhile forwards nothing and
// requests no wake (a holdable join is transferred at once, anything else
// closed); a failed dial answers with the route's current settings.
func TestStateAfterTheDial(t *testing.T) {
	for _, c := range []struct {
		name string
		stop func(r *fakeRouter, shutdown context.CancelFunc)
		fail bool // the dial fails
	}{
		{"stopped serving", func(r *fakeRouter, _ context.CancelFunc) { r.mu.Lock(); r.notServing = true; r.mu.Unlock() }, false},
		{"shutdown", func(_ *fakeRouter, shutdown context.CancelFunc) { shutdown() }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hooks := &fakeHooks{}
				backend := new(mctest.Backend)
				// serve serves one connection whose dial stops the replica.
				serve := func() net.Conn {
					route := holding("srv", time.Minute)
					route.Backend.Endpoints = []netip.AddrPort{endpoint}
					r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": route}}
					ctx, shutdown := context.WithCancel(t.Context())
					t.Cleanup(shutdown)
					j := NewJava(r, JavaOptions{Hooks: hooks, Log: slog.New(slog.DiscardHandler), Dial: func(ctx context.Context, address string) (net.Conn, error) {
						c.stop(r, shutdown)
						if c.fail {
							return nil, ctx.Err()
						}
						return backend.Dial(ctx, address)
					}})
					return connect(ctx, t, j)
				}
				if got, err := mctest.JoinHeld(serve(), "play.example.com", 25565, 777); err != nil || got.Host != "play.example.com" || got.Held != 0 {
					t.Errorf("held join = %+v, %v; want a transfer at once", got, err)
				}
				if err := mctest.ExpectClosed(serve(), "play.example.com", minecraft.IntentStatus); err != nil {
					t.Errorf("status: %v", err)
				}
				synctest.Wait()
				if w, _, _ := hooks.get(); w != 0 {
					t.Errorf("wake requests = %d, want none", w)
				}
				for _, rec := range backend.Received() {
					if len(rec.Bytes) != 0 {
						t.Errorf("backend received %q", rec.Bytes)
					}
				}
			})
		})
	}
	t.Run("a failed dial answers with the current route", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			silent := binding("srv", true)
			silent.Unavailable = nil
			r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": silent}}
			hooks := &fakeHooks{}
			j := NewJava(r, JavaOptions{Hooks: hooks, Log: slog.New(slog.DiscardHandler), Dial: func(context.Context, string) (net.Conn, error) {
				// The route drains and asks for wakes while the dial runs.
				drained := binding("srv", true)
				drained.Drain = true
				r.set("play.example.com", drained)
				return nil, errors.New("connection refused")
			}})
			if msg, err := mctest.Join(connect(t.Context(), t, j), "play.example.com"); err != nil || msg != "Starting.\nTry again soon." {
				t.Errorf("disconnect = %q, %v; want the drained route's message", msg, err)
			}
			synctest.Wait()
			if w, _, _ := hooks.get(); w != 1 {
				t.Errorf("wake requests = %d, want 1", w)
			}
		})
	})
	for name, change := range map[string]func(*routing.Binding){
		"a rollout replaces the dialed endpoint": func(b *routing.Binding) {
			b.Backend.Endpoints = []netip.AddrPort{netip.MustParseAddrPort("10.0.0.9:25565")}
		},
		"the route is recreated during the dial": func(b *routing.Binding) { b.Route.UID = "new" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend := new(mctest.Backend)
				r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": binding("srv", true)}}
				j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler), Dial: func(ctx context.Context, address string) (net.Conn, error) {
					replaced := binding("srv", true)
					change(replaced)
					r.set("play.example.com", replaced)
					return backend.Dial(ctx, address)
				}})
				if msg, err := mctest.Join(connect(t.Context(), t, j), "play.example.com"); err != nil || msg != "Starting.\nTry again soon." {
					t.Errorf("disconnect = %q, %v; want the route's message", msg, err)
				}
				synctest.Wait()
				for _, rec := range backend.Received() {
					if len(rec.Bytes) != 0 {
						t.Errorf("the dialed endpoint received %q", rec.Bytes)
					}
				}
			})
		})
	}
	t.Run("the route asks for a PROXY header during the dial", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			backend := new(mctest.Backend)
			r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": binding("srv", true)}}
			j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler), Dial: func(ctx context.Context, address string) (net.Conn, error) {
				proxied := binding("srv", true)
				proxied.ProxyProtocol = gatewayv1alpha1.ProxyProtocolV2
				r.set("play.example.com", proxied)
				return backend.Dial(ctx, address)
			}})
			if _, err := mctest.Ping(connect(t.Context(), t, j), "play.example.com", 767); err != nil {
				t.Fatal(err)
			}
			if got := backend.WaitReceived(t, 1, 1); got.Proxy == nil {
				t.Error("the backend got no PROXY header")
			}
		})
	})
}

func TestMalformedAndSlowClients(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j := NewJava(&fakeRouter{}, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler)})
		for name, msg := range map[string][]byte{
			"oversized frame": minecraft.AppendVarInt(nil, minecraft.MaxHandshake+1),
			"not a handshake": minecraft.Frame(0x05, []byte{1, 2, 3}),
		} {
			c := connect(t.Context(), t, j)
			go func() { _, _ = c.Write(msg) }()
			start := time.Now()
			if b, _ := io.ReadAll(c); len(b) != 0 || time.Since(start) != 0 {
				t.Errorf("%s: got %d bytes, closed after %v; want closed at once", name, len(b), time.Since(start))
			}
		}
		// A client that sends nothing is closed after the handshake timeout.
		start := time.Now()
		_, _ = io.ReadAll(connect(t.Context(), t, j))
		if d := time.Since(start); d != DefaultHandshakeTimeout {
			t.Errorf("silent client closed after %v, want %v", d, DefaultHandshakeTimeout)
		}
	})
}

func TestLegacyLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quiet := binding("quiet", false)
		quiet.Unavailable = nil
		r := &fakeRouter{b: map[string]*routing.Binding{"up.example.com": binding("up", true), "asleep.example.com": binding("asleep", false), "quiet.example.com": quiet}}
		hooks := &fakeHooks{}
		backend := new(mctest.Backend)
		j := NewJava(r, JavaOptions{Hooks: hooks, Dial: backend.Dial, Log: slog.New(slog.DiscardHandler)})

		// The hostname of an SRV record's target ends with a dot. The
		// backend sees the login exactly as the client sent it.
		player := connect(t.Context(), t, j)
		login := mctest.LegacyLogin(61, "Steve", "Up.example.com.")
		msg := append(bytes.Clone(login), mctest.LegacyKeyResponse()...)
		go func() { _, _ = player.Write(msg) }()
		echo := make([]byte, len(msg))
		if _, err := io.ReadFull(player, echo); err != nil || !bytes.Equal(echo, msg) {
			t.Fatalf("echoed %x, %v; want %x", echo, err, msg)
		}
		synctest.Sleep(time.Minute)
		if _, n, a := hooks.get(); n != 1 || a != 1 {
			t.Errorf("counted %d, active %d; want the player's connection", n, a)
		}
		_ = player.Close()

		for host, want := range map[string][]byte{
			"asleep.example.com":  minecraft.LegacyDisconnectPacket("Starting. Try again soon."),
			"quiet.example.com":   nil,
			"unknown.example.com": nil,
		} {
			c := connect(t.Context(), t, j)
			go func() { _, _ = c.Write(mctest.LegacyLogin(78, "Steve", host)) }()
			if got, _ := io.ReadAll(c); !bytes.Equal(got, want) {
				t.Errorf("%s answered %q, want %q", host, got, want)
			}
		}
		if wakes, n, a := hooks.get(); wakes != 1 || n != 1 || a != 0 {
			t.Errorf("wakes = %d, counted = %d, active = %d; want one wake, and the player gone", wakes, n, a)
		}
	})
}

func TestLegacyPing(t *testing.T) {
	checkIncrease(t, connections[resultLegacy], 3)
	checkIncrease(t, connections[resultProxied], 1)
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRouter{b: map[string]*routing.Binding{"up.example.com": binding("up", true), "asleep.example.com": binding("asleep", false)}}
		hooks := &fakeHooks{}
		j := NewJava(r, JavaOptions{Hooks: hooks, Dial: new(mctest.Backend).Dial, Log: slog.New(slog.DiscardHandler)})
		answer := func(ping []byte) []byte {
			c := connect(t.Context(), t, j)
			go func() { _, _ = c.Write(ping) }()
			b, _ := io.ReadAll(c)
			return b
		}
		ping16 := minecraft.LegacyPing{HasHost: true, ProtocolVersion: 78}
		if got := answer(mctest.LegacyPing16(78, "up.example.com", 25565)); !bytes.Equal(got, minecraft.LegacyKickPacket(ping16, mctest.BackendMOTD)) {
			t.Errorf("proxied legacy ping answered with %x, want the backend's answer", got)
		}
		if got := answer(mctest.LegacyPing16(78, "asleep.example.com", 25565)); !bytes.Equal(got, minecraft.LegacyKickPacket(ping16, "§7Sleeping\n§8Join to wake me up")) {
			t.Errorf("unavailable legacy ping answered with %x, want the route's MOTD", got)
		}
		// Pings before 1.6 have no routing hostname and get one answer for
		// every server, before the client gives up after three seconds.
		for ping, want := range map[string]string{
			"\xfe":     "Join to play. Live status needs Minecraft 1.6.§0§0",
			"\xfe\x01": "§1\x0061\x00Join to play\x00Join to play. Live status needs Minecraft 1.6.\x000\x000",
		} {
			start := time.Now()
			if got := answer([]byte(ping)); !bytes.Equal(got, minecraft.LegacyDisconnectPacket(want)) || time.Since(start) != time.Second {
				t.Errorf("legacy ping %x answered with %q after %v", ping, got, time.Since(start))
			}
		}
		if wakes, _, _ := hooks.get(); wakes != 0 {
			t.Errorf("legacy status pings requested %d wakes", wakes)
		}
	})
}

// TestStuckBackend checks that a backend that stops reading cannot keep a
// session open: not past halfCloseTimeout once the other direction ended,
// and not past the shutdown grace period.
func TestStuckBackend(t *testing.T) {
	t.Run("half-closed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			backend, done := stuckSession(t.Context(), t.Context(), t, true)
			_ = backend.(interface{ CloseWrite() error }).CloseWrite()
			synctest.Sleep(halfCloseTimeout)
			select {
			case <-done:
			default:
				t.Errorf("session still open %v after the backend half-closed", halfCloseTimeout)
			}
		})
	})
	// The grace period is shorter than the write deadline of the handshake.
	for _, c := range []struct {
		name           string
		readsHandshake bool
	}{
		{"shutdown", true},
		{"shutdown before the backend read the handshake", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				hard, abort := context.WithCancel(t.Context())
				_, done := stuckSession(ctx, hard, t, c.readsHandshake)
				cancel()
				time.AfterFunc(time.Second, abort) // the data plane's grace period
				synctest.Sleep(time.Second)
				select {
				case <-done:
				default:
					t.Error("session still open after the shutdown grace period")
				}
			})
		})
	}
}

// stuckSession proxies a session whose backend stops reading, before or
// after the handshake, while the client keeps sending. It returns the
// backend's end and a channel closed when the session ends.
func stuckSession(ctx, hard context.Context, t *testing.T, readsHandshake bool) (net.Conn, <-chan struct{}) {
	client, conn := mctest.Pipe()
	dialed, backend := mctest.Pipe()
	j := NewJava(&fakeRouter{b: map[string]*routing.Binding{"play.example.com": binding("srv", true)}}, JavaOptions{Hooks: &fakeHooks{},
		Log:  slog.New(slog.DiscardHandler),
		Dial: func(context.Context, string) (net.Conn, error) { return dialed, nil },
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer conn.Close()
		admitAndServe(ctx, hard, j, conn)
	}()
	t.Cleanup(func() { _ = client.Close(); _ = backend.Close() })
	hs := mctest.Handshake("play.example.com", 767, minecraft.IntentStatus)
	go func() {
		_, _ = client.Write(hs)
		_, _ = client.Write(make([]byte, 1<<20))
	}()
	if readsHandshake {
		if _, err := io.ReadFull(backend, make([]byte, len(hs))); err != nil {
			t.Fatal(err)
		}
	}
	synctest.Wait()
	return backend, done
}

func TestPendingJavaCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := new(mctest.Backend)
		r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": binding("play", true), "other.example.com": binding("other", true)}}
		resume := make(chan struct{})
		j := NewJava(r, JavaOptions{MaxPending: 1, Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler), Dial: func(ctx context.Context, address string) (net.Conn, error) {
			<-resume
			return backend.Dial(ctx, address)
		}})
		player := connect(t.Context(), t, j)
		refused := func() {
			t.Helper()
			synctest.Wait()
			if _, err := connect(t.Context(), t, j).Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Fatalf("excess connection: %v, want EOF", err)
			}
		}
		refused()
		msg := append(mctest.Handshake("play.example.com", 767, minecraft.IntentLogin), mctest.LoginStart("Steve", [16]byte{})...)
		go func() { _, _ = player.Write(msg) }()
		refused()
		close(resume)
		if _, err := io.ReadFull(player, make([]byte, len(msg))); err != nil {
			t.Fatal(err)
		}
		silent := connect(t.Context(), t, j)
		refused()
		response := mctest.EncryptionResponse()
		go func() { _, _ = player.Write(response) }()
		echo := make([]byte, len(response))
		if _, err := io.ReadFull(player, echo); err != nil || !bytes.Equal(echo, response) {
			t.Fatalf("established session during overload: %x, %v", echo, err)
		}
		_ = silent.Close()
		synctest.Wait()
		if res, err := mctest.Ping(connect(t.Context(), t, j), "other.example.com", 767); err != nil || !res.Pong {
			t.Fatalf("other hostname during play: %+v, %v", res, err)
		}
	})
}

type proxyPeer struct{ net.Conn }

func (proxyPeer) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 12345}
}

func connectProxy(t *testing.T, j *Java) net.Conn {
	c, s := mctest.Pipe()
	go func() {
		defer s.Close()
		admitAndServe(t.Context(), t.Context(), j, proxyPeer{s})
	}()
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestIncomingProxyV2(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := new(mctest.Backend)
		up := binding("up", true)
		up.ProxyProtocol = gatewayv1alpha1.ProxyProtocolV2
		hooks := new(fakeHooks)
		r := &fakeRouter{b: map[string]*routing.Binding{"up.example.com": up, "sleep.example.com": holding("sleep", time.Minute)}}
		j := NewJava(r, JavaOptions{TrustedJavaProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, MaxHeldPerIP: 1, Hooks: hooks, Dial: backend.Dial, Log: slog.New(slog.DiscardHandler)})
		header := func(ip string) []byte {
			return proxyproto.HeaderV2(&net.TCPAddr{IP: net.ParseIP(ip), Port: 43210}, &net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 25570})
		}
		c := connectProxy(t, j)
		ping := mctest.LegacyPing16(78, "up.example.com", 25570)
		if _, err := c.Write(append(header("198.51.100.1"), ping...)); err != nil {
			t.Fatal(err)
		}
		reply, _ := io.ReadAll(c)
		if !bytes.Equal(reply, minecraft.LegacyKickPacket(minecraft.LegacyPing{HasHost: true, ProtocolVersion: 78}, mctest.BackendMOTD)) {
			t.Fatalf("legacy reply %x", reply)
		}
		got := backend.WaitReceived(t, 1, len(ping))
		if got.Proxy == nil || got.Proxy.Source.String() != "198.51.100.1:43210" || got.Proxy.Destination.String() != "203.0.113.7:25570" || !bytes.Equal(got.Bytes, ping) {
			t.Fatalf("backend received %+v", got)
		}
		r.set("plain.example.com", binding("plain", true))
		c = connectProxy(t, j)
		if _, err := c.Write(header("198.51.100.2")); err != nil {
			t.Fatal(err)
		}
		if res, err := mctest.Ping(c, "plain.example.com", 766); err != nil || !res.Pong {
			t.Fatalf("status %v, err %v", res, err)
		}
		if got := backend.WaitReceived(t, 2, 1); got.Proxy != nil {
			t.Error("incoming header leaked to plain backend")
		}
		if wakes, _, _ := hooks.get(); wakes != 0 {
			t.Fatal("ping requested wake")
		}
		for _, ip := range []string{"198.51.100.1", "198.51.100.1", "198.51.100.2"} {
			c := connectProxy(t, j)
			if _, err := c.Write(header(ip)); err != nil {
				t.Fatal(err)
			}
			joinHeld(c, "sleep.example.com", 25565, 766)
			synctest.Wait()
		}
		if j.held.total != 2 || j.held.byIP[netip.MustParseAddr("198.51.100.1")] != 1 {
			t.Fatalf("holds %v", j.held.byIP)
		}
	})
}

func TestIncomingProxyRejectedBeforeRouting(t *testing.T) {
	// Four rejected inputs and one handshake timeout after a valid header.
	checkIncrease(t, connections[resultMalformed], 5)
	checkIncrease(t, handshakes.WithLabelValues("unknown", resultMalformed), 5)
	synctest.Test(t, func(t *testing.T) {
		h := proxyproto.HeaderV2(&net.TCPAddr{IP: net.IPv4(198, 51, 100, 1)}, &net.TCPAddr{IP: net.IPv4(203, 0, 113, 1)})
		login := mctest.Handshake("sleep.example.com", 766, minecraft.IntentLogin)
		trusted := []netip.Prefix{netip.MustParsePrefix("192.0.2.7/32")}
		for _, tc := range []struct {
			name   string
			peers  []netip.Prefix
			prefix []byte
		}{
			{"untrusted", []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, h},
			{"plain", trusted, nil}, {"malformed", trusted, bytes.Repeat([]byte{1}, 16)}, {"disabled", nil, h},
		} {
			j := NewJava(nil, JavaOptions{TrustedJavaProxies: tc.peers, Log: slog.New(slog.DiscardHandler)})
			c := connectProxy(t, j)
			_, _ = c.Write(append(tc.prefix, login...))
			if b, _ := io.ReadAll(c); len(b) != 0 {
				t.Errorf("%s: reply %x", tc.name, b)
			}
		}
		j := NewJava(nil, JavaOptions{TrustedJavaProxies: trusted, Log: slog.New(slog.DiscardHandler)})
		c := connectProxy(t, j)
		start := time.Now()
		synctest.Sleep(9 * time.Second)
		if _, err := c.Write(h); err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(c)
		if time.Since(start) != DefaultHandshakeTimeout {
			t.Fatal("header reset handshake deadline")
		}
	})
}
