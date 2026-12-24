package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/leaderelection"

	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/nethernet"
)

// Options describes one replica. Start with DefaultOptions and validate after applying overrides.
type Options struct {
	BedrockTLSDir string // optional mounted tls.crt and tls.key
	// Gateway restricts the process to one Gateway, as <namespace>/<name>;
	// empty serves every Gateway of a GatewayClass with this controller name.
	Gateway string
	// BindAddress is the IP listener sockets bind to; empty binds all.
	BindAddress    string
	MetricsAddress string
	ProbeAddress   string

	// LeaseNamespace holds the replica and election Leases.
	LeaseNamespace string
	// Identity names this replica (the Pod name).
	Identity string
	// PodUID makes the Pod own its replica Lease.
	PodUID types.UID

	ReplicaLeaseDuration time.Duration
	ReplicaRenewInterval time.Duration

	LeaderElection      bool
	LeaderLeaseDuration time.Duration
	LeaderRenewDeadline time.Duration
	LeaderRetryPeriod   time.Duration

	HandshakeTimeout   time.Duration
	TrustedJavaProxies []netip.Prefix
	DialTimeout        time.Duration
	ShutdownTimeout    time.Duration
	MaxPending         int
	MaxHeldPerIP       int
	MaxHeldPerRoute    int
	// MaxHeld bounds the joining players one replica holds at once.
	MaxHeld int
	// BedrockAdvertiseAddresses are the IPs Bedrock clients send their
	// media to, named in the SDP answers; without them Bedrock listeners
	// are not accepted. BedrockMaxSessions bounds the replica's Bedrock
	// relay sessions, and BedrockMaxSessionsPerIP those of one client IP.
	BedrockAdvertiseAddresses []netip.Addr
	BedrockAdvertisePort      int // Public UDP port in SDP. Zero follows each listener.
	BedrockMaxSessions        int
	BedrockMaxSessionsPerIP   int
	BedrockJoinWaitTimeout    time.Duration
	BedrockWakePolicy         string

	// ActivityIntervalOverride replaces every activityReportInterval,
	// CountDelay the minute before a login is counted, and Dial the backend
	// dialer (tests).
	ActivityIntervalOverride time.Duration
	CountDelay               time.Duration
	Dial                     func(ctx context.Context, address string) (net.Conn, error)
}

// DefaultOptions supplies the same timing and capacity defaults as the command line.
func DefaultOptions() Options {
	return Options{
		MetricsAddress:          ":8080",
		ProbeAddress:            ":8081",
		LeaseNamespace:          "qumine-system",
		ReplicaLeaseDuration:    20 * time.Second,
		ReplicaRenewInterval:    5 * time.Second,
		LeaderElection:          true,
		LeaderLeaseDuration:     15 * time.Second,
		LeaderRenewDeadline:     10 * time.Second,
		LeaderRetryPeriod:       2 * time.Second,
		HandshakeTimeout:        dataplane.DefaultHandshakeTimeout,
		DialTimeout:             dataplane.DefaultDialTimeout,
		ShutdownTimeout:         dataplane.DefaultShutdownTimeout,
		MaxPending:              dataplane.DefaultMaxPending,
		MaxHeld:                 dataplane.DefaultMaxHeld,
		BedrockMaxSessions:      dataplane.DefaultBedrockMaxSessions,
		BedrockMaxSessionsPerIP: dataplane.DefaultBedrockMaxSessionsPerIP,
		BedrockWakePolicy:       dataplane.OnJoin,
	}
}

// Validate checks every setting and returns the Gateway to serve, nil for
// all.
func (o *Options) Validate() (*types.NamespacedName, error) {
	var gateway *types.NamespacedName
	if o.Gateway != "" {
		ns, name, ok := strings.Cut(o.Gateway, "/")
		if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("the gateway must be <namespace>/<name>, got %q", o.Gateway)
		}
		gateway = &types.NamespacedName{Namespace: ns, Name: name}
	}
	if o.BindAddress != "" {
		if _, err := netip.ParseAddr(o.BindAddress); err != nil {
			return nil, fmt.Errorf("the bind address must be an IP address, got %q", o.BindAddress)
		}
	}
	if o.Identity == "" {
		return nil, errors.New("a replica identity is required")
	}
	if o.LeaseNamespace == "" {
		return nil, errors.New("a lease namespace is required")
	}
	if o.ReplicaRenewInterval <= 0 {
		return nil, fmt.Errorf("the replica lease renew interval (%s) must be positive", o.ReplicaRenewInterval)
	}
	if o.ReplicaLeaseDuration < 3*time.Second || o.ReplicaLeaseDuration < 3*o.ReplicaRenewInterval {
		return nil, fmt.Errorf("the replica lease duration (%s) must be at least 3s and three renew intervals (%s)",
			o.ReplicaLeaseDuration, o.ReplicaRenewInterval)
	}
	for _, d := range []struct {
		name  string
		value time.Duration
	}{
		{"handshake timeout", o.HandshakeTimeout},
		{"backend dial timeout", o.DialTimeout},
		{"shutdown timeout", o.ShutdownTimeout},
	} {
		if d.value <= 0 {
			return nil, fmt.Errorf("the %s (%s) must be positive", d.name, d.value)
		}
	}
	for _, prefix := range o.TrustedJavaProxies {
		if !prefix.IsValid() || prefix.Bits() == 0 || prefix.Addr().Is4In6() || prefix != prefix.Masked() {
			return nil, errors.New("trusted Java proxies require canonical IPv4 or IPv6 network prefixes narrower than /0")
		}
	}
	if o.MaxPending <= 0 || o.MaxHeldPerIP < 0 || o.MaxHeldPerRoute < 0 {
		return nil, errors.New("the pending connection limit must be positive and per-IP and per-route hold limits must be nonnegative")
	}
	if o.MaxHeld <= 0 {
		return nil, fmt.Errorf("the held connection limit (%d) must be positive", o.MaxHeld)
	}
	if err := validateAdvertiseAddresses(o.BedrockAdvertiseAddresses); err != nil {
		return nil, err
	}
	if o.BedrockJoinWaitTimeout < 0 || o.BedrockJoinWaitTimeout > 30*time.Second {
		return nil, errors.New("bedrock-join-wait-timeout must be between 0s and 30s")
	}
	switch o.BedrockWakePolicy {
	case "", dataplane.OnJoin, dataplane.OnDiscovery, dataplane.Disabled:
	default:
		return nil, errors.New("bedrock-wake-policy must be OnJoin, OnDiscovery or Disabled")
	}
	if o.BedrockAdvertisePort < 0 || o.BedrockAdvertisePort > 65535 {
		return nil, errors.New("bedrock-advertise-port must be 0 (listener port) or 1 through 65535")
	}
	if o.BedrockMaxSessions <= 0 {
		return nil, fmt.Errorf("the Bedrock session limit (%d) must be positive", o.BedrockMaxSessions)
	}
	if o.BedrockMaxSessionsPerIP <= 0 {
		return nil, fmt.Errorf("the Bedrock session limit per client IP (%d) must be positive", o.BedrockMaxSessionsPerIP)
	}
	if o.LeaderElection && (o.LeaderRetryPeriod <= 0 ||
		o.LeaderRenewDeadline <= time.Duration(leaderelection.JitterFactor*float64(o.LeaderRetryPeriod)) ||
		o.LeaderLeaseDuration <= o.LeaderRenewDeadline) {
		return nil, fmt.Errorf("the leader election timings must be lease duration (%s) > renew deadline (%s) > %v × retry period (%s) > 0",
			o.LeaderLeaseDuration, o.LeaderRenewDeadline, leaderelection.JitterFactor, o.LeaderRetryPeriod)
	}
	return gateway, nil
}

// validateAdvertiseAddresses checks the Bedrock advertise addresses: unicast
// IPs without zones, each once, at most nethernet.MaxAdvertiseAddresses.
func validateAdvertiseAddresses(addrs []netip.Addr) error {
	if len(addrs) > nethernet.MaxAdvertiseAddresses {
		return fmt.Errorf("at most %d Bedrock advertise addresses, got %d", nethernet.MaxAdvertiseAddresses, len(addrs))
	}
	seen := map[netip.Addr]bool{}
	for _, a := range addrs {
		switch {
		case !a.IsValid() || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast():
			return fmt.Errorf("the Bedrock advertise address %q must be a unicast IP address without a zone", a)
		case seen[a.Unmap()]:
			return fmt.Errorf("the Bedrock advertise address %s is listed twice", a)
		}
		seen[a.Unmap()] = true
	}
	return nil
}
