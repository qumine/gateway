package voiceqa

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	g "github.com/qumine/gateway/api/gateway/v1alpha1"
	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/routing"
	"github.com/qumine/server/voice"
	"k8s.io/apimachinery/pkg/types"
)

func local(t *testing.T) *net.UDPConn {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func port(t *testing.T) netip.AddrPort {
	c := local(t)
	addr := c.LocalAddr().(*net.UDPAddr).AddrPort()
	_ = c.Close()
	return addr
}

type backend struct {
	plugin *net.UDPConn
	agent  *voice.Bridge
	ap     netip.AddrPort
}

func world(t *testing.T) *backend {
	game := local(t)
	b := &backend{game, voice.New(game.LocalAddr().(*net.UDPAddr).AddrPort()), port(t)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- b.agent.Run(ctx, b.ap.String()) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return b
}

func gateway(t *testing.T, worlds ...*backend) (*dataplane.Dataplane, netip.AddrPort, context.CancelFunc) {
	ctx, stop := context.WithCancel(t.Context())
	dp := dataplane.New(dataplane.Options{BindAddress: "127.0.0.1", Log: slog.Default()})
	ap := port(t)
	p := int32(ap.Port())
	s := &routing.Snapshot{Ports: map[int32]*routing.Port{p: {Key: p, Protocol: g.ListenerProtocolVoice}}, Bindings: map[types.NamespacedName]*routing.Binding{}}
	for i, b := range worlds {
		name := types.NamespacedName{Namespace: "fixture", Name: fmt.Sprint("world", i)}
		ep := &routing.Backend{Resolved: true, Endpoints: []netip.AddrPort{b.ap}, Media: []netip.AddrPort{b.ap}}
		s.Bindings[name] = &routing.Binding{Route: routing.RouteRef{NamespacedName: name, UID: types.UID(name.Name)}, Backend: ep, Voice: ep, VoiceListeners: []int32{p}}
	}
	dp.Apply(s)
	dp.SetServing(time.Now().Add(time.Minute))
	done := make(chan error, 1)
	go func() { done <- dp.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return dp, ap, stop
}

func read(c *net.UDPConn, wait time.Duration) ([]byte, netip.AddrPort) {
	b := make([]byte, 4000)
	if err := c.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return nil, netip.AddrPort{}
	}
	n, src, _ := c.ReadFromUDPAddrPort(b)
	return b[:n], src
}

func packet(n byte) []byte {
	b := make([]byte, 256)
	b[0] = 0xff
	b[16] = n
	binary.PutUvarint(b[17:], uint64(len(b)-19))
	for i := 19; i < len(b); i++ {
		b[i] = byte(i)
	}
	return b
}

func reg(b *backend, ids ...int) {
	var msg strings.Builder
	msg.WriteString("voice")
	for _, id := range ids {
		fmt.Fprintf(&msg, " 00000000-0000-0000-0000-%012x", id)
	}
	b.agent.Observe(msg.String())
}

func roundtrip(t *testing.T, c *net.UDPConn, edge netip.AddrPort, b *backend, n byte) netip.AddrPort {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		_, err := c.WriteToUDPAddrPort(packet(n), edge)
		if err != nil {
			t.Fatal(err)
		}
		d, from := read(b.plugin, 50*time.Millisecond)
		if len(d) == 0 {
			continue
		}
		if !bytes.Equal(d, packet(n)) {
			t.Fatalf("bad bytes %x", d[:min(len(d), 20)])
		}
		resp := []byte{0xff, 4, 4, 3, 2, 1}
		if _, err := b.plugin.WriteToUDPAddrPort(resp, from); err != nil {
			t.Fatal(err)
		}
		got, src := read(c, time.Second)
		if !bytes.Equal(got, resp) || src != edge {
			t.Fatalf("bad reply %x %v", got, src)
		}
		return from
	}
	t.Fatal("no response from", edge)
	return netip.AddrPort{}
}

func TestFailover(t *testing.T) {
	a, b := world(t), world(t)
	reg(a, 1)
	reg(b, 2)
	_, e1, kill := gateway(t, a, b)
	dp, e2, _ := gateway(t, a, b)
	first, second := local(t), local(t)
	old := roundtrip(t, first, e1, a, 1)
	roundtrip(t, second, e2, b, 2)
	kill()
	if now := roundtrip(t, first, e2, a, 1); now != old {
		t.Fatal("backend peer changed after failover")
	}
	stats := a.agent.Status()
	if len(stats.Sessions) != 1 || stats.Sessions[0].Handoffs != 1 || stats.Sessions[0].FromPlugin < 2 {
		t.Fatalf("missing handoff diagnostics %+v", stats)
	}
	if other := roundtrip(t, second, e2, a, 1); other == old {
		t.Fatal("same id from another NAT port hijacked peer")
	}
	reg(b, 1)
	time.Sleep(120 * time.Millisecond)
	drop := func() {
		t.Helper()
		if _, err := first.WriteToUDPAddrPort(packet(1), e2); err != nil {
			t.Fatal(err)
		}
		for _, w := range []*backend{a, b} {
			if d, _ := read(w.plugin, 100*time.Millisecond); len(d) > 0 {
				t.Fatal("unsafe packet was delivered")
			}
		}
	}
	drop()
	reg(b, 2)
	roundtrip(t, first, e2, a, 1)
	a.agent.Observe("voice ")
	drop()
	reg(a, 1)
	roundtrip(t, first, e2, a, 1)
	original := dp.Snapshot()
	drained := &routing.Snapshot{Ports: original.Ports, Bindings: map[types.NamespacedName]*routing.Binding{}}
	for k, bind := range original.Bindings {
		cloned := *bind
		cloned.Drain = true
		drained.Bindings[k] = &cloned
	}
	dp.Apply(drained)
	drop()
	dp.Apply(original)
	roundtrip(t, first, e2, a, 1)
	dp.Apply(&routing.Snapshot{Ports: original.Ports})
	drop()
}
