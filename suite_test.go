package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/mctest"
)

const (
	systemNS  = "qumine-system"
	gamesNS   = "games"
	className = "minecraft"
	gwName    = "minecraft"
	listener  = "java"
)

var (
	ctx      context.Context
	k8s      client.Client
	cfg      *rest.Config
	gwPort   int32
	gwAddr   string
	probe    string
	testLog  = slog.New(slog.DiscardHandler)
	gatewayK = types.NamespacedName{Namespace: systemNS, Name: gwName}
)

func TestMain(m *testing.M) { os.Exit(run(m)) }

// needEnvtest skips a test that needs the API server, so `go test` runs the
// others without envtest assets.
func needEnvtest(t *testing.T) {
	t.Helper()
	if k8s == nil {
		t.Skip("KUBEBUILDER_ASSETS is not set; skipping envtest (make test sets it)")
	}
}

func run(m *testing.M) int {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		return m.Run()
	}
	if os.Getenv("TEST_LOG") != "" {
		testLog = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	ctrllog.SetLogger(logr.FromSlogHandler(testLog.Handler()))
	klog.SetSlogLogger(testLog)
	gatewayAPI, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "sigs.k8s.io/gateway-api").Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "locating the Gateway API module: %v\n", err)
		return 1
	}
	std := filepath.Join(strings.TrimSpace(string(gatewayAPI)), "config", "crd", "standard")
	// Install only the two upstream CRDs required by a standalone gateway.
	env := &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("charts", "gateway", "crds"),
			filepath.Join(std, "gateway.networking.k8s.io_gatewayclasses.yaml"),
			filepath.Join(std, "gateway.networking.k8s.io_gateways.yaml"),
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err = env.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "starting envtest: %v\n", err)
		return 1
	}
	defer func() { _ = env.Stop() }()
	k8s, err = client.New(cfg, client.Options{Scheme: NewScheme()})
	if err != nil {
		panic(err)
	}
	var cancel context.CancelFunc
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()

	for name, labels := range map[string]map[string]string{
		systemNS: nil, gamesNS: {"qumine.io/minecraft": "true"},
	} {
		if err := k8s.Create(ctx, &corev1.Namespace{Name: name, Labels: labels}); err != nil {
			panic(err)
		}
	}
	if err := k8s.Create(ctx, &gwapiv1.GatewayClass{
		Name: className,
		Spec: gwapiv1.GatewayClassSpec{ControllerName: gatewayv1alpha1.ControllerName},
	}); err != nil {
		panic(err)
	}
	gwPort = freePort()
	gwAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(gwPort)))
	if err := k8s.Create(ctx, gatewayObject(gwName, javaListener(listener, gwPort))); err != nil {
		panic(err)
	}

	probePort := freePort()
	probe = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(probePort)))
	stop := startGateway(gatewayK, "replica-a", probe)
	defer stop()
	return m.Run()
}

// testOptions are short timings for tests; activity intervals are scaled
// down to 2s.
func testOptions(gw types.NamespacedName, identity, probeAddr string) Options {
	o := DefaultOptions()
	o.Gateway = gw.String()
	o.BindAddress = "127.0.0.1"
	o.MetricsAddress = "0"
	o.ProbeAddress = probeAddr
	o.LeaseNamespace = systemNS
	o.Identity = identity
	// A new writer waits one replica lease plus its margin before
	// acknowledging routes. Use the shortest supported test lease.
	o.ReplicaLeaseDuration = 3 * time.Second
	o.ReplicaRenewInterval = 500 * time.Millisecond
	o.LeaderLeaseDuration = 4 * time.Second
	o.LeaderRenewDeadline = 3 * time.Second
	o.LeaderRetryPeriod = 500 * time.Millisecond
	o.HandshakeTimeout = 3 * time.Second
	o.DialTimeout = time.Second
	o.ShutdownTimeout = 2 * time.Second
	o.ActivityIntervalOverride = 2 * time.Second
	o.Dial = loopbackDial
	return o
}

// startGateway runs a gateway process in the test and returns a function
// that stops it and waits for it to exit. Each of opts changes testOptions.
func startGateway(gw types.NamespacedName, identity, probeAddr string, opts ...func(*Options)) func() {
	o := testOptions(gw, identity, probeAddr)
	for _, f := range opts {
		f(&o)
	}
	g, err := New(cfg, o, testLog.With("replica", identity))
	if err != nil {
		panic(err)
	}
	gctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := g.Run(gctx); err != nil {
			fmt.Fprintf(os.Stderr, "gateway %s: %v\n", identity, err)
		}
	}()
	return func() { cancel(); <-done }
}

// fakeEndpointIP is the endpoint address of fake backends: EndpointSlices
// reject loopback addresses, so the gateway's dialer maps it to loopback.
const fakeEndpointIP = "10.250.0.1"

func loopbackDial(ctx context.Context, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if host == fakeEndpointIP {
		host = "127.0.0.1"
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
}

func freePort() int32 {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer ln.Close()
	return int32(ln.Addr().(*net.TCPAddr).Port)
}

var runID atomic.Int64

// unique returns name with a suffix, so `go test -count=N` can reuse names.
func unique(name string) string { return fmt.Sprintf("%s-%d", name, runID.Add(1)) }

// eventually polls check for up to 20 seconds: the API server and the
// gateway's informers converge without a notification the test could wait on.
func eventually(t *testing.T, what string, check func() error) {
	t.Helper()
	var err error
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err = check(); err == nil {
			return
		}
	}
	t.Fatalf("%s: %v", what, err)
}

func javaListener(name string, port int32) gwapiv1.Listener {
	sel := gwapiv1.NamespacesFromSelector
	group := gwapiv1.Group(gatewayv1alpha1.GroupName)
	return gwapiv1.Listener{
		Name: gwapiv1.SectionName(name), Port: port, Protocol: gatewayv1alpha1.ListenerProtocol,
		AllowedRoutes: &gwapiv1.AllowedRoutes{
			Namespaces: &gwapiv1.RouteNamespaces{From: &sel,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"qumine.io/minecraft": "true"}}},
			Kinds: []gwapiv1.RouteGroupKind{{Group: &group, Kind: "MinecraftRoute"}},
		},
	}
}

func gatewayObject(name string, listeners ...gwapiv1.Listener) *gwapiv1.Gateway {
	return &gwapiv1.Gateway{
		Namespace: systemNS, Name: name,
		Spec: gwapiv1.GatewaySpec{GatewayClassName: className, Listeners: listeners},
	}
}

func parentRef(gateway, section string) gwapiv1.ParentReference {
	ns := gwapiv1.Namespace(systemNS)
	ref := gwapiv1.ParentReference{Namespace: &ns, Name: gwapiv1.ObjectName(gateway)}
	if section != "" {
		s := gwapiv1.SectionName(section)
		ref.SectionName = &s
	}
	return ref
}

type routeOpt func(*gatewayv1alpha1.MinecraftRoute)

func withUnavailable(motd, msg string, wake bool) routeOpt {
	return func(r *gatewayv1alpha1.MinecraftRoute) {
		r.Spec.Unavailable = &gatewayv1alpha1.UnavailableResponse{
			MOTD: gatewayv1alpha1.MOTD(motd), DisconnectMessage: gatewayv1alpha1.Message(msg), WakeOnJoin: wake,
		}
	}
}

func withParents(refs ...gwapiv1.ParentReference) routeOpt {
	return func(r *gatewayv1alpha1.MinecraftRoute) { r.Spec.ParentRefs = refs }
}

// createRoute creates a route to the Service of the same name.
func createRoute(t *testing.T, name string, hostnames []string, opts ...routeOpt) *gatewayv1alpha1.MinecraftRoute {
	t.Helper()
	hs := make([]gwapiv1.Hostname, 0, len(hostnames))
	for _, h := range hostnames {
		hs = append(hs, gwapiv1.Hostname(h))
	}
	r := &gatewayv1alpha1.MinecraftRoute{
		Namespace: gamesNS, Name: name,
		Spec: gatewayv1alpha1.MinecraftRouteSpec{
			ParentRefs: []gwapiv1.ParentReference{parentRef(gwName, listener)},
			Hostnames:  hs,
			BackendRef: gatewayv1alpha1.BackendRef{Name: name, Port: 25565},
		},
	}
	for _, o := range opts {
		o(r)
	}
	if err := k8s.Create(ctx, r); err != nil {
		t.Fatalf("creating route %s: %v", name, err)
	}
	t.Cleanup(func() { _ = k8s.Delete(context.Background(), r) })
	return r
}

func createBackend(t *testing.T, name string, backend *mctest.Backend) *discoveryv1.EndpointSlice {
	t.Helper()
	svc := &corev1.Service{
		Namespace: gamesNS, Name: name,
		Spec: corev1.ServiceSpec{
			ClusterIP: corev1.ClusterIPNone,
			Ports: []corev1.ServicePort{{Name: "minecraft", Port: 25565, TargetPort: intstr.FromString("minecraft"),
				Protocol: corev1.ProtocolTCP}},
		},
	}
	if err := k8s.Create(ctx, svc); err != nil {
		t.Fatalf("creating service: %v", err)
	}
	t.Cleanup(func() { _ = k8s.Delete(context.Background(), svc) })
	slice := &discoveryv1.EndpointSlice{
		Namespace: gamesNS, Name: name + "-abcde",
		Labels:      map[string]string{discoveryv1.LabelServiceName: name},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: new("minecraft"), Port: new(backend.Port()), Protocol: new(corev1.ProtocolTCP)}},
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{fakeEndpointIP}, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}}},
	}
	if err := k8s.Create(ctx, slice); err != nil {
		t.Fatalf("creating endpoint slice: %v", err)
	}
	t.Cleanup(func() { _ = k8s.Delete(context.Background(), slice) })
	return slice
}

func getRoute(t *testing.T, r *gatewayv1alpha1.MinecraftRoute) *gatewayv1alpha1.MinecraftRoute {
	t.Helper()
	var out gatewayv1alpha1.MinecraftRoute
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(r), &out); err != nil {
		t.Fatalf("getting route: %v", err)
	}
	return &out
}

// ourParent returns the route's status entry for a parent written by this
// gateway.
func ourParent(r *gatewayv1alpha1.MinecraftRoute, gateway string, section string) *gatewayv1alpha1.RouteParentStatus {
	for i := range r.Status.Parents {
		p := &r.Status.Parents[i]
		s := ""
		if p.ParentRef.SectionName != nil {
			s = string(*p.ParentRef.SectionName)
		}
		if string(p.ControllerName) == gatewayv1alpha1.ControllerName && string(p.ParentRef.Name) == gateway && s == section {
			return p
		}
	}
	return nil
}

// ping and join run an mctest exchange on a new connection.
func ping(addr, host string) (mctest.StatusResult, error) {
	c, err := mctest.Dial(addr)
	if err != nil {
		return mctest.StatusResult{}, err
	}
	defer c.Close()
	return mctest.Ping(c, host, 767)
}

func join(addr, host string) (string, error) {
	c, err := mctest.Dial(addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	return mctest.Join(c, host)
}

// update re-reads obj, applies f and writes it back, retrying on conflicts
// with the gateway's status writes.
func update[T client.Object](t *testing.T, obj T, f func(T)) {
	t.Helper()
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if err := k8s.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return err
		}
		f(obj)
		return k8s.Update(ctx, obj)
	}); err != nil {
		t.Fatalf("updating %s: %v", obj.GetName(), err)
	}
}
