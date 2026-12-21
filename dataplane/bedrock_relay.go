package dataplane

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/qumine/gateway/nethernet"
	"github.com/qumine/gateway/routing"
)

const (
	// maxDatagram is the largest datagram the relay copies, either way.
	maxDatagram = 1500
	// pendingTTL is how long an answer's ICE username fragment waits for
	// the client's first STUN Binding Request.
	pendingTTL = 30 * time.Second
	// sessionIdleTimeout ends a session without a datagram either way. ICE
	// consent checks run every few seconds while a session is alive.
	sessionIdleTimeout = 60 * time.Second
	// sweepInterval is how often pending registrations and idle sessions
	// are expired.
	sweepInterval = 5 * time.Second
)

var (
	errRelayFull    = errors.New("too many Bedrock sessions on this gateway; try again later")
	errClientFull   = errors.New("too many Bedrock sessions from this address; try again later")
	errRelayStopped = errors.New("this gateway no longer serves this port; try again")
	errUfragTaken   = errors.New("the server's ICE username fragment is already registered")
)

// sessionLimits counts the pending and established sessions of a replica,
// in all and per client IP.
type sessionLimits struct {
	mu         sync.Mutex
	max, perIP int
	total      int
	byIP       map[netip.Addr]int
}

func (l *sessionLimits) check(ip netip.Addr) error {
	switch {
	case l.byIP[ip] >= l.perIP:
		return errClientFull
	case l.total >= l.max:
		return errRelayFull
	}
	return nil
}

func (l *sessionLimits) admit(ip netip.Addr) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.check(ip)
}

func (l *sessionLimits) acquire(ctx context.Context, ip netip.Addr) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	// A join can be canceled while waiting for the relay or budget lock.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := l.check(ip); err != nil {
		return err
	}
	l.total++
	l.byIP[ip]++
	return nil
}

func (l *sessionLimits) release(ip netip.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if l.byIP[ip]--; l.byIP[ip] <= 0 {
		delete(l.byIP, ip)
	}
}

// pending is a join the backend answered, waiting for the client's first
// STUN Binding Request.
type pending struct {
	host string
	bedrockPair
	route routing.RouteRef
	// client is the IP the join came from, which the limits count.
	client  netip.Addr
	expires time.Time
}

// Keep UDP addresses as values on the media path, including in tests.
type mediaSocket interface {
	ReadFromUDPAddrPort([]byte) (int, netip.AddrPort, error)
	WriteToUDPAddrPort([]byte, netip.AddrPort) (int, error)
	Close() error
}

// relay copies NetherNet media between the clients and backends of one
// listener port. A client address is bound to a backend by the USERNAME of
// its first STUN Binding Request, whose first half is an ICE username
// fragment a join registered; every later datagram from that address goes
// to that backend over the session's own socket, and every datagram from
// there back to the client. Nothing else is relayed, so the relay sends
// only to backends an answer named within pendingTTL.
//
// A stopped relay registers and binds nothing new but keeps relaying its
// sessions; it closes its socket once the last one ended.
type relay struct {
	b    *Bedrock
	port int32
	pc   mediaSocket
	// hard ends every session; conns counts them and cut those hard ended.
	hard  context.Context
	conns *sync.WaitGroup
	cut   *atomic.Int64

	mu       sync.Mutex
	pending  map[string]*pending
	sessions map[netip.AddrPort]*session
	// Registration and packet forwarding share mu. Avoid walking every
	// live session to check a new ICE username fragment.
	active  map[string]bool
	stopped bool
	closed  bool
	done    chan struct{}
}

func (b *Bedrock) newRelay(hard context.Context, pc mediaSocket, port int32, conns *sync.WaitGroup, cut *atomic.Int64) *relay {
	return &relay{b: b, port: port, pc: pc, hard: hard, conns: conns, cut: cut,
		pending: map[string]*pending{}, sessions: map[netip.AddrPort]*session{}, active: map[string]bool{}, done: make(chan struct{})}
}

// admit reports whether a join from client may register now.
func (r *relay) admit(client netip.Addr) error {
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return errRelayStopped
	}
	return r.b.limits.admit(client)
}

// register makes a backend's answer bindable for pendingTTL by its ICE
// username fragment.
func (r *relay) register(ctx context.Context, ufrag string, p pending) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopped:
		return errRelayStopped
	case r.pending[ufrag] != nil || r.active[ufrag]:
		return errUfragTaken
	}
	if err := r.b.limits.acquire(ctx, p.client); err != nil {
		return err
	}
	p.expires = time.Now().Add(pendingTTL)
	r.pending[ufrag] = &p
	bedrockPending.Inc()
	return nil
}

// A successful signaling response is only pending until the UDP handshake.
// Holding r.mu makes binding, expiry and shutdown mutually exclusive.
func (r *relay) finishPending(ufrag, result string) {
	delete(r.pending, ufrag)
	bedrockPending.Dec()
	bedrockJoins[result].Inc()
}

func (r *relay) dropPending(ufrag, result string) {
	r.b.limits.release(r.pending[ufrag].client)
	r.finishPending(ufrag, result)
}

// stop ends registrations and new sessions and drops the pending ones; the
// socket closes once no session is left.
func (r *relay) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for ufrag := range r.pending {
		r.dropPending(ufrag, "stopped")
	}
	r.closeIfDoneLocked()
}

// revive undoes stop, unless the socket closed already.
func (r *relay) revive() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.stopped = false
	return true
}

func (r *relay) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *relay) closeIfDoneLocked() {
	if r.stopped && !r.closed && len(r.sessions) == 0 {
		r.closed = true
		_ = r.pc.Close()
		close(r.done)
	}
}

// serve reads the client side until the socket closes, and expires pending
// registrations and idle sessions meanwhile.
func (r *relay) serve() {
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	go func() {
		for {
			select {
			case <-r.done:
				return
			case <-sweep.C:
				r.sweep()
			}
		}
	}()
	buf := make([]byte, maxDatagram+1)
	var backoff time.Duration
	for {
		n, from, err := r.pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			if r.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			backoff = retryRead(r.b.opts.Log, "bedrock", r.port, backoff, err, r.done)
			continue
		}
		backoff = 0
		if n > maxDatagram || !from.IsValid() {
			bedrockDrops["invalid"].Inc()
			continue
		}
		r.receive(from, buf[:n])
	}
}

// receive relays a datagram from a client, binding a session for the first
// STUN Binding Request of a registered username fragment.
func (r *relay) receive(from netip.AddrPort, data []byte) {
	// Normalize the session key but retain the socket's address for replies.
	client := netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
	r.mu.Lock()
	s := r.sessions[client]
	if s == nil {
		var err error
		if s, err = r.bindLocked(client, from, data); s == nil {
			r.mu.Unlock()
			if err != nil {
				r.b.opts.Log.LogAttrs(r.hard, slog.LevelDebug, "bedrock relay: not bound", slog.Int("port", int(r.port)), slog.String("reason", "media dial failed"))
			}
			return
		}
	}
	r.mu.Unlock()
	s.touch()
	if _, err := s.upstream.Write(data); err != nil {
		bedrockDrops["upstream_write"].Inc()
	}
}

// A pending join has no established session to preserve across reloads.
func (r *relay) stillReady(p *pending) bool {
	b, serving := r.b.router.Route(r.port, p.host)
	return serving && b != nil && b.Route.UID == p.route.UID && !b.Drain && p.ready(b.Bedrock)
}

// bindLocked starts a session for a client's first datagram, or returns
// nil.
func (r *relay) bindLocked(client, from netip.AddrPort, data []byte) (*session, error) {
	if r.stopped {
		bedrockDrops["stopped"].Inc()
		return nil, nil
	}
	ufrag, _, err := nethernet.BindingUsername(data)
	if err != nil {
		bedrockDrops["malformed"].Inc()
		return nil, nil
	}
	p := r.pending[ufrag]
	if p == nil {
		bedrockDrops["unknown"].Inc()
		return nil, nil
	}
	if !r.stillReady(p) {
		r.dropPending(ufrag, "unavailable")
		bedrockDrops["unavailable"].Inc()
		return nil, nil
	}
	upstream, err := r.b.opts.DialUDP(r.hard, p.media.String())
	if err != nil {
		bedrockDrops["dial"].Inc()
		return nil, err
	}
	// Apply can replace the snapshot while DialUDP is in progress.
	if !r.stillReady(p) {
		_ = upstream.Close()
		r.dropPending(ufrag, "unavailable")
		bedrockDrops["unavailable"].Inc()
		return nil, nil
	}
	r.finishPending(ufrag, "bound")
	s := &session{r: r, ufrag: ufrag, client: client, from: from, ip: p.client, upstream: upstream,
		count: &countedSession{hooks: r.b.opts.Hooks, route: p.route, delay: r.b.opts.CountDelay}}
	s.touch()
	r.sessions[client] = s
	r.active[ufrag] = true
	r.conns.Add(1)
	s.stopHard = context.AfterFunc(r.hard, func() {
		r.cut.Add(1)
		s.end()
	})
	s.count.start()
	openConnections.Inc()
	bedrockSessions.Inc()
	go s.pump()
	return s, nil
}

// sweep expires pending registrations and idle sessions.
func (r *relay) sweep() {
	now := time.Now()
	var idle []*session
	r.mu.Lock()
	for ufrag, p := range r.pending {
		if !now.Before(p.expires) {
			r.dropPending(ufrag, "expired")
		}
	}
	for _, s := range r.sessions {
		if now.Sub(time.Unix(0, s.last.Load())) >= sessionIdleTimeout {
			idle = append(idle, s)
		}
	}
	r.mu.Unlock()
	for _, s := range idle {
		s.end()
	}
}

// session is a client bound to a backend.
type session struct {
	r        *relay
	ufrag    string
	client   netip.AddrPort
	from     netip.AddrPort
	ip       netip.Addr
	upstream net.Conn
	count    *countedSession
	stopHard func() bool
	// last is when a datagram passed either way, in Unix nanoseconds.
	last atomic.Int64
	once sync.Once
}

func (s *session) touch() { s.last.Store(time.Now().UnixNano()) }

// pump copies the backend's datagrams to the client until the session ends.
func (s *session) pump() {
	defer s.end()
	buf := make([]byte, maxDatagram+1)
	for {
		n, err := s.upstream.Read(buf)
		if err != nil {
			// A backend that is not listening (yet) answers with ICMP,
			// which a connected socket reports as refused: the client's
			// next check tries again.
			if errors.Is(err, syscall.ECONNREFUSED) {
				continue
			}
			return
		}
		if n > maxDatagram {
			bedrockDrops["oversized_reply"].Inc()
			continue
		}
		s.touch()
		if _, err := s.r.pc.WriteToUDPAddrPort(buf[:n], s.from); err != nil {
			bedrockDrops["client_write"].Inc()
		}
	}
}

// end ends the session once: it closes its socket and gives back what it
// counted.
func (s *session) end() {
	s.once.Do(func() {
		_ = s.upstream.Close()
		r := s.r
		r.mu.Lock()
		if r.sessions[s.client] == s {
			delete(r.sessions, s.client)
			delete(r.active, s.ufrag)
		}
		r.b.limits.release(s.ip)
		r.closeIfDoneLocked()
		r.mu.Unlock()
		s.stopHard()
		s.count.close()
		openConnections.Dec()
		bedrockSessions.Dec()
		r.conns.Done()
	})
}
