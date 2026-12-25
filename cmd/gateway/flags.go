package main

import (
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/qumine/gateway"
)

// parseFlags reads the command line and the Downward API variables, and
// checks the result unless -version asks only for the version, which the
// bool reports. Like a parse error, an argument after the flags or an
// invalid setting is reported on the flag set's output.
func parseFlags(args []string, getenv func(string) string) (gateway.Options, logFlags, bool, error) {
	o := gateway.DefaultOptions()
	if ns := getenv("POD_NAMESPACE"); ns != "" {
		o.LeaseNamespace = ns
	}
	identity := getenv("POD_NAME")
	if identity == "" {
		identity, _ = os.Hostname()
	}
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: gateway [flags] or gateway explain HOST [flags]")
		fs.PrintDefaults()
	}
	fs.StringVar(&o.Gateway, "gateway", "", "Serve only this Gateway, as <namespace>/<name>. Empty serves every Gateway whose GatewayClass names this controller.")
	fs.StringVar(&o.BindAddress, "bind-address", "", "IP address listener sockets bind to. Empty binds all addresses.")
	fs.StringVar(&o.MetricsAddress, "metrics-bind-address", o.MetricsAddress, "Address of the metrics endpoint. 0 disables it.")
	fs.StringVar(&o.ProbeAddress, "health-probe-bind-address", o.ProbeAddress, "Address of the health probe endpoint.")
	fs.StringVar(&o.LeaseNamespace, "lease-namespace", o.LeaseNamespace, "Namespace of the replica and election Leases. Defaults to $POD_NAMESPACE.")
	fs.StringVar(&o.Identity, "replica-name", identity, "Name of this replica. Defaults to $POD_NAME, else the hostname.")
	fs.DurationVar(&o.ReplicaLeaseDuration, "replica-lease-duration", o.ReplicaLeaseDuration, "How long a replica Lease stays live without renewal. A replica stops accepting connections a second before.")
	fs.DurationVar(&o.ReplicaRenewInterval, "replica-lease-renew-interval", o.ReplicaRenewInterval, "How often a replica renews its Lease.")
	fs.BoolVar(&o.LeaderElection, "leader-elect", o.LeaderElection, "Elect one replica to write status. Disable only with a single replica.")
	fs.DurationVar(&o.LeaderLeaseDuration, "leader-elect-lease-duration", o.LeaderLeaseDuration, "Leader election lease duration.")
	fs.DurationVar(&o.LeaderRenewDeadline, "leader-elect-renew-deadline", o.LeaderRenewDeadline, "Leader election renew deadline.")
	fs.DurationVar(&o.LeaderRetryPeriod, "leader-elect-retry-period", o.LeaderRetryPeriod, "Leader election retry period.")
	fs.Func("java-proxy-v2-trusted-cidrs", "Require PROXY v2 on every Java connection from these comma-separated proxy CIDRs. Reject other peers. A later occurrence replaces the whole list.", func(value string) error {
		var prefixes []netip.Prefix
		for part := range strings.SplitSeq(value, ",") {
			prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
			if err != nil {
				return err
			}
			prefixes = append(prefixes, prefix)
		}
		o.TrustedJavaProxies = prefixes
		return nil
	})
	fs.DurationVar(&o.HandshakeTimeout, "handshake-timeout", o.HandshakeTimeout, "Time a client has to send its handshake (and, for unavailable routes, to finish the status exchange).")
	fs.DurationVar(&o.DialTimeout, "backend-dial-timeout", o.DialTimeout, "Time to connect to a backend endpoint before answering as unavailable.")
	fs.DurationVar(&o.ShutdownTimeout, "shutdown-timeout", o.ShutdownTimeout, "Time open connections may continue after the listeners close on shutdown.")
	fs.IntVar(&o.MaxPending, "max-pending-connections", o.MaxPending, "Concurrent Java handshakes and backend dials per replica.")
	fs.IntVar(&o.MaxHeldPerIP, "max-held-connections-per-ip", o.MaxHeldPerIP, "Concurrent Java holds per client IP per replica (0 disables this limit).")
	fs.IntVar(&o.MaxHeldPerRoute, "max-held-connections-per-route", o.MaxHeldPerRoute, "Concurrent Java holds per MinecraftRoute per replica (0 disables this limit).")
	fs.IntVar(&o.MaxHeld, "max-held-connections", o.MaxHeld, "Joining players this replica holds at once while their servers start (routes with unavailable.holdTimeout). Further joins get the disconnect message.")
	fs.Func("bedrock-advertise-addresses", "Comma-separated IP addresses Bedrock clients reach this gateway's Bedrock listeners at (the LoadBalancer IPs), named in the answers of Bedrock joins. Empty, Bedrock listeners are not accepted. A later occurrence replaces an earlier one.", func(value string) error {
		var addrs []netip.Addr
		for part := range strings.SplitSeq(value, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			addr, err := netip.ParseAddr(part)
			if err != nil {
				return fmt.Errorf("%q is not an IP address", part)
			}
			addrs = append(addrs, addr)
		}
		o.BedrockAdvertiseAddresses = addrs
		return nil
	})
	fs.IntVar(&o.BedrockAdvertisePort, "bedrock-advertise-port", o.BedrockAdvertisePort, "Public UDP port advertised in Bedrock SDP answers (1-65535). Zero uses each listener's port.")
	fs.StringVar(&o.BedrockTLSDir, "bedrock-tls-dir", "", "Mount directory for tls.crt and tls.key. Enables HTTPS-only Bedrock signaling.")
	fs.DurationVar(&o.BedrockJoinWaitTimeout, "bedrock-join-wait-timeout", o.BedrockJoinWaitTimeout, "Maximum Bedrock join wait after wake (0 disables, at most 30s).")
	fs.StringVar(&o.BedrockWakePolicy, "bedrock-wake-policy", o.BedrockWakePolicy, "When Bedrock requests may wake an opted-in backend: OnJoin, OnDiscovery, Disabled.")
	fs.IntVar(&o.BedrockMaxSessions, "bedrock-max-sessions", o.BedrockMaxSessions, "Bedrock media sessions this replica relays at once, joins waiting for their first packet included. Further joins get 503.")
	fs.IntVar(&o.BedrockMaxSessionsPerIP, "bedrock-max-sessions-per-ip", o.BedrockMaxSessionsPerIP, "Bedrock media sessions of one client IP this replica relays at once. Raise it when a proxy in front hides the players' addresses.")
	var printVersion bool
	fs.BoolVar(&printVersion, "version", false, "Print the version and exit.")
	config.RegisterFlags(fs)
	var logs logFlags
	logs.bind(fs)
	if err := fs.Parse(args); err != nil {
		return o, logs, false, err
	}
	// flag stops at the first non-flag, leaving the flags after it unparsed.
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "unexpected arguments %q\n", fs.Args())
		fs.Usage()
		return o, logs, false, errors.New("unexpected arguments")
	}
	if printVersion {
		return o, logs, true, nil
	}
	// The garbage collector looks an owner up by name in the Lease's namespace.
	// It deletes the Lease of a Pod it cannot find there.
	if o.Identity == getenv("POD_NAME") && o.LeaseNamespace == getenv("POD_NAMESPACE") {
		o.PodUID = types.UID(getenv("POD_UID"))
	}
	if _, err := o.Validate(); err != nil {
		fmt.Fprintln(fs.Output(), err)
		return o, logs, false, err
	}
	return o, logs, false, nil
}
