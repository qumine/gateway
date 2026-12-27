package dataplane

import (
	"bufio"
	"cmp"
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/proxyproto"
	"github.com/qumine/gateway/routing"
)

// Router resolves a connection to a route.
type Router interface {
	// Route returns the route serving host on a port (nil when none) and
	// whether this replica serves new connections at all.
	Route(port int32, host string) (*routing.Binding, bool)
}

// Hooks receives the events the control plane counts.
type Hooks interface {
	// WakeRequested is called for a join to an unavailable route with
	// unavailable.wakeOnJoin, and for a Bedrock status request when its
	// wake policy is OnDiscovery.
	WakeRequested(route routing.RouteRef)
	// SessionCounted is called when a connection becomes a counted
	// connection; release is called once when it closes.
	SessionCounted(route routing.RouteRef) (release func())
}

// JavaOptions controls pre-login deadlines, hold capacity and session accounting.
type JavaOptions struct {
	// TrustedJavaProxies, when nonempty, requires PROXY v2 from a listed peer.
	TrustedJavaProxies []netip.Prefix
	// HandshakeTimeout bounds reading the handshake and, for unavailable
	// routes, the status exchange.
	HandshakeTimeout time.Duration
	// DialTimeout bounds connecting to one backend endpoint.
	DialTimeout     time.Duration
	MaxPending      int
	MaxHeld         int
	MaxHeldPerIP    int
	MaxHeldPerRoute int
	// CountDelay replaces the minute a login stays open after its
	// Encryption Response before it is counted (tests).
	CountDelay time.Duration
	// Dial replaces the TCP dialer; DialTimeout still bounds each attempt.
	Dial func(ctx context.Context, address string) (net.Conn, error)
	// Hooks is required.
	Hooks Hooks
	Log   *slog.Logger
}

// Defaults of the options with flags.
const (
	DefaultMaxPending       = 1024
	DefaultHandshakeTimeout = 10 * time.Second
	DefaultDialTimeout      = 5 * time.Second
	DefaultShutdownTimeout  = 30 * time.Second
)

const (
	// countDelay is how long a login must stay open after its Encryption
	// Response to become a counted connection.
	countDelay = time.Minute
	// legacyWait is how long a legacy ping may take to show its form.
	legacyWait    = time.Second
	lingerTimeout = 2 * time.Second
	lingerBytes   = 64 << 10
)

// Java shares admission limits across all Java listeners of one replica.
type Java struct {
	router Router
	opts   JavaOptions
	held   holdLimits
	slots  chan struct{}
	probes holdProbes
}

// NewJava applies timeout defaults. The caller supplies session hooks and the logger.
func NewJava(router Router, opts JavaOptions) *Java {
	opts.HandshakeTimeout = cmp.Or(opts.HandshakeTimeout, DefaultHandshakeTimeout)
	opts.DialTimeout = cmp.Or(opts.DialTimeout, DefaultDialTimeout)
	opts.MaxHeld = cmp.Or(opts.MaxHeld, DefaultMaxHeld)
	opts.CountDelay = cmp.Or(opts.CountDelay, countDelay)
	if opts.Dial == nil {
		opts.Dial = dialTCP
	}
	return &Java{
		router: router, opts: opts,
		slots: make(chan struct{}, cmp.Or(opts.MaxPending, DefaultMaxPending)),
		held:  holdLimits{byIP: make(map[netip.Addr]int), byRoute: make(map[types.UID]int)},
	}
}

// serveConn serves one admitted connection, which the data plane closes
// when it returns. ctx ends when the data plane shuts down, and hard when the
// connections still open must end.
func (j *pendingJava) serveConn(ctx, hard context.Context, conn net.Conn, port int32) {
	defer j.release()
	log := j.opts.Log
	debug := log.Enabled(ctx, slog.LevelDebug)
	deadline := time.Now().Add(j.opts.HandshakeTimeout)
	_ = conn.SetReadDeadline(deadline)
	// This buffer lives for the whole session. Larger login frames are
	// read directly into their own storage by ReadFrame.
	br := bufio.NewReaderSize(conn, 1536)
	j.source, j.destination = conn.RemoteAddr(), conn.LocalAddr()
	if len(j.opts.TrustedJavaProxies) > 0 {
		peer, ok := j.source.(*net.TCPAddr)
		if !ok || !slices.ContainsFunc(j.opts.TrustedJavaProxies, func(p netip.Prefix) bool {
			return p.Contains(peer.AddrPort().Addr().Unmap())
		}) {
			recordHandshake("unknown", resultMalformed)
			return
		}
		src, dst, err := proxyproto.ReadV2(br)
		if err != nil {
			recordHandshake("unknown", resultMalformed)
			return
		}
		j.source, j.destination = src, dst
	}
	first, err := br.Peek(1)
	if err != nil {
		recordHandshake("unknown", resultMalformed)
		return
	}
	if first[0] == minecraft.LegacyPingByte {
		// Legacy clients send a short ping and wait for the answer, so the
		// bytes that tell the forms apart are only waited for briefly.
		if short := time.Now().Add(legacyWait); short.Before(deadline) {
			_ = conn.SetReadDeadline(short)
		}
		if head, _ := br.Peek(3); !minecraft.StartsHandshake(head) {
			j.serveLegacy(ctx, hard, log, conn, br, port)
			return
		}
		_ = conn.SetReadDeadline(deadline)
	}
	if first[0] == minecraft.LegacyLoginByte {
		j.serveLegacyLogin(ctx, hard, log, conn, br, port)
		return
	}
	raw, payload, err := minecraft.ReadFrame(br, minecraft.MaxHandshake)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelDebug, "reading handshake", slog.Int("port", int(port)))
		recordHandshake("unknown", resultMalformed)
		return
	}
	hs, err := minecraft.ParseHandshake(payload)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelDebug, "parsing handshake", slog.Int("port", int(port)), slog.Any("err", err))
		recordHandshake("unknown", resultMalformed)
		return
	}
	host := hs.Hostname()
	b, serving := j.router.Route(port, host)
	if !serving || b == nil {
		log.LogAttrs(ctx, slog.LevelDebug, "no route", slog.String("host", host), slog.Int("port", int(port)), slog.Bool("serving", serving))
		recordHandshake(hs.Intent.String(), resultNoRoute)
		closeGracefully(conn, br)
		return
	}
	backend, cur, why := j.forward(ctx, port, host, b)
	if debug && backend == nil {
		log = log.With("route", b.Route.String(), "port", port, "intent", hs.Intent.String())
	}
	switch {
	case backend != nil:
		recordHandshake(hs.Intent.String(), resultProxied)
		j.proxy(hard, log, conn, br, backend, raw, hs.Intent.IsLogin(), cur)
	case cur == nil:
		log.LogAttrs(ctx, slog.LevelDebug, "not forwarded", slog.String("reason", why))
		recordHandshake(hs.Intent.String(), resultNoRoute)
		if hs.Intent.IsLogin() {
			j.hold(ctx, log, conn, br, hs, port, b, true)
		}
		closeGracefully(conn, br)
	default:
		log.LogAttrs(ctx, slog.LevelDebug, "backend unavailable", slog.String("reason", why))
		j.unavailable(ctx, log, conn, br, hs, port, cur)
	}
}

// connect dials a ready endpoint of the route's backend and returns it with
// its address, or says why the backend is unavailable.
func (j *Java) connect(ctx context.Context, b *routing.Binding) (net.Conn, netip.AddrPort, string) {
	switch {
	case b.Drain:
		return nil, netip.AddrPort{}, "drained"
	case !b.Backend.Resolved:
		return nil, netip.AddrPort{}, b.Backend.Message
	case len(b.Backend.Endpoints) == 0:
		return nil, netip.AddrPort{}, "no ready endpoint"
	}
	eps := b.Backend.Endpoints
	conn, i, err := dialEndpoint(ctx, "java", eps, j.opts.DialTimeout, j.opts.Dial)
	if err != nil {
		return nil, netip.AddrPort{}, "dial failed"
	}
	return conn, eps[i], ""
}

// forward dials the route's backend and returns it with the route as it is
// now, or the route to answer for (nil when this replica stopped serving or
// shuts down) and why. The state is read again after the dial: an
// acknowledged drain, removal or replacement promises no replica forwards.
func (j *Java) forward(ctx context.Context, port int32, host string, b *routing.Binding) (net.Conn, *routing.Binding, string) {
	backend, addr, why := j.connect(ctx, b)
	cur, serving := j.router.Route(port, host)
	if !serving || ctx.Err() != nil {
		if backend != nil {
			_ = backend.Close()
		}
		return nil, nil, "this replica stopped serving during the dial"
	}
	if backend != nil {
		if cur != nil && cur.Route.UID == b.Route.UID && available(cur) && slices.Contains(cur.Backend.Endpoints, addr) {
			return backend, cur, ""
		}
		_ = backend.Close()
		why = "the route changed during the dial"
	}
	return nil, cmp.Or(cur, b), why
}

// unavailable answers server list pings with a status, and joins with a
// hold or a disconnect message.
func (j *pendingJava) unavailable(ctx context.Context, log *slog.Logger, conn net.Conn, br *bufio.Reader, hs minecraft.Handshake,
	port int32, b *routing.Binding) {
	defer closeGracefully(conn, br)
	u := b.Unavailable
	if u == nil {
		recordHandshake(hs.Intent.String(), resultClosed)
		return
	}
	recordHandshake(hs.Intent.String(), resultUnavailable)
	if hs.Intent.IsLogin() {
		if u.WakeOnJoin {
			wakes["java_login"].Inc()
			j.opts.Hooks.WakeRequested(b.Route)
		}
		if j.hold(ctx, log, conn, br, hs, port, b, false) {
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(j.opts.HandshakeTimeout))
		_, _ = conn.Write(minecraft.LoginDisconnectPacket(disconnectMessage(b, true)))
		return
	}
	// Status Request, then Ping; some clients only ping. The dial may have
	// used up the handshake's read deadline.
	_ = conn.SetDeadline(time.Now().Add(j.opts.HandshakeTimeout))
	for range 2 {
		_, payload, err := minecraft.ReadFrame(br, 64)
		if err != nil {
			return
		}
		kind, ping := minecraft.ParseStatusRequest(payload)
		switch kind {
		case minecraft.StatusRequestStatus:
			st := minecraft.UnavailableStatus(hs.ProtocolVersion, unavailableMOTD(u, true))
			st.Favicon = u.JavaIcon
			st.Players.Max = int(u.JavaMaxPlayers)
			if _, err := conn.Write(minecraft.StatusResponsePacket(st)); err != nil {
				return
			}
		case minecraft.StatusRequestPing:
			_, _ = conn.Write(minecraft.PongPacket(ping))
			return
		default:
			return
		}
	}
}

// serveLegacy answers a pre-1.7 server list ping, read until the deadline
// already set on conn. Only the 1.6 form names a hostname. The others get
// the same answer for every server, since a client without one shows the
// server as unreachable.
func (j *pendingJava) serveLegacy(ctx, hard context.Context, log *slog.Logger, conn net.Conn, br *bufio.Reader, port int32) {
	buf := make([]byte, 0, minecraft.MaxLegacyPing)
	for len(buf) < cap(buf) {
		n, err := br.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if _, complete := minecraft.ParseLegacyPing(buf); complete || err != nil {
			break
		}
	}
	p, _ := minecraft.ParseLegacyPing(buf)
	if !p.HasHost {
		result := resultClosed
		_ = conn.SetWriteDeadline(time.Now().Add(j.opts.HandshakeTimeout))
		if _, err := conn.Write(minecraft.HostlessStatusPacket(buf)); err == nil {
			result = resultLegacy
		}
		recordHandshake("legacy", result)
		closeGracefully(conn, br)
		return
	}
	host := minecraft.ServerHostname(p.Hostname)
	b, serving := j.router.Route(port, host)
	if !serving || b == nil {
		recordHandshake("legacy", resultNoRoute)
		closeGracefully(conn, br)
		return
	}
	backend, b, _ := j.forward(ctx, port, host, b)
	switch {
	case backend != nil:
		recordHandshake("legacy", resultProxied)
		j.proxy(hard, log, conn, br, backend, buf, false, b)
		return
	case b == nil:
		recordHandshake("legacy", resultNoRoute)
		closeGracefully(conn, br)
		return
	}
	result := resultClosed
	if b.Unavailable != nil {
		_ = conn.SetWriteDeadline(time.Now().Add(j.opts.HandshakeTimeout))
		if _, err := conn.Write(minecraft.LegacyKickPacket(p, unavailableMOTD(b.Unavailable, true))); err == nil {
			result = resultLegacy
		}
	}
	recordHandshake("legacy", result)
	closeGracefully(conn, br)
}

// serveLegacyLogin routes a login from Minecraft 1.3 to 1.6 by the hostname
// in its first packet. These clients cannot be held or transferred.
func (j *pendingJava) serveLegacyLogin(ctx, hard context.Context, log *slog.Logger, conn net.Conn, br *bufio.Reader, port int32) {
	raw, host, err := minecraft.ReadLegacyLogin(br)
	if err != nil {
		log.LogAttrs(ctx, slog.LevelDebug, "reading legacy login", slog.Int("port", int(port)), slog.Any("err", err))
		recordHandshake("unknown", resultMalformed)
		return
	}
	b, serving := j.router.Route(port, host)
	if !serving || b == nil {
		log.LogAttrs(ctx, slog.LevelDebug, "no route", slog.Int("port", int(port)), slog.String("host", host), slog.Bool("serving", serving))
		recordHandshake("login", resultNoRoute)
		closeGracefully(conn, br)
		return
	}
	backend, b, _ := j.forward(ctx, port, host, b)
	switch {
	case backend != nil:
		recordHandshake("login", resultProxied)
		j.proxy(hard, log, conn, br, backend, raw, true, b)
		return
	case b == nil:
		recordHandshake("login", resultNoRoute)
	case b.Unavailable == nil:
		recordHandshake("login", resultClosed)
	default:
		recordHandshake("login", resultUnavailable)
		if b.Unavailable.WakeOnJoin {
			wakes["java_login"].Inc()
			j.opts.Hooks.WakeRequested(b.Route)
		}
		_ = conn.SetWriteDeadline(time.Now().Add(j.opts.HandshakeTimeout))
		_, _ = conn.Write(minecraft.LegacyDisconnectPacket(disconnectMessage(b, true)))
	}
	closeGracefully(conn, br)
}

type closeWriter interface{ CloseWrite() error }

// closeGracefully lets the client read what was written before closing:
// closing with unread input sends a reset, which can discard the response.
func closeGracefully(conn net.Conn, br *bufio.Reader) {
	if cw, ok := conn.(closeWriter); ok {
		_ = cw.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(lingerTimeout))
	_, _ = io.CopyN(io.Discard, br, lingerBytes)
	_ = conn.Close()
}
