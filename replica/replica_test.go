package replica

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/dataplane"
)

func route(uid, rv string) gatewayv1alpha1.MinecraftRoute {
	return gatewayv1alpha1.MinecraftRoute{
		Namespace: "t", Name: uid, UID: types.UID(uid), ResourceVersion: rv}
}

func TestCovers(t *testing.T) {
	want := map[types.UID]uint64{"a": 10, "b": 20}
	cases := []struct {
		name        string
		cached      []gatewayv1alpha1.MinecraftRoute
		ok, missing bool
	}{
		{"same", []gatewayv1alpha1.MinecraftRoute{route("a", "10"), route("b", "20")}, true, false},
		{"newer", []gatewayv1alpha1.MinecraftRoute{route("a", "15"), route("b", "20")}, true, false},
		{"created after the list", []gatewayv1alpha1.MinecraftRoute{route("a", "10"), route("b", "20"), route("c", "31")}, true, false},
		{"older version", []gatewayv1alpha1.MinecraftRoute{route("a", "5"), route("b", "20")}, false, false},
		{"missing route", []gatewayv1alpha1.MinecraftRoute{route("a", "10")}, false, true},
		{"deleted before the list", []gatewayv1alpha1.MinecraftRoute{route("a", "10"), route("b", "20"), route("c", "25")}, false, false},
	}
	for _, c := range cases {
		if ok, missing, err := covers(c.cached, want, 30); err != nil || ok != c.ok || missing != c.missing {
			t.Errorf("%s: covers = %v, %v, %v; want %v, %v", c.name, ok, missing, err, c.ok, c.missing)
		}
	}
}

func scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(gatewayv1alpha1.AddToScheme(s))
	utilruntime.Must(gwapiv1.Install(s))
	return s
}

type builds struct{ calls atomic.Int32 }

func (b *builds) WaitForBuild(context.Context) error { b.calls.Add(1); return nil }

// withListRV makes a fake client report a list resourceVersion, which the
// fake client leaves empty.
func withListRV(c client.WithWatch, rv string) client.WithWatch {
	return interceptor.NewClient(c, interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			list.(metav1.ListMetaAccessor).GetListMeta().SetResourceVersion(rv)
			return nil
		},
	})
}

func startDataplane(t *testing.T) *dataplane.Dataplane {
	dp := dataplane.New(dataplane.Options{Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = dp.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return dp
}

// start runs r until the test ends and returns a function that stops it.
func start(t *testing.T, r *Replica) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

// TestReplicaStopsServingWhenLeaseExpires checks the serving gate: no
// new connections without a live Lease, and a fresh barrier before serving
// again.
func TestReplicaStopsServingWhenLeaseExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var failing atomic.Bool
		base := fake.NewClientBuilder().WithScheme(scheme()).Build()
		c := interceptor.NewClient(base, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				if failing.Load() {
					return errors.New("API unreachable")
				}
				return c.Create(ctx, o, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
				if failing.Load() {
					return errors.New("API unreachable")
				}
				return c.Update(ctx, o, opts...)
			},
		})
		dp := startDataplane(t)
		b := &builds{}
		stop := start(t, New(Options{Client: c, APIReader: withListRV(base, "1"), Cache: base, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: b, Log: slog.New(slog.DiscardHandler)}))

		synctest.Wait()
		if !dp.Serving() {
			t.Fatal("not serving after the first renewal")
		}
		// Renewals at 0s, 5s and 10s succeed, from 15s on they fail. The
		// replica stops a second before the lease duration has passed since
		// the start of the last good renewal: at 29s.
		synctest.Sleep(12 * time.Second)
		failing.Store(true)
		synctest.Sleep(17*time.Second - time.Millisecond)
		if !dp.Serving() {
			t.Fatal("stopped serving before its Lease lapsed")
		}
		synctest.Sleep(2 * time.Millisecond)
		if dp.Serving() {
			t.Fatal("still serving 19s after the last renewal of a 20s Lease")
		}
		barriers := b.calls.Load()
		failing.Store(false)
		synctest.Sleep(5 * time.Second)
		if !dp.Serving() || b.calls.Load() <= barriers {
			t.Errorf("serving = %v, barriers %d -> %d; want serving again after a barrier", dp.Serving(), barriers, b.calls.Load())
		}

		// Shutdown deletes the lease.
		stop()
		var l coordinationv1.LeaseList
		if err := base.List(t.Context(), &l); err != nil || len(l.Items) != 0 {
			t.Errorf("leases after shutdown: %d (%v)", len(l.Items), err)
		}
	})
}

// slowSwitch takes its delay to start serving, like a replica paused while
// it opens its sockets, and records each switch and whether a lookup at its
// end routes.
type slowSwitch struct {
	*dataplane.Dataplane
	delay time.Duration
	start time.Time

	mu       sync.Mutex
	switches []switchEvent
}

type switchEvent struct {
	serving, routes bool
	at              time.Duration
}

func (s *slowSwitch) SetServing(until time.Time) {
	s.Dataplane.SetServing(until)
	if !until.IsZero() {
		time.Sleep(s.delay)
	}
	_, routes := s.Route(0, "")
	s.mu.Lock()
	s.switches = append(s.switches, switchEvent{!until.IsZero(), routes, time.Since(s.start)})
	s.mu.Unlock()
}

// TestExpiryWaitsForTheSwitch: a switch the expiry passes during ends with
// serving off, and no lookup routes past the expiry while it runs.
func TestExpiryWaitsForTheSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := fake.NewClientBuilder().WithScheme(scheme()).Build()
		// The first renewal creates the Lease; every later one fails.
		c := interceptor.NewClient(base, interceptor.Funcs{
			Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
				return errors.New("API unreachable")
			},
		})
		dp := startDataplane(t)
		stopAfter := 19 * time.Second // a 20s Lease less StopMargin
		sw := &slowSwitch{Dataplane: dp, delay: stopAfter, start: time.Now()}
		start(t, New(Options{Client: c, APIReader: withListRV(base, "1"), Cache: base, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: sw, Builds: &builds{}, Log: slog.New(slog.DiscardHandler)}))
		synctest.Sleep(stopAfter)
		if dp.Serving() {
			t.Fatal("serving at the expiry the switch outlasted")
		}
		synctest.Sleep(time.Minute)
		sw.mu.Lock()
		defer sw.mu.Unlock()
		if want := []switchEvent{{true, false, stopAfter}}; !slices.Equal(sw.switches, want) {
			t.Errorf("switches = %+v, want %+v", sw.switches, want)
		}
	})
}

// TestRenewalAfterALapse checks a replica paused past its deadline: lookups
// refuse from the deadline on, and the renewal after it does not resume
// serving without a barrier.
func TestRenewalAfterALapse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme()).Build()
		dp := startDataplane(t)
		r := New(Options{Client: c, APIReader: withListRV(c, "1"), Cache: c, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: &builds{}, Log: slog.New(slog.DiscardHandler)})
		var st state
		if err := r.renew(t.Context(), &st, time.Now()); err != nil {
			t.Fatal(err)
		}
		r.serve(&st)
		if _, routes := dp.Route(0, ""); !routes {
			t.Fatal("not routing after the first renewal")
		}
		synctest.Sleep(19 * time.Second) // a 20s Lease less StopMargin
		if _, routes := dp.Route(0, ""); routes {
			t.Error("a lookup routes after the deadline")
		}
		if err := r.renew(t.Context(), &st, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, routes := dp.Route(0, ""); dp.Serving() || routes {
			t.Error("a renewal after the deadline resumed serving without a barrier")
		}
	})
}

// TestStaleExpiry checks that a replica whose deadline passed during an
// outage serves again with the first renewal after the API returned.
func TestStaleExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var failing atomic.Bool
		base := fake.NewClientBuilder().WithScheme(scheme()).Build()
		c := interceptor.NewClient(base, interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
				if failing.Load() {
					return errors.New("API unreachable")
				}
				return c.Update(ctx, o, opts...)
			},
		})
		dp := startDataplane(t)
		start(t, New(Options{Client: c, APIReader: withListRV(base, "1"), Cache: base, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: &builds{}, Log: slog.New(slog.DiscardHandler)}))
		// The renewals at 5s, 10s and 15s fail; the deadline passes at 19s.
		failing.Store(true)
		synctest.Sleep(18 * time.Second)
		failing.Store(false)
		synctest.Sleep(time.Second)
		synctest.Sleep(time.Second)
		if !dp.Serving() {
			t.Error("not serving after the renewal at 20s")
		}
	})
}

// heldBuilds holds each barrier's wait for a build until the test sends.
type heldBuilds chan struct{}

func (b heldBuilds) WaitForBuild(ctx context.Context) error {
	select {
	case <-b:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestRenewalLandingAfterTheDeadline checks that a renewal that starts
// before the deadline and lands after it does not resume serving without a
// barrier: the status writer may have stopped waiting for this replica
// meanwhile.
func TestRenewalLandingAfterTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			ok = iota
			failing
			slow
		)
		var mode atomic.Int32
		base := fake.NewClientBuilder().WithScheme(scheme()).Build()
		c := interceptor.NewClient(base, interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
				switch mode.Load() {
				case failing:
					return errors.New("API unreachable")
				case slow:
					time.Sleep(4500 * time.Millisecond)
				}
				return c.Update(ctx, o, opts...)
			},
		})
		dp := startDataplane(t)
		b := make(heldBuilds)
		start(t, New(Options{Client: c, APIReader: withListRV(base, "1"), Cache: base, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: b, Log: slog.New(slog.DiscardHandler)}))
		b <- struct{}{}
		synctest.Wait()
		if !dp.Serving() {
			t.Fatal("not serving after the first barrier")
		}
		// The renewals at 5s and 10s fail; the one at 15s starts before the
		// deadline at 19s and lands at 19.5s.
		mode.Store(failing)
		synctest.Sleep(11 * time.Second)
		mode.Store(slow)
		synctest.Sleep(9 * time.Second)
		if _, routes := dp.Route(0, ""); dp.Serving() || routes {
			t.Fatal("a renewal that landed after the deadline resumed serving without a barrier")
		}
		b <- struct{}{}
		synctest.Wait()
		if !dp.Serving() {
			t.Error("not serving after the barrier")
		}
	})
}

// TestRecreatedLease checks that a replica whose Lease was deleted under it
// runs the barrier again before it routes under the Lease it creates: the
// status writer may have confirmed the old one absent and acknowledged
// changes this replica's cache has not caught up with.
func TestRecreatedLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme()).Build()
		dp := startDataplane(t)
		b := make(heldBuilds)
		start(t, New(Options{Client: c, APIReader: withListRV(c, "1"), Cache: c, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: b, Log: slog.New(slog.DiscardHandler)}))
		b <- struct{}{}
		synctest.Wait()
		if !dp.Serving() {
			t.Fatal("not serving after the first barrier")
		}
		// Deleted at 1s: the renewal at 5s finds it gone, the one at 10s
		// creates a new one.
		synctest.Sleep(time.Second)
		lease := &coordinationv1.Lease{Namespace: "qumine-system", Name: LeaseName("pod-a")}
		if err := c.Delete(t.Context(), lease); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(10 * time.Second)
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(lease), lease); err != nil {
			t.Fatal(err)
		}
		if _, routes := dp.Route(0, ""); routes {
			t.Fatal("routes under the new Lease before a barrier")
		}
		b <- struct{}{}
		synctest.Wait()
		if _, routes := dp.Route(0, ""); !routes {
			t.Error("not routing after the barrier")
		}
	})
}

// TestReplicaWaitsForCache checks that a replica does not serve before its
// cache holds every route a fresh read returns.
func TestReplicaWaitsForCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := fake.NewClientBuilder().WithScheme(scheme()).Build()
		r0 := route("a", "")
		if err := api.Create(t.Context(), &r0); err != nil {
			t.Fatal(err)
		}
		var stale atomic.Bool
		stale.Store(true)
		cached := fake.NewClientBuilder().WithScheme(scheme()).Build()
		cache := interceptor.NewClient(cached, interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if stale.Load() {
					return c.List(ctx, list, opts...)
				}
				return api.List(ctx, list, opts...)
			},
		})
		dp := startDataplane(t)
		start(t, New(Options{Client: api, APIReader: withListRV(api, "1000"), Cache: cache, Namespace: "qumine-system",
			Identity: "pod-b", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: &builds{}, Log: slog.New(slog.DiscardHandler)}))

		synctest.Sleep(time.Minute)
		if dp.Serving() {
			t.Fatal("serving with a cache that misses a route")
		}
		stale.Store(false)
		// A barrier gives up after two renew intervals; the next one starts
		// with the next renewal.
		synctest.Sleep(15 * time.Second)
		if !dp.Serving() {
			t.Error("not serving after the cache caught up")
		}
	})
}

// TestBarrierListsAgainForADeletedRoute checks that a route deleted between
// the barrier's fresh list and the cache catching up does not hold the
// barrier until its timeout: a new list no longer has it.
func TestBarrierListsAgainForADeletedRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := fake.NewClientBuilder().WithScheme(scheme()).Build()
		r0 := route("a", "")
		if err := c.Create(t.Context(), &r0); err != nil {
			t.Fatal(err)
		}
		var lists atomic.Int32
		api := interceptor.NewClient(withListRV(c, "1000"), interceptor.Funcs{
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if err := cl.List(ctx, list, opts...); err != nil {
					return err
				}
				if _, ok := list.(*gatewayv1alpha1.MinecraftRouteList); ok && lists.Add(1) == 1 {
					return c.Delete(ctx, &r0) // the cache, c, never sees it again
				}
				return nil
			},
		})
		dp := startDataplane(t)
		start(t, New(Options{Client: c, APIReader: api, Cache: c, Namespace: "qumine-system",
			Identity: "pod-a", Scope: ScopeFor(nil), LeaseDuration: 20 * time.Second, RenewInterval: 5 * time.Second,
			Dataplane: dp, Builds: &builds{}, Log: slog.New(slog.DiscardHandler)}))
		synctest.Sleep(time.Second)
		if !dp.Serving() {
			t.Errorf("not serving 1s after a listed route was deleted (%d route lists)", lists.Load())
		}
	})
}
