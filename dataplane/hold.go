package dataplane

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/routing"
)

// See docs/hold.md.
const (
	DefaultMaxHeld = 1000
	// The client drops a connection that is silent for 30 seconds.
	holdKeepAlive = 10 * time.Second
	holdPoll      = 500 * time.Millisecond
	// holdClientTimeout drops a client that sent nothing, not even a
	// keep-alive answer.
	holdClientTimeout = 45 * time.Second
	// maxHeldFrame bounds client information, the brand and mod channels.
	maxHeldFrame      = 64 << 10
	maxLoginAckFrames = 4
)

func asksForHolds(b *routing.Binding) bool {
	return b.Unavailable != nil && b.Unavailable.HoldTimeout != nil && b.Unavailable.HoldTimeout.Duration > 0
}

// hold takes over a join to an unavailable route; with transferNow (this
// replica stopped serving or shuts down) it transfers the client right
// after the login. It returns false, having read nothing, when the client
// cannot be held.
func (j *pendingJava) hold(ctx context.Context, log *slog.Logger, conn net.Conn, br *bufio.Reader, hs minecraft.Handshake,
	port int32, b *routing.Binding, transferNow bool) bool {
	if !asksForHolds(b) {
		return false
	}
	profile, ok := minecraft.HoldProfileFor(hs.ProtocolVersion)
	if !ok {
		return false
	}
	release := j.reserveHold(conn.RemoteAddr(), b.Route.UID)
	if release == nil {
		holds[holdRefused].Inc()
		return false
	}
	defer release()
	// A malformed transfer target never enters configuration. Release
	// its reservation and let the caller send the normal disconnect.
	transfer, err := hs.TransferPacket(profile)
	if err != nil {
		holds[holdMalformed].Inc()
		return false
	}
	j.release()
	started := time.Now()
	heldConnections.Inc()
	defer func() {
		heldConnections.Dec()
		holdDuration.Observe(time.Since(started).Seconds())
	}()
	outcome := holdMalformed
	if j.holdLogin(conn, br, profile) {
		outcome = j.holdConfiguration(ctx, conn, br, transfer, hs.Hostname(), port, b, transferNow)
	}
	holds[outcome].Inc()
	log.LogAttrs(ctx, slog.LevelDebug, "hold ended", slog.String("outcome", outcome))
	return true
}

// holdLogin answers Login Start with an offline Login Success and waits
// for Login Acknowledged.
func (j *Java) holdLogin(conn net.Conn, br *bufio.Reader, profile minecraft.HoldProfile) bool {
	_ = conn.SetDeadline(time.Now().Add(j.opts.HandshakeTimeout))
	_, payload, err := minecraft.ReadFrame(br, minecraft.MaxLoginFrame)
	if err != nil {
		return false
	}
	ls, err := minecraft.ParseLoginStart(payload)
	if err != nil {
		return false
	}
	var session [16]byte
	binary.BigEndian.PutUint64(session[:8], rand.Uint64())
	binary.BigEndian.PutUint64(session[8:], rand.Uint64())
	if _, err := conn.Write(minecraft.LoginFinishedPacket(profile, ls, session)); err != nil {
		return false
	}
	for range maxLoginAckFrames {
		_, payload, err := minecraft.ReadFrame(br, minecraft.MaxLoginFrame)
		if err != nil {
			return false
		}
		if minecraft.IsLoginAcknowledged(payload) {
			return true
		}
	}
	return false
}

// holdConfiguration keeps the client in the configuration phase until the
// hold ends, and returns the outcome.
func (j *Java) holdConfiguration(ctx context.Context, conn net.Conn, br *bufio.Reader, transfer []byte,
	host string, port int32, b *routing.Binding, transferNow bool) string {
	// The client's frames are read and dropped; a silent client is gone.
	_ = conn.SetReadDeadline(time.Time{})
	heard := make(chan struct{}, 1)
	left := make(chan struct{})
	go func() {
		defer close(left)
		for {
			if err := minecraft.DiscardFrame(br, maxHeldFrame); err != nil {
				return
			}
			select {
			case heard <- struct{}{}:
			default:
			}
		}
	}()
	// The caller drains the connection after this returns, so the reader
	// must be gone.
	defer func() {
		_ = conn.SetReadDeadline(time.Now())
		<-left
	}()
	silence := time.NewTimer(holdClientTimeout)
	defer silence.Stop()
	write := func(p []byte) bool {
		_ = conn.SetWriteDeadline(time.Now().Add(j.opts.HandshakeTimeout))
		_, err := conn.Write(p)
		return err == nil
	}
	disconnect := func(b *routing.Binding) {
		write(minecraft.ConfigDisconnectPacket(disconnectMessage(b)))
	}
	// last is the held route as last seen, for its disconnect message once
	// it is gone.
	last := b
	timedOut := func() string {
		cur, _ := j.router.Route(port, host)
		disconnect(cmp.Or(cur, last))
		return holdTimedOut
	}
	// check ends the hold if the route is gone, was recreated or no longer
	// asks for holds, and otherwise returns it while its backend can take
	// the client.
	check := func() (*routing.Binding, string) {
		cur, serving := j.router.Route(port, host)
		if cur != nil && cur.Route.UID == b.Route.UID {
			last = cur
		}
		switch {
		case !serving:
			// This replica stopped serving (its Lease lapsed): like a
			// shutdown, a serving replica takes the reconnect.
			write(transfer)
			return nil, holdShutdown
		case cur == nil:
			disconnect(last)
			return nil, holdReleased
		case cur.Route.UID != b.Route.UID || !asksForHolds(cur):
			disconnect(cur)
			return nil, holdReleased
		case available(cur):
			return cur, ""
		}
		return nil, ""
	}

	if _, serving := j.router.Route(port, host); transferNow || !serving {
		// A serving replica takes the reconnect.
		write(transfer)
		return holdShutdown
	}
	timeout := b.Unavailable.HoldTimeout.Duration
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(holdPoll)
	defer poll.Stop()
	keepAlive := time.NewTicker(holdKeepAlive)
	defer keepAlive.Stop()
	var probe *holdProbe
	var probed <-chan struct{}
	defer func() {
		if probe != nil {
			j.probes.leave(probe)
		}
	}()
	for {
		select {
		case <-left:
			return holdClientLeft
		case <-heard:
			silence.Reset(holdClientTimeout)
		case <-silence.C:
			return holdClientLeft
		case <-ctx.Done():
			// Another replica takes the reconnect.
			write(transfer)
			return holdShutdown
		case <-deadline.C:
			return timedOut()
		case <-keepAlive.C:
			if !write(minecraft.ConfigKeepAlivePacket(rand.Int64())) {
				return holdClientLeft
			}
		case <-poll.C:
			cur, outcome := check()
			if outcome != "" {
				return outcome
			}
			if probe != nil && (cur == nil || !slices.Equal(probe.endpoints, cur.Backend.Endpoints)) {
				j.probes.leave(probe)
				probe, probed = nil, nil
			}
			if cur != nil && probe == nil {
				probe = j.probe(ctx, cur)
				if probe != nil {
					probed = probe.done
				}
			}
		case <-probed:
			addr := probe.addr
			j.probes.leave(probe)
			probe, probed = nil, nil
			if !addr.IsValid() {
				continue
			}
			select {
			case <-deadline.C:
				return timedOut()
			default:
			}
			cur, outcome := check()
			if outcome != "" {
				return outcome
			}
			// A rollout may have replaced the endpoint during the probe.
			if cur == nil || !slices.Contains(cur.Backend.Endpoints, addr) {
				continue
			}
			if !write(transfer) {
				return holdClientLeft
			}
			return holdTransferred
		}
	}
}

// available reports whether a route's backend can take a connection.
func available(b *routing.Binding) bool {
	return !b.Drain && b.Backend != nil && b.Backend.Resolved && len(b.Backend.Endpoints) > 0
}

// Each Java replica shares test connections, including fast refusals, for
// one poll interval. Routing snapshots keep endpoint sets sorted and immutable.
type holdProbes struct {
	mu      sync.Mutex
	byRoute map[types.UID][]*holdProbe
}

type holdProbe struct {
	endpoints []netip.AddrPort
	retry     time.Time
	done      chan struct{}
	addr      netip.AddrPort // published by closing done
	waiters   int
	cancel    context.CancelFunc
}

func (j *Java) probe(ctx context.Context, b *routing.Binding) *holdProbe {
	ps := &j.probes
	ps.mu.Lock()
	defer ps.mu.Unlock()
	uid := b.Route.UID
	for _, p := range ps.byRoute[uid] {
		if !slices.Equal(p.endpoints, b.Backend.Endpoints) {
			continue
		}
		select {
		case <-p.done:
			if !time.Now().Before(p.retry) {
				continue
			}
		default:
		}
		p.waiters++
		return p
	}
	// Reusing an in-flight or cached result costs no additional slot.
	// If full, let this waiter retry on its next poll.
	select {
	case j.slots <- struct{}{}:
	default:
		return nil
	}
	// A single player's departure must not cancel another player's dial.
	dialCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &holdProbe{
		endpoints: b.Backend.Endpoints,
		retry:     time.Now().Add(holdPoll),
		done:      make(chan struct{}),
		waiters:   1,
		cancel:    cancel,
	}
	if ps.byRoute == nil {
		ps.byRoute = make(map[types.UID][]*holdProbe)
	}
	ps.byRoute[uid] = append(ps.byRoute[uid], p)
	go func() {
		backend, addr, _ := j.connect(dialCtx, b)
		if backend != nil {
			_ = backend.Close()
		}
		cancel()
		<-j.slots
		p.addr = addr
		close(p.done)
		time.AfterFunc(time.Until(p.retry), func() { ps.expire(uid, p) })
	}()
	return p
}

func (ps *holdProbes) expire(uid types.UID, p *holdProbe) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	remaining := slices.DeleteFunc(ps.byRoute[uid], func(other *holdProbe) bool { return other == p })
	if len(remaining) == 0 {
		delete(ps.byRoute, uid)
	} else {
		ps.byRoute[uid] = remaining
	}
}

func (ps *holdProbes) leave(p *holdProbe) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p.waiters--
	if p.waiters == 0 {
		p.cancel()
	}
}
