package dataplane

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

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

// Defaults of the Bedrock options.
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
