// Package gateway builds one gateway replica from the cluster configuration
// and its options, and runs it.
package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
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
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/activity"
	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
	"github.com/qumine/gateway/status"
)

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

	// mu keeps a snapshot from binding routes again once draining is set.
	mu       sync.Mutex
	draining bool
}

// New builds a replica on the cluster cfg points to. Nothing runs before
// Run.
func New(cfg *rest.Config, o Options, log *slog.Logger) (*Gateway, error) {
	gateway, err := o.Validate()
	if err != nil {
		return nil, err
	}
	scope := replica.ScopeFor(gateway)

	api, err := connect(cfg, o.LeaseNamespace, scope, gateway)
	if err != nil {
		return nil, err
	}

	g := &Gateway{opts: o, cache: api.cache, log: log}
	var signaling *tls.Config
	if dir := o.BedrockTLSDir; dir != "" {
		g.bedrockCert, err = certwatcher.New(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
		if err != nil {
			return nil, fmt.Errorf("loading Bedrock signaling certificate: %w", err)
		}
		signaling = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: g.bedrockCert.GetCertificate}
	}
	g.counters = activity.New(activity.Options{
		Client: api.cached, Cache: api.cache, APIReader: api.direct,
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
			WakePolicy:      o.BedrockWakePolicy, AdvertiseAddresses: o.BedrockAdvertiseAddresses, AdvertisePort: uint16(o.BedrockAdvertisePort),
			RequestTimeout: o.HandshakeTimeout, DialTimeout: o.DialTimeout,
			MaxSessions: o.BedrockMaxSessions, MaxSessionsPerIP: o.BedrockMaxSessionsPerIP, CountDelay: o.CountDelay, Dial: o.Dial, Hooks: g.counters,
			Log: log.With("logger", "bedrock"),
		},
		Log: log.With("logger", "dataplane")})
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Gateway: gateway, Bedrock: len(o.BedrockAdvertiseAddresses) > 0}
	g.writer = &status.Writer{
		Client: api.cached, Cache: api.cache, APIReader: api.direct, Options: opts,
		LeaseName: replica.LeaseName(o.Identity),
		Dataplane: g.dp, LeaseNamespace: o.LeaseNamespace, Scope: scope, ReplicaLeaseDuration: o.ReplicaLeaseDuration,
		WriteFailures: writeFailures.WithLabelValues("status"), WatchFailures: writeFailures.WithLabelValues("watch"),
		Log: log.With("logger", "status"),
	}
	g.watcher = routing.NewWatcher(api.cache, opts, g.apply, log.With("logger", "watcher"))
	g.lease = replica.New(replica.Options{
		Client: api.cached, Cache: api.cache, APIReader: api.direct,
		Namespace: o.LeaseNamespace, Identity: o.Identity, PodUID: o.PodUID, Scope: scope,
		LeaseDuration: o.ReplicaLeaseDuration, RenewInterval: o.ReplicaRenewInterval,
		UnreportedActivity: g.counters.UnreportedActivity,
		Dataplane:          g.dp, Builds: g.watcher, Log: log.With("logger", "replica"),
	})
	g.elector = &status.Elector{
		Leases: api.leases, Namespace: o.LeaseNamespace, Name: scope.ElectionLeaseName(), Identity: o.Identity,
		LeaseDuration: o.LeaderLeaseDuration, RenewDeadline: o.LeaderRenewDeadline, RetryPeriod: o.LeaderRetryPeriod,
		Disabled: !o.LeaderElection, Lead: g.writer.Run, Log: log.With("logger", "election"),
	}
	return g, nil
}

// clients are the ways a replica reads and writes the cluster.
type clients struct {
	cache  cache.Cache
	cached client.Client // reads from cache
	direct client.Client // reads from the API server
	leases coordinationclient.CoordinationV1Interface
}

// connect builds the clients. The cache holds only what the replica needs:
// EndpointSlices of Services, the Leases of its scope and, with gateway, that
// one Gateway.
func connect(cfg *rest.Config, leaseNamespace string, scope replica.Scope, gateway *types.NamespacedName) (*clients, error) {
	hasService, err := labels.NewRequirement(discoveryv1.LabelServiceName, selection.Exists, nil)
	if err != nil {
		return nil, fmt.Errorf("selecting EndpointSlices: %w", err)
	}
	byObject := map[client.Object]cache.ByObject{
		&discoveryv1.EndpointSlice{}: {Label: labels.NewSelector().Add(*hasService)},
		&coordinationv1.Lease{}: {
			Namespaces: map[string]cache.Config{leaseNamespace: {}},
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
	var c clients
	c.cache, err = cache.New(cfg, cache.Options{
		HTTPClient: httpClient, Scheme: scheme, Mapper: mapper, ByObject: byObject,
		// The gateway never uses server-side apply ownership metadata.
		DefaultTransform: cache.TransformStripManagedFields(),
	})
	if err != nil {
		return nil, fmt.Errorf("creating the cache: %w", err)
	}
	if err := routing.IndexRoutes(context.Background(), c.cache); err != nil {
		return nil, fmt.Errorf("indexing MinecraftRoutes: %w", err)
	}
	c.cached, err = client.New(cfg, client.Options{HTTPClient: httpClient, Scheme: scheme, Mapper: mapper,
		Cache: &client.CacheOptions{Reader: c.cache}})
	if err != nil {
		return nil, fmt.Errorf("creating the client: %w", err)
	}
	c.direct, err = client.New(cfg, client.Options{HTTPClient: httpClient, Scheme: scheme, Mapper: mapper})
	if err != nil {
		return nil, fmt.Errorf("creating the API reader: %w", err)
	}
	c.leases, err = coordinationclient.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the election Lease client: %w", err)
	}
	return &c, nil
}

func (g *Gateway) apply(next *routing.Snapshot) {
	g.mu.Lock()
	defer g.mu.Unlock()
	prev := g.dp.Apply(next)
	if g.draining {
		return // only voice still follows the routes
	}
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
	// The data plane starts to drain, and serving ends and the Lease is
	// deleted at once. It must learn of the shutdown before serving ends, or
	// it closes voice as for a lapsed Lease. The drain counts open
	// connections as a replica that no longer serves their routes, and the
	// counters write what it counted. The watcher outlives the drain so that
	// voice follows route changes. The election Lease is released meanwhile.
	election.cancel()
	data.cancel()
	lease.stop()
	g.drain()
	data.wait()
	control.stop()
	counters.stop()
	election.wait()
	return err
}

// drain releases the routes from the counters. Later snapshots reach only
// the data plane.
func (g *Gateway) drain() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.draining = true
	g.counters.Sync(nil)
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
