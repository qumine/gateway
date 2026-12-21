package dataplane

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/nethernet"
	"github.com/qumine/gateway/routing"
)

// Bedrock signaling limits.
const (
	// maxSignalingHeader bounds a request's and a backend response's
	// header.
	maxSignalingHeader = 8 << 10
	// maxSignalingBody bounds a request's and a backend response's body.
	maxSignalingBody = nethernet.MaxSDPBytes
	// signalingHeaderTimeout bounds reading a request's header.
	signalingHeaderTimeout = 5 * time.Second
	signalingIdleTimeout   = 30 * time.Second
	// maxCachedStatuses bounds the backend versions remembered for the
	// unavailable status.
	maxCachedStatuses = 10000
)

// Defaults of the Bedrock options with flags.
const (
	DefaultBedrockMaxSessions = 10000
	// DefaultBedrockMaxSessionsPerIP bounds the pending and established
	// sessions of one client IP.
	DefaultBedrockMaxSessionsPerIP = 8
)

// A route must also opt into wakeOnJoin. These policies only affect Bedrock.
const (
	OnJoin      = "OnJoin"
	OnDiscovery = "OnDiscovery"
	Disabled    = "Disabled"
)

// BedrockOptions configures the signaling connection separately from UDP media limits.
type BedrockOptions struct {
	TLSConfig       *tls.Config // optional termination on the signaling socket only
	JoinWaitTimeout time.Duration
	WakePolicy      string
	// AdvertiseAddresses are the IPs the relay names as candidates in the
	// SDP answers, at most nethernet.MaxAdvertiseAddresses. Without them
	// routing accepts no Bedrock listener.
	AdvertiseAddresses []netip.Addr
	AdvertisePort      uint16 // Public UDP port in SDP. Zero follows each listener.
	// RequestTimeout bounds reading a signaling request after its header
	// and the exchange with the backend.
	RequestTimeout time.Duration
	// DialTimeout bounds connecting to one backend endpoint.
	DialTimeout time.Duration
	// MaxSessions bounds the relay sessions of the replica, pending and
	// established; MaxSessionsPerIP those of one client IP.
	MaxSessions      int
	MaxSessionsPerIP int
	// CountDelay is how long a relay session must last to become a counted
	// connection (the minute of a Java login, by default).
	CountDelay time.Duration
	// Dial replaces dialing TCP to a backend's signaling port with
	// DialTimeout, DialUDP connecting a UDP socket to its media port.
	Dial    func(ctx context.Context, address string) (net.Conn, error)
	DialUDP func(ctx context.Context, address string) (net.Conn, error)
	// Hooks is required.
	Hooks Hooks
	Log   *slog.Logger
}

// Bedrock serves Bedrock Edition joins (NetherNet): the signaling requests
// over HTTP on a listener's TCP socket, and the media through a relay on its
// UDP socket.
type Bedrock struct {
	router  Router
	opts    BedrockOptions
	waiters *sessionLimits
	limits  *sessionLimits

	mu       sync.Mutex
	statuses map[types.UID]backendVersion
}

// backendVersion is what the unavailable status repeats from a backend's
// last status.
type backendVersion struct {
	protocol int
	version  string
}

// NewBedrock shares the session budget and last known server versions across listeners.
func NewBedrock(router Router, opts BedrockOptions) *Bedrock {
	opts.RequestTimeout = cmp.Or(opts.RequestTimeout, DefaultHandshakeTimeout)
	opts.DialTimeout = cmp.Or(opts.DialTimeout, DefaultDialTimeout)
	opts.MaxSessions = cmp.Or(opts.MaxSessions, DefaultBedrockMaxSessions)
	opts.MaxSessionsPerIP = cmp.Or(opts.MaxSessionsPerIP, DefaultBedrockMaxSessionsPerIP)
	opts.CountDelay = cmp.Or(opts.CountDelay, countDelay)
	if opts.Dial == nil {
		opts.Dial = dialTCP
	}
	if opts.DialUDP == nil {
		d := &net.Dialer{}
		opts.DialUDP = func(ctx context.Context, address string) (net.Conn, error) {
			return d.DialContext(ctx, "udp", address)
		}
	}
	return &Bedrock{router: router, opts: opts, statuses: map[types.UID]backendVersion{},
		// Waiting offers retain up to 64 KiB each. Keep a separate budget
		// so sleeping routes cannot exhaust media sessions.
		waiters: &sessionLimits{max: 128, perIP: 8, byIP: map[netip.Addr]int{}},
		limits:  &sessionLimits{max: opts.MaxSessions, perIP: opts.MaxSessionsPerIP, byIP: map[netip.Addr]int{}}}
}

func (b *Bedrock) server(port int32, r *relay) *http.Server {
	return &http.Server{
		Handler:           &signaling{b: b, port: port, relay: r},
		ReadHeaderTimeout: signalingHeaderTimeout,
		ReadTimeout:       signalingHeaderTimeout + b.opts.RequestTimeout,
		WriteTimeout:      signalingHeaderTimeout + 2*b.opts.RequestTimeout + b.opts.JoinWaitTimeout,
		IdleTimeout:       signalingIdleTimeout,
		MaxHeaderBytes:    maxSignalingHeader,
		ErrorLog:          slog.NewLogLogger(b.opts.Log.Handler(), slog.LevelDebug),
	}
}

type signaling struct {
	b     *Bedrock
	port  int32
	relay *relay
}

const joinPath = "/v1/join"

func (s *signaling) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	host := minecraft.ServerHostname(req.Host)
	if req.TLS != nil && (req.TLS.ServerName == "" || minecraft.ServerHostname(req.TLS.ServerName) != host) {
		plain(w, http.StatusMisdirectedRequest, "the TLS hostname does not match the server address")
		return
	}
	route, serving := s.b.router.Route(s.port, host)
	if !serving || route == nil {
		plain(w, http.StatusNotFound, "no server at this address")
		return
	}
	switch rest, sub := strings.CutPrefix(req.URL.Path, joinPath+"/"); {
	case req.URL.Path == joinPath:
		if req.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			plain(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.status(w, req, host, route)
	case sub:
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			plain(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		// NetworkID is opaque. It must remain one path segment at the backend.
		if rest == "" || rest == "." || rest == ".." || strings.ContainsAny(rest, "/\\\x00\r\n") {
			plain(w, http.StatusBadRequest, "invalid network ID")
			return
		}
		s.join(w, req, host, route)
	default:
		plain(w, http.StatusNotFound, "not found")
	}
}

// status answers GET /v1/join: the backend's status, or the unavailable
// status. Discovery can wake a server only when explicitly enabled.
func (s *signaling) status(w http.ResponseWriter, req *http.Request, host string, route *routing.Binding) {
	res, cur, _, why := s.forward(req, host, route, nil, false)
	if req.Context().Err() != nil {
		return
	}
	if res != nil {
		if res.code >= 200 && res.code < 300 {
			s.b.remember(cur.Route.UID, res.body)
		}
		res.writeTo(w)
		return
	}
	s.debug(req.Context(), route, "bedrock status unavailable", why)
	if cur == nil || cur.Unavailable == nil {
		plain(w, http.StatusServiceUnavailable, defaultDisconnectMessage)
		return
	}
	policy := BedrockWakePolicy(s.b.opts.WakePolicy, cur)
	if cur.Route.UID == route.Route.UID && cur.Unavailable.WakeOnJoin && policy == OnDiscovery {
		wakes["bedrock_discovery"].Inc()
		s.b.opts.Hooks.WakeRequested(cur.Route)
	}
	v := s.b.version(cur.Route.UID)
	u := cur.Unavailable
	if v.version == "" {
		v = backendVersion{protocol: int(u.BedrockProtocol), version: u.BedrockVersion}
	}
	body, _ := json.Marshal(nethernet.Status{
		Name: unavailableMOTD(u, policy != Disabled), Protocol: v.protocol, Version: v.version,
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// BedrockWakePolicy applies the administrator's ceiling to a route.
func BedrockWakePolicy(admin string, b *routing.Binding) string {
	if b == nil || b.Unavailable == nil || admin == Disabled || b.Unavailable.BedrockWakePolicy == Disabled {
		return Disabled
	}
	if admin == OnDiscovery && (b.Unavailable.BedrockWakePolicy == "" || b.Unavailable.BedrockWakePolicy == OnDiscovery) {
		return OnDiscovery
	}
	return OnJoin
}

func (s *signaling) waitTimeout(b *routing.Binding) time.Duration {
	if BedrockWakePolicy(s.b.opts.WakePolicy, b) == Disabled || b.Unavailable.BedrockJoinWaitTimeout == nil ||
		(b.Drain && !b.Unavailable.WakeOnJoin) {
		return 0
	}
	return min(s.b.opts.JoinWaitTimeout, b.Unavailable.BedrockJoinWaitTimeout.Duration)
}

func readyForJoin(b *routing.Binding) bool {
	be := b.Bedrock
	return !b.Drain && be != nil && be.Resolved && len(be.Endpoints) > 0 && len(be.Media) == len(be.Endpoints)
}

// A controller can clear wakeOnJoin before endpoints appear. Only admission
// requires it while undrained. A shorter timeout applies from the original start.
func (s *signaling) waitReady(ctx context.Context, host string, route *routing.Binding, client netip.Addr, timeout time.Duration) *routing.Binding {
	start := time.Now()
	// Give short waits multiple readiness checks before their deadline.
	poll := min(250*time.Millisecond, max(time.Nanosecond, timeout/10))
	timer := time.NewTimer(poll)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.relay.done:
			return nil
		case <-timer.C:
		}
		cur, serving := s.b.router.Route(s.port, host)
		if !serving || cur == nil || cur.Route.UID != route.Route.UID || ctx.Err() != nil || s.relay.admit(client) != nil {
			return nil
		}
		timeout = min(timeout, s.waitTimeout(cur))
		left := timeout - time.Since(start)
		if left <= 0 {
			return nil
		}
		if readyForJoin(cur) {
			return cur
		}
		timer.Reset(min(left, poll))
	}
}

func (s *signaling) wakeJoin(b *routing.Binding) {
	wakes["bedrock_join"].Inc()
	s.b.opts.Hooks.WakeRequested(b.Route)
}

// join answers POST /v1/join/{networkID}: it forwards the offer without
// candidates, and answers with the backend's answer naming the relay, whose
// ICE username fragment it registers with the relay.
func (s *signaling) join(w http.ResponseWriter, req *http.Request, host string, route *routing.Binding) {
	if mt, _, err := mime.ParseMediaType(req.Header.Get("Content-Type")); err != nil || mt != "application/sdp" {
		bedrockJoins["malformed"].Inc()
		plain(w, http.StatusUnsupportedMediaType, "the offer must be application/sdp")
		return
	}
	offer, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxSignalingBody))
	if err != nil {
		if req.Context().Err() != nil {
			return
		}
		bedrockJoins["malformed"].Inc()
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			plain(w, http.StatusRequestEntityTooLarge, "the offer is too large")
		}
		return
	}
	offer, err = nethernet.RewriteOffer(offer)
	if err != nil {
		bedrockJoins["malformed"].Inc()
		plain(w, http.StatusBadRequest, "invalid offer")
		return
	}
	client := clientAddr(req)
	if err := s.relay.admit(client); err != nil {
		s.refuse(req.Context(), w, route, err)
		return
	}
	// Reading the offer may span a reload. Never wake a replacement.
	cur, serving := s.b.router.Route(s.port, host)
	if !serving || cur == nil || cur.Route.UID != route.Route.UID || req.Context().Err() != nil {
		s.refuse(req.Context(), w, route, errRelayStopped)
		return
	}
	waited := false
	if timeout := s.waitTimeout(cur); timeout > 0 && cur.Unavailable.WakeOnJoin && !readyForJoin(cur) {
		s.wakeJoin(cur)
		if err := s.b.waiters.acquire(req.Context(), client); err != nil {
			s.refuse(req.Context(), w, cur, err)
			return
		}
		ready := s.waitReady(req.Context(), host, cur, client, timeout)
		s.b.waiters.release(client)
		if req.Context().Err() != nil {
			return
		}
		if ready == nil {
			bedrockJoins["unavailable"].Inc()
			latest, serving := s.b.router.Route(s.port, host)
			if !serving || latest == nil || latest.Route.UID != route.Route.UID {
				latest = nil
			}
			plain(w, http.StatusServiceUnavailable, disconnectMessage(latest, BedrockWakePolicy(s.b.opts.WakePolicy, latest) != Disabled))
			return
		}
		cur, waited = ready, true
	}
	res, cur, ep, why := s.forward(req, host, cur, offer, waited)
	if req.Context().Err() != nil {
		return
	}
	if res == nil {
		bedrockJoins["unavailable"].Inc()
		s.debug(req.Context(), route, "bedrock join unavailable", why)
		allowed := BedrockWakePolicy(s.b.opts.WakePolicy, cur) != Disabled && cur.Route.UID == route.Route.UID
		if !waited && allowed && cur.Unavailable.WakeOnJoin {
			s.wakeJoin(cur)
		}
		plain(w, http.StatusServiceUnavailable, disconnectMessage(cur, allowed))
		return
	}
	if res.code < 200 || res.code >= 300 {
		bedrockJoins["rejected"].Inc()
		res.writeTo(w)
		return
	}
	port := cmp.Or(s.b.opts.AdvertisePort, uint16(s.port))
	ufrag, answer, err := nethernet.RewriteAnswer(res.body, s.b.opts.AdvertiseAddresses, port)
	if err != nil {
		bedrockJoins["error"].Inc()
		s.debug(req.Context(), cur, "bedrock join failed", "invalid SDP answer")
		plain(w, http.StatusBadGateway, "the server sent an invalid answer")
		return
	}
	if err := s.relay.register(req.Context(), ufrag, pending{host: host, bedrockPair: ep, route: cur.Route, client: client}); err != nil {
		s.refuse(req.Context(), w, cur, err)
		return
	}
	w.Header().Set("Content-Type", "application/sdp")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer)
}

// Log the route and bounded failure reasons. Signaling payloads and
// backend error strings can contain private negotiation identifiers.
func (s *signaling) debug(ctx context.Context, route *routing.Binding, msg, reason string) {
	if s.b.opts.Log.Enabled(ctx, slog.LevelDebug) {
		s.b.opts.Log.DebugContext(ctx, msg, "route", route.Route.String(), "port", s.port, "reason", reason)
	}
}

func (s *signaling) refuse(ctx context.Context, w http.ResponseWriter, route *routing.Binding, err error) {
	if ctx.Err() != nil {
		return
	}
	switch err {
	case errRelayFull, errClientFull:
		bedrockJoins["limited"].Inc()
	case errRelayStopped:
		bedrockJoins["stopped"].Inc()
	default:
		bedrockJoins["error"].Inc()
	}
	s.debug(ctx, route, "bedrock join refused", err.Error())
	plain(w, http.StatusServiceUnavailable, err.Error())
}

// Recheck the route after dialing. Both endpoints must still belong to
// the same binding so signaling and media reach the same backend.
func (s *signaling) forward(req *http.Request, host string, b *routing.Binding, body []byte, waited bool) (*signalingResponse, *routing.Binding, bedrockPair, string) {
	ctx := req.Context()
	be := b.Bedrock
	switch {
	case b.Drain:
		return nil, b, bedrockPair{}, "drained"
	case be == nil || !be.Resolved:
		return nil, b, bedrockPair{}, "unresolved"
	case len(be.Endpoints) == 0 || len(be.Media) != len(be.Endpoints):
		return nil, b, bedrockPair{}, "no ready endpoint"
	}
	conn, idx, err := dialEndpoint(ctx, "bedrock", be.Endpoints, s.b.opts.DialTimeout, s.b.opts.Dial)
	cur, serving := s.b.router.Route(s.port, host)
	if !serving || ctx.Err() != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, nil, bedrockPair{}, "this replica stopped serving during the dial"
	}
	if err != nil {
		return nil, cmp.Or(cur, b), bedrockPair{}, "dial failed"
	}
	pair := bedrockPair{be.Endpoints[idx], be.Media[idx]}
	if cur == nil || cur.Route.UID != b.Route.UID || cur.Drain || !pair.ready(cur.Bedrock) || (waited && s.waitTimeout(cur) <= 0) {
		_ = conn.Close()
		return nil, cmp.Or(cur, b), bedrockPair{}, "the route changed during the dial"
	}
	res, err := s.exchange(conn, req, body)
	if err != nil {
		return nil, cur, bedrockPair{}, "signaling exchange failed"
	}
	return res, cur, pair, ""
}

type bedrockPair struct {
	signaling, media netip.AddrPort
}

func (p bedrockPair) ready(backend *routing.Backend) bool {
	if backend == nil || !backend.Resolved || len(backend.Endpoints) != len(backend.Media) {
		return false
	}
	i := slices.Index(backend.Endpoints, p.signaling)
	return i >= 0 && backend.Media[i] == p.media
}

// hopHeaders are not forwarded (RFC 9110 §7.6.1), and neither are the
// client's forwarding headers: the gateway sets X-Forwarded-For itself.
var hopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip",
}

// The backend connection and response body are closed before signaling
// continues. Only bounded response data leaves exchange.
type signalingResponse struct {
	code   int
	header http.Header
	body   []byte
}

func (s *signaling) exchange(conn net.Conn, req *http.Request, body []byte) (*signalingResponse, error) {
	// DialContext stops observing cancellation once connected. An abandoned
	// offer should release its backend socket before the request deadline.
	stop := context.AfterFunc(req.Context(), func() { _ = conn.Close() })
	defer func() {
		if stop() {
			_ = conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(s.b.opts.RequestTimeout))
	h := req.Header.Clone()
	// The client has already sent its offer. A second 100 Continue from
	// the backend would hide the final response from ReadResponse.
	h.Del("Expect")
	for _, k := range hopHeaders {
		h.Del(k)
	}
	for k := range strings.SplitSeq(req.Header.Get("Connection"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			h.Del(k)
		}
	}
	if ip := clientAddr(req); ip.IsValid() {
		h.Set("X-Forwarded-For", ip.String())
	}
	out := &http.Request{
		Method: req.Method, URL: &url.URL{Path: req.URL.Path, RawQuery: req.URL.RawQuery},
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: h, Host: req.Host, Close: true,
	}
	if body != nil {
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
	}
	if err := out.Write(conn); err != nil {
		return nil, err
	}
	// The limit covers the header and the body, so neither can grow
	// without bound.
	br := bufio.NewReader(io.LimitReader(conn, maxSignalingHeader+maxSignalingBody+1))
	res, err := http.ReadResponse(br, out)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxSignalingBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSignalingBody {
		return nil, errors.New("the backend's response is too large")
	}
	return &signalingResponse{res.StatusCode, res.Header, data}, nil
}

func (res *signalingResponse) writeTo(w http.ResponseWriter) {
	for k, v := range res.header {
		w.Header()[k] = slices.Clone(v)
	}
	for _, k := range hopHeaders {
		w.Header().Del(k)
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(res.code)
	_, _ = w.Write(res.body)
}

func plain(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, msg)
}

func clientAddr(req *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(req.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// remember keeps the protocol and version of a backend's status for the
// unavailable status.
func (b *Bedrock) remember(uid types.UID, body []byte) {
	var st nethernet.Status
	if json.Unmarshal(body, &st) != nil || st.Version == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.statuses[uid]; !ok && len(b.statuses) >= maxCachedStatuses {
		clear(b.statuses)
	}
	b.statuses[uid] = backendVersion{protocol: st.Protocol, version: st.Version}
}

func (b *Bedrock) version(uid types.UID) backendVersion {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.statuses[uid]
}
