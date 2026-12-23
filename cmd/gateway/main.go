// Command gateway routes Minecraft: Java Edition connections to backend
// Services by the hostname in the client's handshake, and Bedrock Edition
// joins by the hostname of their signaling request, based on
// gateway.qumine.io MinecraftRoutes attached to Gateway API Gateways.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	_ "sigs.k8s.io/controller-runtime/pkg/controller/priorityqueue" // Install the workqueue metrics provider for the status queue.
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway"
	"github.com/qumine/gateway/internal/explain"
)

// version is the release, set at build time with -ldflags "-X main.version=...".
var version string

func main() { os.Exit(run()) }

// buildVersion is version, or else the main module's version and the VCS
// revision from the build information.
func buildVersion() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return info.Main.Version + " (" + s.Value + ")"
		}
	}
	return info.Main.Version
}

func run() int {
	if len(os.Args) > 1 && os.Args[1] == "explain" {
		return explain.Run("gateway explain", os.Args[2:])
	}
	o, logs, printVersion, err := parseFlags(os.Args[1:], os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if printVersion {
		fmt.Println(buildVersion())
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second signal ends the process at once.
	context.AfterFunc(ctx, stop)

	log := slog.New(logs.handler(os.Stderr)).With("gateway", o.Gateway, "replica", o.Identity)
	slog.SetDefault(log)
	kube := slog.New(logs.kubernetesHandler(os.Stderr)).With("gateway", o.Gateway, "replica", o.Identity)
	kubeLog := logr.FromSlogHandler(kube.Handler())
	ctrllog.SetLogger(kubeLog)
	klog.SetLoggerWithOptions(kubeLog.WithName("klog"), klog.ContextualLogger(true))
	// The manager's all-runtime collector includes hundreds of series
	// unrelated to the gateway. Keep the standard Go and process sets.
	ctrlmetrics.Registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	setup := log.With("logger", "setup")
	cfg, err := config.GetConfig()
	if err != nil {
		setup.Error("unable to get kubeconfig", "err", err)
		return 1
	}
	g, err := gateway.New(cfg, o, log)
	if err != nil {
		setup.Error("setting up the gateway", "err", err)
		return 1
	}
	setup.Info("starting gateway", "version", buildVersion(), "controllerName", gatewayv1alpha1.ControllerName)
	if err := g.Run(ctx); err != nil {
		setup.Error("running the gateway", "err", err)
		return 1
	}
	return 0
}

// addrList is a comma-separated list of IP addresses. Each Set replaces the
// list, so flags patched in after the shipped ones win; an empty value
// clears it.
type addrList []netip.Addr

func (l addrList) String() string {
	parts := make([]string, 0, len(l))
	for _, a := range l {
		parts = append(parts, a.String())
	}
	return strings.Join(parts, ",")
}

func (l *addrList) Set(v string) error {
	var addrs []netip.Addr
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, err := netip.ParseAddr(part)
		if err != nil {
			return fmt.Errorf("%q is not an IP address", part)
		}
		addrs = append(addrs, a)
	}
	*l = addrs
	return nil
}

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
	fs.Var((*addrList)(&o.BedrockAdvertiseAddresses), "bedrock-advertise-addresses", "Comma-separated IP addresses Bedrock clients reach this gateway's Bedrock listeners at (the LoadBalancer IPs), named in the answers of Bedrock joins. Empty, Bedrock listeners are not accepted. A later occurrence replaces an earlier one.")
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
	o.PodUID = types.UID(getenv("POD_UID"))
	if _, err := o.Validate(); err != nil {
		fmt.Fprintln(fs.Output(), err)
		return o, logs, false, err
	}
	return o, logs, false, nil
}
