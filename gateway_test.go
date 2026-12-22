package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/client-go/rest"

	"sigs.k8s.io/controller-runtime/pkg/cache"

	coordinationv1 "k8s.io/api/coordination/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/mctest"
	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
	"github.com/qumine/gateway/status"
)

// expectCondition checks a condition's status and reason, and that its
// observedGeneration is the object's generation.
func expectCondition(cs []metav1.Condition, t string, want metav1.ConditionStatus, reason string, gen int64) error {
	c := meta.FindStatusCondition(cs, t)
	switch {
	case c == nil:
		return fmt.Errorf("no %s condition in %+v", t, cs)
	case c.Status != want || (reason != "" && c.Reason != reason):
		return fmt.Errorf("%s = %s/%s (%s), want %s/%s", t, c.Status, c.Reason, c.Message, want, reason)
	case c.ObservedGeneration != gen:
		return fmt.Errorf("%s observedGeneration = %d, want %d", t, c.ObservedGeneration, gen)
	}
	return nil
}

// waitProgrammed waits until the route is accepted and programmed at its
// current generation.
func waitProgrammed(t *testing.T, r *gatewayv1alpha1.MinecraftRoute) *gatewayv1alpha1.MinecraftRoute {
	t.Helper()
	var got *gatewayv1alpha1.MinecraftRoute
	eventually(t, "route "+r.Name+" programmed", func() error {
		got = getRoute(t, r)
		p := ourParent(got, string(r.Spec.ParentRefs[0].Name), sectionOf(r.Spec.ParentRefs[0]))
		if p == nil {
			return errors.New("no parent status")
		}
		if err := expectCondition(p.Conditions, string(gwapiv1.RouteConditionAccepted), metav1.ConditionTrue, "Accepted", got.Generation); err != nil {
			return err
		}
		return expectCondition(p.Conditions, gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionTrue, status.ReasonProgrammed, got.Generation)
	})
	return got
}

func sectionOf(ref gwapiv1.ParentReference) string {
	if ref.SectionName == nil {
		return ""
	}
	return string(*ref.SectionName)
}

// Check status and readiness with the same route used to exercise listener updates.
func checkGatewayStatus(t *testing.T) {
	t.Helper()
	eventually(t, "GatewayClass accepted", func() error {
		var c gwapiv1.GatewayClass
		if err := k8s.Get(ctx, types.NamespacedName{Name: className}, &c); err != nil {
			return err
		}
		return expectCondition(c.Status.Conditions, "Accepted", metav1.ConditionTrue, "Accepted", c.Generation)
	})
	eventually(t, "Gateway accepted and programmed", func() error {
		var g gwapiv1.Gateway
		if err := k8s.Get(ctx, gatewayK, &g); err != nil {
			return err
		}
		if err := expectCondition(g.Status.Conditions, "Accepted", metav1.ConditionTrue, "Accepted", g.Generation); err != nil {
			return err
		}
		if err := expectCondition(g.Status.Conditions, "Programmed", metav1.ConditionTrue, "Programmed", g.Generation); err != nil {
			return err
		}
		var ls *gwapiv1.ListenerStatus
		for i := range g.Status.Listeners {
			if g.Status.Listeners[i].Name == listener {
				ls = &g.Status.Listeners[i]
			}
		}
		if ls == nil {
			return errors.New("no listener status")
		}
		if len(ls.SupportedKinds) != 1 || ls.SupportedKinds[0].Kind != "MinecraftRoute" ||
			ls.SupportedKinds[0].Group == nil || *ls.SupportedKinds[0].Group != gatewayv1alpha1.GroupName {
			return fmt.Errorf("supportedKinds = %+v", ls.SupportedKinds)
		}
		if ls.AttachedRoutes < 1 {
			return fmt.Errorf("attachedRoutes = %d", ls.AttachedRoutes)
		}
		for _, c := range []string{"Accepted", "Programmed", "ResolvedRefs"} {
			if err := expectCondition(ls.Conditions, c, metav1.ConditionTrue, "", g.Generation); err != nil {
				return err
			}
		}
		return expectCondition(ls.Conditions, "Conflicted", metav1.ConditionFalse, "NoConflicts", g.Generation)
	})

	resp, err := http.Get("http://" + probe + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/readyz = %d", resp.StatusCode)
	}
	var lease coordinationv1.Lease
	if err := k8s.Get(ctx, types.NamespacedName{Namespace: systemNS, Name: replica.LeaseName("replica-a")}, &lease); err != nil {
		t.Fatalf("replica lease: %v", err)
	}
	if _, err := strconv.ParseUint(lease.Annotations[replica.AnnotationWatermark], 10, 64); err != nil {
		t.Errorf("watermark annotation: %v", lease.Annotations)
	}
}

// TestHoldUntilUndrained holds a join while the route is drained and
// transfers the player once it is not, as the operator does when it wakes a
// server.
func TestHoldUntilUndrained(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	const icon = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAAAAACPAi4CAAAAG0lEQVR4nO3BgQAAAADDoPlT3+AEVQEAAAB8AxBAAAFGOA0dAAAAAElFTkSuQmCC"
	name := unique("held")
	backend := mctest.NewBackend(t)
	createBackend(t, name, backend)
	r := createRoute(t, name, []string{name + ".example.com"}, withUnavailable("Sleeping", "Starting.", true),
		func(r *gatewayv1alpha1.MinecraftRoute) {
			r.Spec.Drain = true
			r.Spec.Unavailable.JavaIcon = icon
			r.Spec.Unavailable.JavaMaxPlayers = 24
			r.Spec.Unavailable.SleepingMOTD = "Join to start"
			r.Spec.Unavailable.HoldTimeout = &metav1.Duration{Duration: time.Minute}
		})
	waitProgrammed(t, r)

	type result struct {
		res mctest.HeldJoin
		err error
	}
	done := make(chan result, 1)
	held, err := mctest.Dial(gwAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	_ = held.SetDeadline(time.Now().Add(30 * time.Second))
	// Since 26.4, Transfer sends decoded properties separately from the host.
	// The client serializes them back into its next handshake.
	const protocol = 779 // Java 26.4.1
	host := name + ".example.com"
	res, err := ping(gwAddr, host)
	if err != nil || res.Status.Favicon != icon || res.Status.Players != (minecraft.StatusPlayers{Max: 24}) || res.Status.Description.Text != "Join to start" || !res.Pong {
		t.Fatalf("drained status = %+v, %v", res, err)
	}
	address := host + "?_id=first&flag&_id=room%2B1&note=a+b%26c"
	go func() {
		res, err := mctest.JoinHeld(held, address, 25565, protocol)
		done <- result{res, err}
	}()
	eventually(t, "the join asks for a wake", func() error {
		if n := getRoute(t, r).Status.WakeRequests; n < 1 {
			return fmt.Errorf("wakeRequests = %d", n)
		}
		return nil
	})
	update(t, r, func(r *gatewayv1alpha1.MinecraftRoute) { r.Spec.Drain = false })
	got := <-done
	want := map[string]string{"_id": "room+1", "flag": "", "note": "a b&c"}
	if got.err != nil || got.res.Host != host || got.res.Port != 25565 || !maps.Equal(got.res.Properties, want) {
		t.Fatalf("held join = %+v, %v; want a transfer back to the same address", got.res, got.err)
	}
	c, err := mctest.Dial(gwAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	hs := mctest.Handshake(got.res.Host+"?_id=room%2B1&flag&note=a+b%26c", protocol, minecraft.IntentTransfer)
	if _, err := c.Write(hs); err != nil {
		t.Fatal(err)
	}
	// Connection 1 is the gateway checking the backend before the transfer.
	if rec := backend.WaitReceived(t, 2, len(hs)); !bytes.Equal(rec.Bytes[:len(hs)], hs) {
		t.Errorf("backend received %q, want the transfer handshake", rec.Bytes)
	}
}

// Each extra deployment has a separate listener and replica lease scope.
// A deliberately lagging replica must never stall another test's routes.
type testDeployment struct {
	gateway types.NamespacedName
	lease   types.NamespacedName
	addr    string
	stop    func()
}

func startDeployment(t *testing.T, opts ...func(*Options)) testDeployment {
	t.Helper()
	port := freePort()
	g := gatewayObject(unique("other-gw"), javaListener(listener, port))
	if err := k8s.Create(ctx, g); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, g) })
	key := client.ObjectKeyFromObject(g)
	identity := unique("replica")
	stop := startGateway(key, identity, "0", opts...)
	t.Cleanup(stop)
	return testDeployment{
		gateway: key, lease: types.NamespacedName{Namespace: systemNS, Name: replica.LeaseName(identity)},
		addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))), stop: stop,
	}
}

func TestEndpointReadinessUpdatesParent(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	name := unique("availability")
	slice := createBackend(t, name, mctest.NewBackend(t))
	r := createRoute(t, name, []string{name + ".example.com"})
	waitProgrammed(t, r)
	check := func(want metav1.ConditionStatus, reason string) {
		eventually(t, reason, func() error {
			p := ourParent(getRoute(t, r), gwName, listener)
			if p == nil {
				return errors.New("missing parent")
			}
			if err := expectCondition(p.Conditions, "Programmed", metav1.ConditionTrue, status.ReasonProgrammed, r.Generation); err != nil {
				return err
			}
			return expectCondition(p.Conditions, "JavaBackendAvailable", want, reason, r.Generation)
		})
	}
	check(metav1.ConditionTrue, "Ready")
	for _, ready := range []bool{false, true} {
		update(t, slice, func(s *discoveryv1.EndpointSlice) { s.Endpoints[0].Conditions.Ready = &ready })
		if ready {
			check(metav1.ConditionTrue, "Ready")
		} else {
			check(metav1.ConditionFalse, "NoReadyEndpoints")
		}
	}
}

// The API server test exercises the watch and the published status.
// status.TestAcknowledged covers expiry and missed renewals on a fake clock.
func TestProgrammedWaitsForReplicas(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	d := startDeployment(t)
	name := unique("drain")
	createBackend(t, name, mctest.NewBackend(t))
	r := createRoute(t, name, []string{name + ".example.com"}, withUnavailable("asleep", "stopped", true),
		withParents(parentRef(d.gateway.Name, listener)))
	previous := waitProgrammed(t, r)

	// A second replica has only applied the first generation. Give it a
	// long lease so expiry cannot satisfy the assertion when it catches up.
	scope := replica.ScopeFor(&d.gateway)
	peer := &coordinationv1.Lease{
		Namespace: systemNS, Name: replica.LeaseName(unique("peer")),
		Labels:      map[string]string{replica.LabelReplicaScope: scope.Hash},
		Annotations: map[string]string{replica.AnnotationScope: scope.Name, replica.AnnotationWatermark: previous.ResourceVersion},
		Spec:        coordinationv1.LeaseSpec{LeaseDurationSeconds: new(int32(60)), RenewTime: new(metav1.NowMicro())},
	}
	if err := k8s.Create(ctx, peer); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, peer) })

	update(t, r, func(r *gatewayv1alpha1.MinecraftRoute) { r.Spec.Drain = true })
	eventually(t, "drain accepted locally", func() error {
		p := ourParent(getRoute(t, r), d.gateway.Name, listener)
		if p == nil {
			return errors.New("no parent status")
		}
		if err := expectCondition(p.Conditions, "Accepted", metav1.ConditionTrue, "Accepted", r.Generation); err != nil {
			return err
		}
		if err := expectCondition(p.Conditions, "JavaBackendAvailable", metav1.ConditionFalse, "Drained", r.Generation); err != nil {
			return err
		}
		return expectCondition(p.Conditions, gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionTrue, status.ReasonProgrammed, previous.Generation)
	})
	if got, err := join(d.addr, name+".example.com"); err != nil || got != "stopped" {
		t.Errorf("join after drain: %q, %v", got, err)
	}

	peer.Annotations[replica.AnnotationWatermark] = r.ResourceVersion
	peer.Spec.RenewTime = new(metav1.NowMicro())
	if err := k8s.Update(ctx, peer); err != nil {
		t.Fatal(err)
	}
	waitProgrammed(t, r) // A legacy peer still acknowledges drain without a socket report.

	// An explicit empty report means no sockets. A deleted replica still
	// counts through its lease duration and margin, then drops out.
	peer.Annotations[replica.AnnotationOpenPorts] = ""
	peer.Spec.LeaseDurationSeconds = new(int32(3))
	if err := k8s.Update(ctx, peer); err != nil {
		t.Fatal(err)
	}
	waitNotProgrammed(t, r, d.gateway.Name)
	if err := k8s.Delete(ctx, peer); err != nil {
		t.Fatal(err)
	}
	waitProgrammed(t, r)
}

func waitNotProgrammed(t *testing.T, r *gatewayv1alpha1.MinecraftRoute, gateway string) {
	t.Helper()
	eventually(t, "peer bind failure at the existing generation", func() error {
		p := ourParent(getRoute(t, r), gateway, listener)
		if p == nil {
			return errors.New("no parent status")
		}
		return expectCondition(p.Conditions, "Programmed", metav1.ConditionFalse, status.ReasonNotProgrammed, r.Generation)
	})
}

func TestPeerListenerRecovery(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	d := startDeployment(t)
	name := unique("peer-bind")
	host := name + ".example.com"
	createBackend(t, name, mctest.NewBackend(t))
	r := createRoute(t, name, []string{host}, withParents(parentRef(d.gateway.Name, listener)))
	waitProgrammed(t, r) // Elect the IPv4 replica before starting the peer.

	_, port, err := net.SplitHostPort(d.addr)
	if err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort("::1", port)
	blocker, err := net.Listen("tcp6", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	extra := freePort()
	g := gatewayObject(d.gateway.Name)
	update(t, g, func(g *gwapiv1.Gateway) {
		g.Spec.Listeners = append(g.Spec.Listeners, javaListener("extra", extra))
	})
	other := unique("healthy")
	createBackend(t, other, mctest.NewBackend(t))
	healthy := createRoute(t, other, []string{other + ".example.com"}, withParents(parentRef(d.gateway.Name, "extra")))
	t.Cleanup(startGateway(d.gateway, unique("peer"), "0", func(o *Options) { o.BindAddress = "::1" }))
	waitNotProgrammed(t, r, d.gateway.Name)
	waitProgrammed(t, healthy)
	checkPing := func(address, hostname string) {
		t.Helper()
		eventually(t, "Java backend on "+address, func() error {
			res, err := ping(address, hostname)
			if err != nil {
				return err
			}
			if res.Status.Description.Text != mctest.BackendMOTD {
				return fmt.Errorf("status = %+v", res.Status)
			}
			return nil
		})
	}
	checkPing(d.addr, host)
	checkPing(net.JoinHostPort("::1", strconv.Itoa(int(extra))), other+".example.com")
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	checkPing(addr, host)
	waitProgrammed(t, r)
}

func TestListenerOpenClose(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	backend := mctest.NewBackend(t)
	name := unique("listeners")
	host := name + ".example.com"
	createBackend(t, name, backend)
	// A whole-Gateway parent attaches to every listener.
	r := createRoute(t, name, []string{host}, withParents(parentRef(gwName, "")))
	waitProgrammed(t, r)
	checkGatewayStatus(t)

	port := freePort()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))
	if _, err := ping(addr, host); err == nil {
		t.Fatal("port answers before the listener exists")
	}
	g := gatewayObject(gwName)
	update(t, g, func(g *gwapiv1.Gateway) {
		g.Spec.Listeners = append(g.Spec.Listeners, javaListener("extra", port))
	})
	t.Cleanup(func() {
		update(t, g, func(g *gwapiv1.Gateway) {
			g.Spec.Listeners = slices.DeleteFunc(g.Spec.Listeners, func(l gwapiv1.Listener) bool { return l.Name == "extra" })
		})
	})
	eventually(t, "new listener serves", func() error {
		res, err := ping(addr, host)
		if err != nil {
			return err
		}
		if res.Status.Description.Text != mctest.BackendMOTD {
			return fmt.Errorf("status = %+v", res.Status)
		}
		return nil
	})
	eventually(t, "new listener status", func() error {
		var gw gwapiv1.Gateway
		if err := k8s.Get(ctx, gatewayK, &gw); err != nil {
			return err
		}
		for _, l := range gw.Status.Listeners {
			if l.Name == "extra" {
				if l.AttachedRoutes < 1 {
					return fmt.Errorf("attachedRoutes = %d", l.AttachedRoutes)
				}
				return expectCondition(l.Conditions, "Programmed", metav1.ConditionTrue, "Programmed", gw.Generation)
			}
		}
		return errors.New("no status for the new listener")
	})

	// An open session survives the listener's removal; new connections
	// are refused.
	c, err := mctest.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	hello := append(mctest.Handshake(host, 767, minecraft.IntentLogin), mctest.LoginStart("x", [16]byte{})...)
	if _, err := c.Write(hello); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, make([]byte, len(hello))); err != nil {
		t.Fatal(err)
	}
	update(t, g, func(g *gwapiv1.Gateway) {
		g.Spec.Listeners = slices.DeleteFunc(g.Spec.Listeners, func(l gwapiv1.Listener) bool { return l.Name == "extra" })
	})
	eventually(t, "removed listener closed", func() error {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			return errors.New("still accepting")
		}
		return nil
	})
	more := mctest.EncryptionResponse()
	if _, err := c.Write(more); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(c, make([]byte, len(more))); err != nil {
		t.Errorf("open session ended with its listener: %v", err)
	}
}

// TestSecondDeployment runs a second gateway deployment for another Gateway
// in the same cluster: each writes only its own route parent entries, and
// a stopped replica deletes its Lease. Its counters outlive the drain, so
// the end of a session it counted moves activeSequence.
func TestSecondDeployment(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	// Keep periodic ticks out of the session's start and end reports.
	d := startDeployment(t, func(o *Options) {
		o.CountDelay = time.Millisecond
		o.ActivityIntervalOverride = time.Hour
		o.ShutdownTimeout = 100 * time.Millisecond
	})
	other := d.gateway.Name
	backend := mctest.NewBackend(t)
	name := unique("two-parents")
	host := name + ".example.com"
	createBackend(t, name, backend)
	r := createRoute(t, name, []string{host}, withParents(parentRef(gwName, listener), parentRef(other, listener)),
		func(r *gatewayv1alpha1.MinecraftRoute) {
			r.Spec.ActivityReportInterval = &metav1.Duration{Duration: 30 * time.Second}
		})
	eventually(t, "both deployments write their entry", func() error {
		got := getRoute(t, r)
		for _, gw := range []string{gwName, other} {
			p := ourParent(got, gw, listener)
			if p == nil {
				return fmt.Errorf("no entry for %s", gw)
			}
			if err := expectCondition(p.Conditions, gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionTrue, "", got.Generation); err != nil {
				return fmt.Errorf("%s: %w", gw, err)
			}
		}
		return nil
	})
	addr := d.addr
	for _, a := range []string{gwAddr, addr} {
		if res, err := ping(a, host); err != nil || res.Status.Description.Text != mctest.BackendMOTD {
			t.Errorf("ping via %s: %+v, %v", a, res, err)
		}
	}
	// The first deployment does not serve the other Gateway's listener.
	var lease coordinationv1.Lease
	if err := k8s.Get(ctx, d.lease, &lease); err != nil {
		t.Fatal(err)
	}
	if lease.Labels[replica.LabelReplicaScope] == replica.ScopeFor(&gatewayK).Hash {
		t.Error("both deployments share a scope")
	}

	// A session counted by the second deployment stays open until its drain
	// closes it.
	session, err := mctest.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	_ = session.SetDeadline(time.Now().Add(30 * time.Second))
	for _, b := range [][]byte{
		append(mctest.Handshake(host, 767, minecraft.IntentLogin), mctest.LoginStart("x", [16]byte{})...),
		mctest.EncryptionResponse(),
	} {
		if _, err := session.Write(b); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(session, make([]byte, len(b))); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the session counted", func() error {
		if n := countedConnections(t); n < 1 {
			return fmt.Errorf("%v counted connections", n)
		}
		return nil
	})
	// The first deployment reports the route's activity every 2s.
	eventually(t, "activity reported", func() error {
		if a := getRoute(t, r).Status.Activity; a == nil || a.ReportSequence < 1 || a.ActiveSequence != 1 ||
			len(a.GatewayReports) != 1 || a.GatewayReports[0].Namespace != systemNS ||
			a.GatewayReports[0].Name != gwName || a.GatewayReports[0].ReportSequence != a.ReportSequence {
			return fmt.Errorf("activity = %+v", a)
		}
		return nil
	})

	d.stop()
	if err := k8s.Get(ctx, d.lease, &lease); !apierrors.IsNotFound(err) {
		t.Errorf("replica lease after shutdown: %v", err)
	}
	if a := getRoute(t, r).Status.Activity; a == nil || a.ActiveSequence != 2 {
		t.Errorf("activity after a counted session ended in the drain = %+v, want activeSequence 2", a)
	}
	if _, err := ping(addr, host); err == nil {
		t.Error("stopped deployment still serves")
	}
	// The other deployment's entry stays; this one's is untouched.
	got := getRoute(t, r)
	if ourParent(got, other, listener) == nil || ourParent(got, gwName, listener) == nil {
		t.Errorf("parents after stop = %+v", got.Status.Parents)
	}
}

// countedConnections reads qumine_gateway_counted_connections, which every
// gateway in the test process shares.
func countedConnections(t *testing.T) float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "qumine_gateway_counted_connections" {
			return f.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatal("no qumine_gateway_counted_connections metric")
	return 0
}

// TestReadyUntilTheLeaseDeadline checks that readiness ends at the Lease
// deadline, as lookups do, also before the expiry closed the sockets.
func TestReadyUntilTheLeaseDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dp := dataplane.New(dataplane.Options{Log: slog.New(slog.DiscardHandler)})
		check := ready(dp)
		dp.SetServing(time.Now().Add(time.Second))
		if err := check(nil); err != nil {
			t.Fatalf("not ready before the deadline: %v", err)
		}
		synctest.Sleep(time.Second)
		if err := check(nil); err == nil {
			t.Error("ready at the deadline, where lookups stop routing")
		}
	})
}

type failingCache struct {
	cache.Cache
	failure error
}

func (c failingCache) Start(context.Context) error             { return c.failure }
func (failingCache) WaitForCacheSync(ctx context.Context) bool { <-ctx.Done(); return false }

func TestCacheStartupFailure(t *testing.T) {
	failure := errors.New("cannot start cache")
	g := &Gateway{log: slog.New(slog.DiscardHandler), opts: Options{MetricsAddress: "127.0.0.1:0"}, cache: failingCache{failure: failure}, dp: dataplane.New(dataplane.Options{})}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := g.Run(ctx); !errors.Is(err, failure) {
		t.Fatalf("expected startup failure, got %v", err)
	}
}

func TestGatewayScrape(t *testing.T) {
	g := &Gateway{log: slog.New(slog.DiscardHandler), writer: &status.Writer{}, opts: Options{MetricsAddress: "127.0.0.1:0"}, dp: dataplane.New(dataplane.Options{})}
	servers, err := g.listen()
	if err != nil {
		t.Fatal(err)
	}
	defer servers[0].ln.Close()
	for _, serving := range []string{"0", "1"} {
		if serving == "1" {
			g.dp.SetServing(time.Now().Add(time.Minute))
		}
		w := httptest.NewRecorder()
		servers[0].srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
		for _, sample := range []string{
			`qumine_gateway_backend_dial_duration_seconds_count{protocol="bedrock"} `,
			`qumine_gateway_backend_dial_failures_total{protocol="java",reason="timeout"} `,
			`qumine_gateway_java_handshakes_total{intent="transfer",result="proxied"} `,
			"qumine_gateway_route_ack_duration_seconds_count ",
			"qumine_gateway_route_ack_pending 0\n",
			"qumine_gateway_route_ack_oldest_pending_seconds 0\n",
			"qumine_gateway_serving " + serving + "\n",
			"qumine_gateway_connections_total{result=\"no_route\"} ",
			"qumine_gateway_holds_total{outcome=\"refused\"} ",
			"qumine_gateway_voice_packets_total{result=\"reply_error\"} ",
			"qumine_gateway_bedrock_joins_total{result=\"expired\"} ",
		} {
			if !strings.Contains(w.Body.String(), sample) {
				t.Errorf("missing sample %q", sample)
			}
		}
	}
	g.opts.MetricsAddress = "0"
	if ls, err := g.listen(); err != nil || len(ls) != 0 {
		t.Fatalf("disabled metrics listener: %v, %v", ls, err)
	}
}

type failingTransport struct {
	http.RoundTripper
	*routeOutage
}

type routeOutage struct {
	path                          string
	recovering, failed, recovered atomic.Bool
}

func (o failingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPatch || !strings.HasSuffix(req.URL.Path, o.path) {
		return o.RoundTripper.RoundTrip(req)
	}
	if !o.recovering.Load() {
		o.failed.Store(true)
		return nil, errors.New("route status unavailable")
	}
	resp, err := o.RoundTripper.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusOK {
		o.recovered.Store(true)
	}
	return resp, err
}

func TestPartialCounterFailure(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	fast := func(o *Options) { o.ActivityIntervalOverride = 500 * time.Millisecond }
	d := startDeployment(t, fast)
	name := unique("occupied")
	createBackend(t, name, mctest.NewBackend(t))
	r := createRoute(t, name, []string{name + ".example.com"}, withParents(parentRef(d.gateway.Name, listener)),
		func(r *gatewayv1alpha1.MinecraftRoute) {
			r.Spec.ActivityReportInterval = &metav1.Duration{Duration: 30 * time.Second}
		})
	r = waitProgrammed(t, r)

	// Only the second replica has a counted session. Inject it at the
	// protocol hook so both processes can share one loopback listener port.
	o := testOptions(d.gateway, unique("peer"), "0")
	fast(&o)
	outage := &routeOutage{path: "/minecraftroutes/" + name + "/status"}
	config := rest.CopyConfig(cfg)
	config.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return failingTransport{rt, outage}
	})
	g, err := New(config, o, testLog)
	if err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- g.Run(run) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	release := g.counters.SessionCounted(routing.RouteRef{NamespacedName: client.ObjectKeyFromObject(r), UID: r.UID})
	defer release()
	eventually(t, "healthy peer reports despite failed writes", func() error {
		a := getRoute(t, r).Status.Activity
		if !outage.failed.Load() || a == nil || a.ReportSequence < 2 || a.ActiveSequence < 2 {
			return fmt.Errorf("failure %t, activity %+v", outage.failed.Load(), a)
		}
		return nil
	})
	outage.recovering.Store(true)
	eventually(t, "occupied replica resumes writing", func() error {
		var l coordinationv1.Lease
		if err := k8s.Get(ctx, types.NamespacedName{Namespace: systemNS, Name: replica.LeaseName(o.Identity)}, &l); err != nil {
			return err
		}
		if l.Annotations[replica.AnnotationActivity] != "" {
			return errors.New("still advertising failed activity")
		}
		if !outage.recovered.Load() {
			return errors.New("no successful patch")
		}
		return nil
	})
	release()
	idle := getRoute(t, r).Status.Activity
	eventually(t, "reports resume without activity", func() error {
		a := getRoute(t, r).Status.Activity
		if a.ActiveSequence != idle.ActiveSequence {
			idle = a
		}
		if a.ReportSequence < idle.ReportSequence+4 {
			return fmt.Errorf("activity %+v since %+v", a, idle)
		}
		return nil
	})
}
