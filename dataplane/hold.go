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
	release := j.reserveHold(j.source, b.Route.UID)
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
	_ = conn.SetReadDeadline(time.Time{})
	heard, left := discardFrames(br)
	// The caller drains the connection after this returns, so the reader
	// must be gone.
	defer func() {
		_ = conn.SetReadDeadline(time.Now())
		<-left
	}()
	c := &heldClient{j: j, conn: conn, transfer: transfer, host: host, port: port, route: b.Route.UID, last: b}
	silence := time.NewTimer(holdClientTimeout)
	defer silence.Stop()

	if _, serving := j.router.Route(port, host); transferNow || !serving {
		// A serving replica takes the reconnect.
		c.write(transfer)
		return holdShutdown
	}
	deadline := time.NewTimer(b.Unavailable.HoldTimeout.Duration)
	defer deadline.Stop()
	poll := time.NewTicker(holdPoll)
	defer poll.Stop()
	keepAlive := time.NewTicker(holdKeepAlive)
	defer keepAlive.Stop()
	defer c.leaveProbe()
	for {
		var probed <-chan struct{}
		if c.probe != nil {
			probed = c.probe.done
		}
		select {
		case <-left:
			return holdClientLeft
		case <-heard:
			silence.Reset(holdClientTimeout)
		case <-silence.C:
			return holdClientLeft
		case <-ctx.Done():
			// Another replica takes the reconnect.
			c.write(transfer)
			return holdShutdown
		case <-deadline.C:
			return c.timedOut()
		case <-keepAlive.C:
			if !c.write(minecraft.ConfigKeepAlivePacket(rand.Int64())) {
				return holdClientLeft
			}
		case <-poll.C:
			if outcome := c.checkBackend(ctx); outcome != "" {
				return outcome
			}
		case <-probed:
			addr := c.probe.addr
			c.leaveProbe()
			if !addr.IsValid() {
				continue
			}
			// A probe that ends together with the hold does not extend it.
			select {
			case <-deadline.C:
				return c.timedOut()
			default:
			}
			if outcome := c.transferTo(addr); outcome != "" {
				return outcome
			}
		}
	}
}

// discardFrames reads and drops a held client's frames until it leaves,
// which closes left. heard holds a signal after each frame.
func discardFrames(br *bufio.Reader) (heard, left <-chan struct{}) {
	frames, done := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(done)
		for minecraft.DiscardFrame(br, maxHeldFrame) == nil {
			signal(frames)
		}
	}()
	return frames, done
}

// heldClient is a joining player in the configuration phase. Methods that
// return an outcome return "" while the hold goes on.
type heldClient struct {
	j        *Java
	conn     net.Conn
	transfer []byte // the packet that sends the client back to host
	host     string
	port     int32
	// route is the incarnation the client joined, and last how it was last
	// seen, for its disconnect message once it is gone.
	route types.UID
	last  *routing.Binding
	probe *holdProbe // the test connection waited for, if any
}

func (c *heldClient) write(p []byte) bool {
	_ = c.conn.SetWriteDeadline(time.Now().Add(c.j.opts.HandshakeTimeout))
	_, err := c.conn.Write(p)
	return err == nil
}

func (c *heldClient) disconnect(b *routing.Binding) {
	c.write(minecraft.ConfigDisconnectPacket(disconnectMessage(b, true)))
}

func (c *heldClient) timedOut() string {
	cur, _ := c.j.router.Route(c.port, c.host)
	c.disconnect(cmp.Or(cur, c.last))
	return holdTimedOut
}

func (c *heldClient) leaveProbe() {
	if c.probe != nil {
		c.j.probes.leave(c.probe)
		c.probe = nil
	}
}

// readyRoute ends the hold if the route is gone, was recreated or no longer
// asks for holds, and otherwise returns it while its backend can take the
// client.
func (c *heldClient) readyRoute() (ready *routing.Binding, outcome string) {
	cur, serving := c.j.router.Route(c.port, c.host)
	if cur != nil && cur.Route.UID == c.route {
		c.last = cur
	}
	switch {
	case !serving:
		// This replica stopped serving (its Lease lapsed): like a
		// shutdown, a serving replica takes the reconnect.
		c.write(c.transfer)
		return nil, holdShutdown
	case cur == nil:
		c.disconnect(c.last)
		return nil, holdReleased
	case cur.Route.UID != c.route || !asksForHolds(cur):
		c.disconnect(cur)
		return nil, holdReleased
	case available(cur):
		return cur, ""
	}
	return nil, ""
}

// checkBackend waits for a test connection to the current ready endpoints,
// dropping one to an earlier set.
func (c *heldClient) checkBackend(ctx context.Context) (outcome string) {
	cur, outcome := c.readyRoute()
	if outcome != "" {
		return outcome
	}
	if c.probe != nil && (cur == nil || !slices.Equal(c.probe.endpoints, cur.Backend.Endpoints)) {
		c.leaveProbe()
	}
	if cur != nil && c.probe == nil {
		c.probe = c.j.probe(ctx, cur)
	}
	return ""
}

// transferTo ends the hold with a transfer while the route still has the
// endpoint that answered. A rollout may have replaced it during the probe.
func (c *heldClient) transferTo(addr netip.AddrPort) (outcome string) {
	cur, outcome := c.readyRoute()
	switch {
	case outcome != "":
		return outcome
	case cur == nil || !slices.Contains(cur.Backend.Endpoints, addr):
		return ""
	case !c.write(c.transfer):
		return holdClientLeft
	}
	return holdTransferred
}

// available reports whether a route's backend can take a connection.
func available(b *routing.Binding) bool {
	return !b.Drain && b.Backend != nil && b.Backend.Resolved && len(b.Backend.Endpoints) > 0
}
