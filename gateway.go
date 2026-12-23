// Package gateway builds one gateway replica from the cluster configuration
// and its options, and runs it.
package gateway

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	coordinationv1 "k8s.io/api/coordination/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	coordinationclient "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/activity"
	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/nethernet"
	"github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
	"github.com/qumine/gateway/status"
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

// writeFailures counts the counter and status writes logged as failed, and
// the status writer's failed watches.
var writeFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "qumine_gateway_status_write_failures_total",
	Help: "Status writes that failed, by kind: counters (wake requests and activity), status (the elected replica's route, Gateway and GatewayClass status) or watch (the elected replica could not start watching for status).",
}, []string{"kind"})

func init() {
	for _, kind := range []string{"counters", "status", "watch"} {
		writeFailures.WithLabelValues(kind)
	}
	ctrlmetrics.Registry.MustRegister(writeFailures)
}

// NewScheme registers Kubernetes, Gateway API and MinecraftRoute types for clients and informers.
func NewScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(gwapiv1.Install(s))
	utilruntime.Must(gatewayv1alpha1.AddToScheme(s))
	return s
}

// Gateway is one replica: it serves the Gateways of its scope on its data
// plane, keeps its replica Lease, counts activity and, when elected,
// writes status.
type Gateway struct {
	log         *slog.Logger
	bedrockCert *certwatcher.CertWatcher
	opts        Options
	cache       cache.Cache
	dp          *dataplane.Dataplane
	counters    *activity.Counters
	watcher     *routing.Watcher
	lease       *replica.Replica
	writer      *status.Writer
	elector     *status.Elector
}

// New builds a replica on the cluster cfg points to. Nothing runs before
// Run.
func New(cfg *rest.Config, o Options, log *slog.Logger) (*Gateway, error) {
	gateway, err := o.Validate()
	if err != nil {
		return nil, err
	}
	scope := replica.ScopeFor(gateway)

	hasService, err := labels.NewRequirement(discoveryv1.LabelServiceName, selection.Exists, nil)
	if err != nil {
		return nil, fmt.Errorf("selecting EndpointSlices: %w", err)
	}
	byObject := map[client.Object]cache.ByObject{
		&discoveryv1.EndpointSlice{}: {Label: labels.NewSelector().Add(*hasService)},
		&coordinationv1.Lease{}: {
			Namespaces: map[string]cache.Config{o.LeaseNamespace: {}},
			Label:      labels.SelectorFromSet(labels.Set{replica.LabelReplicaScope: scope.Hash}),
		},
	}
	if gateway != nil {
		byObject[&gwapiv1.Gateway{}] = cache.ByObject{
			Namespaces: map[string]cache.Config{gateway.Namespace: {}},
			Field:      fields.OneTermEqualSelector("metadata.name", gateway.Name),
		}
	}
	httpClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the HTTP client: %w", err)
	}
	mapper, err := apiutil.NewDynamicRESTMapper(cfg, httpClient)
	if err != nil {
		return nil, fmt.Errorf("creating the REST mapper: %w", err)
	}
	scheme := NewScheme()
	c, err := cache.New(cfg, cache.Options{
		HTTPClient: httpClient, Scheme: scheme, Mapper: mapper, ByObject: byObject,
		// The gateway never uses server-side apply ownership metadata.
		DefaultTransform: cache.TransformStripManagedFields(),
	})
	if err != nil {
		return nil, fmt.Errorf("creating the cache: %w", err)
	}
	if err := routing.IndexRoutes(context.Background(), c); err != nil {
		return nil, fmt.Errorf("indexing MinecraftRoutes: %w", err)
	}
	cached, err := client.New(cfg, client.Options{HTTPClient: httpClient, Scheme: scheme, Mapper: mapper,
		Cache: &client.CacheOptions{Reader: c}})
	if err != nil {
		return nil, fmt.Errorf("creating the client: %w", err)
	}
	direct, err := client.New(cfg, client.Options{HTTPClient: httpClient, Scheme: scheme, Mapper: mapper})
	if err != nil {
		return nil, fmt.Errorf("creating the API reader: %w", err)
	}
	leases, err := coordinationclient.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the election Lease client: %w", err)
	}

	advertise := make([]netip.Addr, 0, len(o.BedrockAdvertiseAddresses))
	for _, a := range o.BedrockAdvertiseAddresses {
		advertise = append(advertise, a.Unmap())
	}
	g := &Gateway{opts: o, cache: c, log: log}
	var signaling *tls.Config
	if dir := o.BedrockTLSDir; dir != "" {
		g.bedrockCert, err = certwatcher.New(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
		if err != nil {
			return nil, fmt.Errorf("loading Bedrock signaling certificate: %w", err)
		}
		signaling = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: g.bedrockCert.GetCertificate}
	}
	g.counters = activity.New(activity.Options{
		Client: cached, Cache: c, APIReader: direct,
		LeaseName: replica.LeaseName(o.Identity), LeaseDuration: o.ReplicaLeaseDuration,
		IntervalOverride: o.ActivityIntervalOverride, WriteFailures: writeFailures.WithLabelValues("counters"),
		Log: log.With("logger", "counters"),
	})
	g.dp = dataplane.New(dataplane.Options{BindAddress: o.BindAddress, ShutdownTimeout: o.ShutdownTimeout,
		Java: dataplane.JavaOptions{
			TrustedJavaProxies: o.TrustedJavaProxies,
			HandshakeTimeout:   o.HandshakeTimeout, DialTimeout: o.DialTimeout,
			MaxPending: o.MaxPending, MaxHeldPerIP: o.MaxHeldPerIP, MaxHeldPerRoute: o.MaxHeldPerRoute,
			MaxHeld: o.MaxHeld, CountDelay: o.CountDelay, Dial: o.Dial, Hooks: g.counters, Log: log.With("logger", "java"),
		},
		Bedrock: dataplane.BedrockOptions{
			TLSConfig:       signaling,
			JoinWaitTimeout: o.BedrockJoinWaitTimeout,
			WakePolicy:      o.BedrockWakePolicy, AdvertiseAddresses: advertise, AdvertisePort: uint16(o.BedrockAdvertisePort),
			RequestTimeout: o.HandshakeTimeout, DialTimeout: o.DialTimeout,
			MaxSessions: o.BedrockMaxSessions, MaxSessionsPerIP: o.BedrockMaxSessionsPerIP, CountDelay: o.CountDelay, Dial: o.Dial, Hooks: g.counters,
			Log: log.With("logger", "bedrock"),
		},
		Log: log.With("logger", "dataplane")})
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Gateway: gateway, Bedrock: len(advertise) > 0}
	g.writer = &status.Writer{
		Client: cached, Cache: c, APIReader: direct, Options: opts,
		LeaseName: replica.LeaseName(o.Identity),
		Dataplane: g.dp, LeaseNamespace: o.LeaseNamespace, Scope: scope, ReplicaLeaseDuration: o.ReplicaLeaseDuration,
		WriteFailures: writeFailures.WithLabelValues("status"), WatchFailures: writeFailures.WithLabelValues("watch"),
		Log: log.With("logger", "status"),
	}
	g.watcher = routing.NewWatcher(c, opts, g.apply, log.With("logger", "watcher"))
	g.lease = replica.New(replica.Options{
		Client: cached, APIReader: direct, Cache: c,
		Namespace: o.LeaseNamespace, Identity: o.Identity, PodUID: o.PodUID, Scope: scope,
		LeaseDuration: o.ReplicaLeaseDuration, RenewInterval: o.ReplicaRenewInterval,
		Binds:              g.dp.Binds,
		UnreportedActivity: g.counters.UnreportedActivity,
		Dataplane:          g.dp, Builds: g.watcher, Log: log.With("logger", "replica"),
	})
	g.elector = &status.Elector{
		Leases: leases, Namespace: o.LeaseNamespace, Name: scope.ElectionLeaseName(), Identity: o.Identity,
		LeaseDuration: o.LeaderLeaseDuration, RenewDeadline: o.LeaderRenewDeadline, RetryPeriod: o.LeaderRetryPeriod,
		Disabled: !o.LeaderElection, Lead: g.writer.Run, Log: log.With("logger", "election"),
	}
	return g, nil
}

func (g *Gateway) apply(next *routing.Snapshot) {
	prev := g.dp.Apply(next)
	g.counters.Sync(next)
	g.lease.SnapshotApplied(next)
	g.writer.SnapshotApplied(prev, next)
}

// Run drains the data plane before stopping counters so the last sessions
// are reported, even when a component fails.
func (g *Gateway) Run(ctx context.Context) error {
	// A port that is taken fails Run before anything starts.
	listeners, err := g.listen()
	if err != nil {
		return err
	}
	failed := make(chan error, 1)
	// Each part stops when Run stops it, in the order below.
	base := context.WithoutCancel(ctx)

	// Keep scrape and probe endpoints reachable while informers synchronize.
	// Readiness still requires a serving lease.
	var serve []func(context.Context) error
	if g.bedrockCert != nil {
		serve = append(serve, g.bedrockCert.Start)
	}
	for _, l := range listeners {
		serve = append(serve, l.serve)
	}
	servers := start(base, failed, serve...)

	defer servers.stop()
	caches := start(base, failed, g.cache.Start)
	defer caches.stop()
	if err := g.waitForCache(ctx, failed); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	control := start(base, failed, g.watcher.Start)
	election := start(base, failed, g.elector.Start)
	lease := start(base, failed, g.lease.Run)
	counters := start(base, failed, g.counters.Start)
	data := start(base, failed, g.dp.Run)

	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	// Serving ends and the Lease is deleted before the drain; the drain
	// counts open connections as a replica that no longer serves their
	// routes, and the counters write what it counted. The election Lease is
	// released meanwhile.
	control.cancel()
	election.cancel()
	lease.stop()
	control.wait()
	g.counters.Sync(nil)
	data.stop()
	counters.stop()
	election.wait()
	return err
}

// A failed cache or HTTP server must interrupt the initial sync wait.
func (g *Gateway) waitForCache(ctx context.Context, failed <-chan error) error {
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	synced := make(chan bool, 1)
	go func() { synced <- g.cache.WaitForCacheSync(wait) }()
	select {
	case err := <-failed:
		cancel()
		<-synced
		return err
	case ok := <-synced:
		if !ok {
			return errors.New("gateway cache did not sync")
		}
		return ctx.Err()
	}
}

// part is a group of functions Run starts and stops together.
type part struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// start runs each function until the part is stopped, and sends the first
// error any of them returns to failed.
func start(ctx context.Context, failed chan<- error, run ...func(context.Context) error) *part {
	ctx, cancel := context.WithCancel(ctx)
	p := &part{cancel: cancel}
	for _, f := range run {
		p.wg.Go(func() {
			if err := f(ctx); err != nil {
				select {
				case failed <- err:
				default:
				}
			}
		})
	}
	return p
}

func (p *part) wait() { p.wg.Wait() }

func (p *part) stop() {
	p.cancel()
	p.wg.Wait()
}

type httpServer struct {
	ln  net.Listener
	srv *http.Server
}

func (l httpServer) serve(ctx context.Context) error {
	var err error
	done := make(chan struct{})
	go func() {
		err = l.srv.Serve(l.ln)
		close(done)
	}()
	select {
	case <-done:
		return err
	case <-ctx.Done():
		_ = l.srv.Close()
		<-done
		return nil
	}
}

func (g *Gateway) listen() ([]httpServer, error) {
	healthzChecks := &healthz.Handler{Checks: map[string]healthz.Checker{"ping": healthz.Ping}}
	readyzChecks := &healthz.Handler{Checks: map[string]healthz.Checker{"serving": ready(g.dp)}}
	probes := http.NewServeMux()
	for path, h := range map[string]http.Handler{"/healthz": healthzChecks, "/readyz": readyzChecks} {
		probes.Handle(path, http.StripPrefix(path, h))
		probes.Handle(path+"/", http.StripPrefix(path, h))
	}
	metrics := http.NewServeMux()
	if g.opts.MetricsAddress != "0" {
		metrics.Handle("/metrics", g.metricsHandler())
	}

	var out []httpServer
	for _, s := range []struct {
		name, addr string
		handler    http.Handler
	}{
		{"health probes", g.opts.ProbeAddress, probes},
		{"metrics", cmp.Or(g.opts.MetricsAddress, ":8080"), metrics},
	} {
		if s.addr == "" || s.addr == "0" {
			continue
		}
		ln, err := net.Listen("tcp", s.addr)
		if err != nil {
			for _, l := range out {
				_ = l.ln.Close()
			}
			return nil, fmt.Errorf("listening for %s: %w", s.name, err)
		}
		out = append(out, httpServer{ln: ln, srv: &http.Server{Handler: s.handler, MaxHeaderBytes: 1 << 20,
			ErrorLog:    slog.NewLogLogger(g.log.With("logger", s.name).Handler(), slog.LevelWarn),
			IdleTimeout: 90 * time.Second, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second}})
	}
	return out, nil
}

// Keep replica state local to this HTTP endpoint. The process-wide
// registry also backs embedders that run multiple Gateway instances.
func (g *Gateway) metricsHandler() http.Handler {
	state := prometheus.NewRegistry()
	state.MustRegister(
		g.writer,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "qumine_gateway_serving",
			Help: "Whether this replica has a live serving lease (1 or 0).",
		}, func() float64 {
			if g.dp.Serving() {
				return 1
			}
			return 0
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "qumine_gateway_listener_bind_failures",
			Help: "Listener ports with a failed last bind on this replica.",
		}, func() float64 {
			var failed float64
			for _, err := range g.dp.Binds() {
				if err != nil {
					failed++
				}
			}
			return failed
		}),
	)
	return promhttp.HandlerFor(prometheus.Gatherers{ctrlmetrics.Registry, state}, promhttp.HandlerOpts{
		ErrorHandling:       promhttp.HTTPErrorOnError,
		ErrorLog:            slog.NewLogLogger(g.log.With("logger", "metrics").Handler(), slog.LevelError),
		MaxRequestsInFlight: 8,
		Timeout:             10 * time.Second,
	})
}

// ready fails while lookups do not route, from the replica's Lease deadline
// on. Failing counter writes are logged and retried, and leave it ready.
func ready(dp *dataplane.Dataplane) healthz.Checker {
	return func(*http.Request) error {
		if !dp.Serving() {
			return errors.New("not serving: the replica lease is not live")
		}
		return nil
	}
}
