package dataplane

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/qumine/gateway/mctest"
	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/routing"
)

// holding returns a route binding that asks for holds and has no ready
// endpoint.
func holding(name string, timeout time.Duration) *routing.Binding {
	b := binding(name, false)
	b.Unavailable.HoldTimeout = &metav1.Duration{Duration: timeout}
	return b
}

type heldResult struct {
	res mctest.HeldJoin
	err error
}

func joinHeld(c net.Conn, host string, port uint16, protocol int32) <-chan heldResult {
	ch := make(chan heldResult, 1)
	go func() {
		res, err := mctest.JoinHeld(c, host, port, protocol)
		ch <- heldResult{res, err}
	}()
	return ch
}

func TestHoldTransfersOnceTheBackendIsReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hooks := &fakeHooks{}
		r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": holding("srv", time.Minute)}}
		j := NewJava(r, JavaOptions{Dial: new(mctest.Backend).Dial, Hooks: hooks, Log: slog.New(slog.DiscardHandler)})

		// Exercise the earliest transfer-capable client, before packet reports.
		done := joinHeld(connect(t.Context(), t, j), "Play.Example.com.\x00FML3\x00", 25570, 766)
		synctest.Sleep(25 * time.Second)
		if n := j.held.total; n != 1 {
			t.Fatalf("held = %d, want 1", n)
		}
		ready := holding("srv", time.Minute)
		ready.Backend.Endpoints = []netip.AddrPort{endpoint}
		r.set("play.example.com", ready)

		got := <-done
		if got.err != nil {
			t.Fatal(got.err)
		}
		// Keep-alives at 10s and 20s; the transfer at the first check after
		// the backend became ready, to the address from the handshake.
		if got.res.Host != "play.example.com" || got.res.Port != 25570 || got.res.KeepAlives != 2 ||
			got.res.Held != 25*time.Second+holdPoll {
			t.Errorf("held join = %+v, want a transfer to play.example.com:25570 after 25.5s and two keep-alives", got.res)
		}
		synctest.Wait()
		if n := j.held.total; n != 0 {
			t.Errorf("held = %d after the transfer", n)
		}
		if w, _, _ := hooks.get(); w != 1 {
			t.Errorf("wake requests = %d, want 1", w)
		}
	})
}

func TestHoldsShareReadinessChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const host = "play.example.com"
		r := &fakeRouter{b: map[string]*routing.Binding{host: holding("srv", 2*time.Second)}}
		var dials atomic.Int32
		j := NewJava(r, JavaOptions{MaxPending: 1, Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler), DialTimeout: time.Minute,
			Dial: func(ctx context.Context, address string) (net.Conn, error) {
				if dials.Add(1) == 1 {
					return nil, errors.New("connection refused")
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(11 * time.Second):
					return new(mctest.Backend).Dial(ctx, address)
				}
			}})
		first := joinHeld(connect(t.Context(), t, j), host, 25565, 777)
		synctest.Sleep(holdPoll / 2)
		r.set(host, holding("srv", time.Minute))
		var others [16]<-chan heldResult
		for i := range others {
			others[i] = joinHeld(connect(t.Context(), t, j), host, 25565, 777)
			synctest.Wait()
		}
		silent := connect(t.Context(), t, j)
		synctest.Wait()
		ready := holding("srv", time.Minute)
		ready.Backend.Endpoints = []netip.AddrPort{endpoint}
		r.set(host, ready)
		// Skip the first poll while a silent handshake owns the only slot.
		synctest.Sleep(holdPoll / 2)
		if dials.Load() != 0 {
			t.Fatal("probe dialed while saturated")
		}
		_ = silent.Close()
		synctest.Wait()
		// The later cohort receives a refusal. The first player reuses it.
		synctest.Sleep(holdPoll)
		if n := dials.Load(); n != 1 {
			t.Errorf("dials before retry = %d, want 1", n)
		}
		synctest.Sleep(holdPoll + time.Millisecond)
		j.probes.mu.Lock()
		probes := j.probes.byRoute[ready.Route.UID]
		shared := len(probes) == 1 && probes[0].waiters == len(others)+1
		j.probes.mu.Unlock()
		if len(j.slots) != 1 || !shared {
			t.Fatal("all waiters should share the only pending slot")
		}
		if got := <-first; got.err != nil || got.res.Host != "" || got.res.Held != 2*time.Second {
			t.Fatalf("first hold = %+v, want timeout at 2s", got)
		}
		for _, done := range others {
			if got := <-done; got.err != nil || got.res.Host != host || got.res.KeepAlives != 1 {
				t.Fatalf("later hold = %+v, want keep-alive and transfer", got)
			}
		}
		if len(j.slots) != 0 {
			t.Error("completed probe retained its pending slot")
		}
		if n := dials.Load(); n != 2 {
			t.Errorf("dials = %d, want one refusal and one shared retry", n)
		}
	})
}

func TestHoldProbeScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opts := JavaOptions{Dial: new(mctest.Backend).Dial}
		j := NewJava(nil, opts)
		check := func(replica *Java, b *routing.Binding) *holdProbe {
			p := replica.probe(t.Context(), b)
			<-p.done
			replica.probes.leave(p)
			return p
		}
		first := check(j, binding("srv", true))
		if check(j, binding("srv", true)) != first {
			t.Error("identical route rebuild repeated the probe")
		}
		if check(j, binding("other", true)) == first {
			t.Error("another route reused the probe")
		}
		if check(NewJava(nil, opts), binding("srv", true)) == first {
			t.Error("another replica reused the probe")
		}
		changed := binding("srv", true)
		changed.Backend.Endpoints = append(changed.Backend.Endpoints, netip.MustParseAddrPort("10.0.0.9:25565"))
		if check(j, changed) == first {
			t.Error("changed endpoint set reused the probe")
		}
	})
}

// TestHoldWhileProbing checks that a slow test dial to the backend neither
// stops the keep-alives nor outlasts the hold timeout.
func TestHoldWhileProbing(t *testing.T) {
	for _, c := range []struct {
		name               string
		holdTimeout, probe time.Duration
		transfer           bool
	}{
		{"the probe outlasts the hold", time.Second, 3 * time.Second, false},
		{"keep-alives during the probe", time.Minute, 25 * time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": holding("srv", c.holdTimeout)}}
				r.b["play.example.com"].Drain = true
				canceled := make(chan struct{})
				j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, DialTimeout: time.Minute, Log: slog.New(slog.DiscardHandler),
					Dial: func(ctx context.Context, _ string) (net.Conn, error) {
						select {
						case <-time.After(c.probe):
							conn, peer := net.Pipe()
							_ = peer.Close()
							return conn, nil
						case <-ctx.Done():
							close(canceled)
							return nil, ctx.Err()
						}
					}})
				done := joinHeld(connect(t.Context(), t, j), "play.example.com", 25565, 777)
				synctest.Wait()
				ready := holding("srv", c.holdTimeout)
				ready.Backend.Endpoints = []netip.AddrPort{endpoint}
				r.set("play.example.com", ready)

				got := <-done
				if !c.transfer {
					synctest.Wait()
					select {
					case <-canceled:
						if len(j.slots) != 0 {
							t.Error("canceled probe retained its pending slot")
						}
					default:
						t.Error("probe still running after the last hold timed out")
					}
				}
				switch {
				case got.err != nil:
					t.Fatal(got.err)
				case !c.transfer && (got.res.Host != "" || got.res.Held != c.holdTimeout):
					t.Errorf("held join = %+v; want the disconnect at the hold timeout (%v)", got.res, c.holdTimeout)
				case c.transfer && (got.res.Host == "" || got.res.KeepAlives != 2):
					t.Errorf("held join = %+v; want a transfer after keep-alives at 10s and 20s", got.res)
				}
			})
		})
	}
}

// TestHoldProbesTheCurrentEndpoint checks that a test dial that succeeds on
// an endpoint a rollout replaced meanwhile does not transfer the client.
func TestHoldProbesTheCurrentEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": holding("srv", time.Minute)}}
		replaced := holding("srv", time.Minute)
		replaced.Backend.Endpoints = []netip.AddrPort{netip.MustParseAddrPort("10.0.0.9:25565")}
		j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler), Dial: func(ctx context.Context, address string) (net.Conn, error) {
			if address != endpoint.String() {
				return nil, errors.New("connection refused")
			}
			r.set("play.example.com", replaced)
			return new(mctest.Backend).Dial(ctx, address)
		}})
		done := joinHeld(connect(t.Context(), t, j), "play.example.com", 25565, 777)
		synctest.Wait()
		ready := holding("srv", time.Minute)
		ready.Backend.Endpoints = []netip.AddrPort{endpoint}
		r.set("play.example.com", ready)
		if got := <-done; got.err != nil || got.res.Host != "" || got.res.Held != time.Minute {
			t.Errorf("held join = %+v, %v; want the disconnect at the hold timeout", got.res, got.err)
		}
	})
}

func TestHoldEnds(t *testing.T) {
	refusing := holding("srv", time.Minute)
	refusing.Backend.Endpoints = []netip.AddrPort{endpoint}
	// Routes whose endpoint takes connections.
	up := netip.MustParseAddrPort("10.0.0.2:25565")
	offlineUp := binding("srv", true)
	offlineUp.Unavailable.DisconnectMessage = "This server is offline."
	offlineUp.Backend.Endpoints = []netip.AddrPort{up}
	recreated := holding("srv", time.Minute)
	recreated.Route.UID = "uid-recreated"
	recreated.Unavailable.DisconnectMessage = "Recreated."
	recreated.Backend.Endpoints = []netip.AddrPort{up}
	updated := holding("srv", time.Minute)
	updated.Unavailable.DisconnectMessage = "Updated."
	for _, c := range []struct {
		name  string
		start *routing.Binding
		// then replaces the route once the client is held.
		then       func(r *fakeRouter)
		disconnect string
		after      time.Duration
	}{
		{"timeout", holding("srv", time.Minute), nil, "Starting.\nTry again soon.", time.Minute},
		// A ready endpoint that refuses connections would send the client
		// around in circles.
		{"the endpoint refuses connections", refusing, nil, "Starting.\nTry again soon.", time.Minute},
		{"the route disappears after a check saw a new message", holding("srv", time.Minute),
			func(r *fakeRouter) {
				r.set("play.example.com", updated)
				synctest.Sleep(holdPoll)
				r.set("play.example.com", nil)
			}, "Updated.", 2 * holdPoll},
		{"the route stops holding as it becomes available", holding("srv", time.Minute),
			func(r *fakeRouter) { r.set("play.example.com", offlineUp) }, "This server is offline.", holdPoll},
		{"the route is recreated, available", holding("srv", time.Minute),
			func(r *fakeRouter) { r.set("play.example.com", recreated) }, "Recreated.", holdPoll},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": c.start}}
				j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler),
					Dial: func(ctx context.Context, address string) (net.Conn, error) {
						if address == up.String() {
							return new(mctest.Backend).Dial(ctx, address)
						}
						return nil, errors.New("connection refused")
					}})
				done := joinHeld(connect(t.Context(), t, j), "play.example.com", 25565, 777)
				synctest.Wait()
				if c.then != nil {
					c.then(r)
				}
				got := <-done
				if got.err != nil || got.res.Host != "" || got.res.Disconnect != c.disconnect || got.res.Held != c.after {
					t.Errorf("held join = %+v, %v; want the disconnect %q after %v", got.res, got.err, c.disconnect, c.after)
				}
			})
		})
	}
	t.Run("the client leaves", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			j := NewJava(&fakeRouter{b: map[string]*routing.Binding{"play.example.com": holding("srv", time.Minute)}},
				JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler)})
			c := connect(t.Context(), t, j)
			done := joinHeld(c, "play.example.com", 25565, 777)
			synctest.Wait()
			if n := j.held.total; n != 1 {
				t.Fatalf("held = %d, want 1", n)
			}
			_ = c.Close()
			<-done
			synctest.Wait()
			if n := j.held.total; n != 0 {
				t.Errorf("held = %d after the client left", n)
			}
		})
	})
}

// loginAnswer joins with a protocol version and returns the ID of the
// gateway's first login packet.
func loginAnswer(t *testing.T, c net.Conn, host string, protocol int32) byte {
	t.Helper()
	go func() {
		_, _ = c.Write(append(mctest.Handshake(host, protocol, minecraft.IntentLogin), mctest.LoginStart("Steve", [16]byte{})...))
	}()
	_, payload, err := minecraft.ReadFrame(bufio.NewReader(c), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return payload[0]
}

func TestHoldOnlyWhatCanBeHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &fakeRouter{b: map[string]*routing.Binding{
			"hold.example.com": holding("hold", time.Minute), "plain.example.com": binding("plain", false),
		}}
		hooks := &fakeHooks{}
		j := NewJava(r, JavaOptions{Hooks: hooks, MaxHeld: 1, Dial: new(mctest.Backend).Dial, Log: slog.New(slog.DiscardHandler)})
		for _, tc := range []struct {
			host     string
			protocol int32
			why      string
		}{
			{"hold.example.com", 765, "1.20.3/1.20.4 have no transfers"},
			{"hold.example.com?_id=room", 0x40000001, "unknown protocol"},
			{"hold.example.com?bad=%ZZ", 778, "malformed transfer properties"},
			{"plain.example.com", 777, "the route does not ask for holds"},
		} {
			before, _, _ := hooks.get()
			if id := loginAnswer(t, connect(t.Context(), t, j), tc.host, tc.protocol); id != 0x00 {
				t.Errorf("%s: login answer 0x%02x, want a Login Disconnect", tc.why, id)
			}
			if after, _, _ := hooks.get(); after != before+1 {
				t.Errorf("%s: expected one wake on the fallback path", tc.why)
			}
		}
		if j.held.total != 0 {
			t.Fatal("nothing may be held")
		}

		done := joinHeld(connect(t.Context(), t, j), "hold.example.com", 25565, 777)
		synctest.Wait()
		if got, err := mctest.JoinHeld(connect(t.Context(), t, j), "hold.example.com", 25565, 777); err != nil || !got.LoginDisconnect {
			t.Errorf("over the limit: %+v, %v; want a Login Disconnect", got, err)
		}
		ready := holding("hold", time.Minute)
		ready.Backend.Endpoints = []netip.AddrPort{endpoint}
		r.set("hold.example.com", ready)
		if got := <-done; got.err != nil || got.res.Host != "hold.example.com" {
			t.Errorf("held join = %+v, %v", got.res, got.err)
		}
	})
}

// TestHoldTransfersOnShutdown checks that held clients move to another
// replica at once when this one stops: on shutdown, and when it stops
// serving because its Lease lapsed.
func TestHoldTransfersOnShutdown(t *testing.T) {
	for _, c := range []struct {
		name  string
		stop  func(cancel context.CancelFunc, r *fakeRouter)
		after time.Duration
	}{
		{"shutdown", func(cancel context.CancelFunc, _ *fakeRouter) { cancel() }, 0},
		{"not serving", func(_ context.CancelFunc, r *fakeRouter) { r.mu.Lock(); r.notServing = true; r.mu.Unlock() }, holdPoll},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &fakeRouter{b: map[string]*routing.Binding{"play.example.com": holding("srv", time.Minute)}}
				j := NewJava(r, JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler)})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := joinHeld(connect(ctx, t, j), "play.example.com?_id=room\x00FML3\x00", 25565, 778)
				synctest.Wait()
				c.stop(cancel, r)
				if got := <-done; got.err != nil || got.res.Host != "play.example.com" || got.res.Port != 25565 ||
					got.res.Properties["_id"] != "room" || got.res.Held != c.after {
					t.Errorf("held join = %+v, %v; want a transfer after %v", got.res, got.err, c.after)
				}
			})
		})
	}
}

func TestHoldIgnoresMalformedLogins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j := NewJava(&fakeRouter{b: map[string]*routing.Binding{"play.example.com": holding("srv", time.Minute)}},
			JavaOptions{Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler)})
		c := connect(t.Context(), t, j)
		// A Login Start without the UUID (pre-1.20.2 layout).
		ls := minecraft.Frame(0x00, minecraft.AppendString(nil, "Steve"))
		go func() {
			_, _ = c.Write(append(mctest.Handshake("play.example.com", 777, minecraft.IntentLogin), ls...))
		}()
		if b, _ := io.ReadAll(c); len(b) != 0 {
			t.Errorf("got %d bytes, want the connection closed", len(b))
		}
		synctest.Wait()
		if n := j.held.total; n != 0 {
			t.Errorf("held = %d after a malformed login", n)
		}
	})
}

func TestHoldLimitsShareAliasesAndReleasePeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := holding("a", time.Minute)
		r := &fakeRouter{b: map[string]*routing.Binding{"a.example.com": a, "alias.example.com": a, "b.example.com": holding("b", time.Minute)}}
		j := NewJava(r, JavaOptions{MaxPending: 1, MaxHeldPerRoute: 1, Hooks: &fakeHooks{}, Log: slog.New(slog.DiscardHandler)})
		c := connect(t.Context(), t, j)
		first := joinHeld(c, "a.example.com", 25565, 777)
		synctest.Wait()
		alias := connect(t.Context(), t, j)
		if got, err := mctest.JoinHeld(alias, "alias.example.com", 25565, 777); err != nil || !got.LoginDisconnect {
			t.Fatalf("alias: %+v, %v", got, err)
		}
		_ = alias.Close()
		synctest.Wait()
		other := connect(t.Context(), t, j)
		second := joinHeld(other, "b.example.com", 25565, 777)
		synctest.Wait()
		if j.held.total != 2 {
			t.Fatal("second route could not hold a player")
		}
		_ = c.Close()
		_ = other.Close()
		<-first
		<-second
		synctest.Wait()
		if len(j.held.byRoute)+len(j.held.byIP) != 0 {
			t.Fatal("released holds retained keys")
		}
	})
}

func TestSharedPeerHoldLimit(t *testing.T) {
	j := NewJava(nil, JavaOptions{MaxHeldPerIP: 2})
	reserve := func(addr string) func() {
		return j.reserveHold(net.TCPAddrFromAddrPort(netip.MustParseAddrPort(addr)), "a")
	}
	first := reserve("192.0.2.1:1")
	second := reserve("192.0.2.1:2")
	if first == nil || second == nil || reserve("[::ffff:192.0.2.1]:3") != nil {
		t.Fatal("expected two holds per IP across source ports")
	}
	other := reserve("192.0.2.2:1")
	if other == nil {
		t.Fatal("another IP was blocked")
	}
	first()
	retry := reserve("192.0.2.1:4")
	if retry == nil {
		t.Fatal("released peer slot unavailable")
	}
	retry()
	second()
	other()
}
