package activity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

	"github.com/qumine/gateway/routing"
)

func scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(gatewayv1alpha1.AddToScheme(s))
	utilruntime.Must(gwapiv1.Install(s))
	return s
}

var ref = routing.RouteRef{Namespace: "t", Name: "r", UID: "u"}

// cluster returns a fake API server holding the route of ref.
func cluster(interval *metav1.Duration) client.WithWatch {
	r := &gatewayv1alpha1.MinecraftRoute{Namespace: "t", Name: "r", UID: "u",
		Spec: gatewayv1alpha1.MinecraftRouteSpec{ActivityReportInterval: interval}}
	return fake.NewClientBuilder().WithScheme(scheme()).WithObjects(r).WithStatusSubresource(r).Build()
}

// replica runs counters that write to c until the test ends.
func replica(t *testing.T, c client.Client) *Counters {
	counters := New(Options{Client: c, Cache: c, APIReader: c, Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = counters.Start(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return counters
}

func status(t *testing.T, c client.Client) gatewayv1alpha1.MinecraftRouteStatus {
	t.Helper()
	var r gatewayv1alpha1.MinecraftRoute
	if err := c.Get(t.Context(), ref.NamespacedName, &r); err != nil {
		t.Fatal(err)
	}
	return r.Status
}

// TestWakeRateLimit checks that a flood of joins increments wakeRequests
// once at once and once more when the interval ends, never more, also when
// the counters stop inside the interval.
func TestWakeRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(nil)
		counters := New(Options{Client: c, Cache: c, APIReader: c, Log: slog.New(slog.DiscardHandler)})
		ctx, stop := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() { _ = counters.Start(ctx); close(stopped) }()
		for range 5 {
			counters.WakeRequested(ref)
		}
		synctest.Wait()
		if n := status(t, c).WakeRequests; n != 1 {
			t.Fatalf("wakeRequests = %d after the first join, want 1", n)
		}
		synctest.Sleep(wakeInterval - time.Millisecond)
		if n := status(t, c).WakeRequests; n != 1 {
			t.Fatalf("wakeRequests = %d within the interval, want 1", n)
		}
		synctest.Sleep(time.Millisecond)
		if n := status(t, c).WakeRequests; n != 2 {
			t.Fatalf("wakeRequests = %d when the interval ended, want 2", n)
		}
		synctest.Sleep(time.Minute)
		if n := status(t, c).WakeRequests; n != 2 {
			t.Errorf("wakeRequests = %d without further joins, want 2", n)
		}

		counters.WakeRequested(ref)
		counters.WakeRequested(ref)
		stop()
		synctest.Sleep(wakeInterval - time.Millisecond)
		if n := status(t, c).WakeRequests; n != 3 {
			t.Errorf("wakeRequests = %d within the interval the counters stopped in, want 3", n)
		}
		<-stopped
		if n := status(t, c).WakeRequests; n != 4 {
			t.Errorf("wakeRequests = %d after the counters stopped, want 4", n)
		}
	})
}

// TestStopWritesWhatIsOwed checks that the counters' stop writes what is
// owed within its cap: a write in flight that gets no answer, and the
// trailing wake after a transient error, are made again, and routes beyond
// those written at once are written too. However many routes are owed, the
// stop ends one write timeout after the last wake is due, and at once when
// the API server refuses a write for good.
func TestStopWritesWhatIsOwed(t *testing.T) {
	never := func(ctx context.Context, _ int32, _ func() error) error { <-ctx.Done(); return ctx.Err() }
	for _, tc := range []struct {
		name string
		// routes joined, and joins per route: a second join folds into a
		// wake written when the interval ends.
		routes, joins int
		// patch answers the n-th status write.
		patch func(ctx context.Context, n int32, write func() error) error
		wakes int64
		// within bounds the stop.
		within time.Duration
	}{
		{"unanswered write in flight", 1, 1, func(ctx context.Context, n int32, write func() error) error {
			if n == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return write()
		}, 1, 0},
		{"transient error at the trailing wake", 1, 2, func(_ context.Context, n int32, write func() error) error {
			if n == 2 {
				return apierrors.NewServiceUnavailable("try again")
			}
			return write()
		}, 2, wakeInterval + writeTimeout},
		{"more routes than writes at once", maxWrites + 1, 1, func(ctx context.Context, _ int32, write func() error) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
				return write()
			}
		}, maxWrites + 1, writeTimeout},
		{"more routes than writes at once, never answered", maxWrites + 1, 1, never, 0, writeTimeout},
		{"rejected for good", 1, 1, func(context.Context, int32, func() error) error {
			return apierrors.NewForbidden(gatewayv1alpha1.SchemeGroupVersion.WithResource("minecraftroutes").GroupResource(),
				ref.Name, errors.New("denied by policy"))
		}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := cluster(nil)
				var calls atomic.Int32
				c := interceptor.NewClient(api, interceptor.Funcs{SubResourcePatch: func(ctx context.Context, c client.Client,
					sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					return tc.patch(ctx, calls.Add(1), func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) })
				}})
				refs := []routing.RouteRef{ref}
				for i := 1; i < tc.routes; i++ {
					r := &gatewayv1alpha1.MinecraftRoute{
						Namespace: "t", Name: fmt.Sprint("r", i), UID: types.UID(fmt.Sprint("u", i))}
					if err := api.Create(t.Context(), r); err != nil {
						t.Fatal(err)
					}
					refs = append(refs, routing.RouteRef{NamespacedName: client.ObjectKeyFromObject(r), UID: r.UID})
				}
				counters := New(Options{Client: c, Cache: c, APIReader: c, Log: slog.New(slog.DiscardHandler)})
				ctx, stop := context.WithCancel(t.Context())
				stopped := make(chan struct{})
				go func() { _ = counters.Start(ctx); close(stopped) }()
				for range tc.joins {
					for _, r := range refs {
						counters.WakeRequested(r)
					}
				}
				synctest.Wait()
				stopping := time.Now()
				stop()
				<-stopped
				if took := time.Since(stopping); took > tc.within {
					t.Errorf("the stop took %s, want at most %s", took, tc.within)
				}
				var routes gatewayv1alpha1.MinecraftRouteList
				if err := api.List(t.Context(), &routes); err != nil {
					t.Fatal(err)
				}
				var wakes int64
				for _, r := range routes.Items {
					wakes += r.Status.WakeRequests
				}
				if wakes != tc.wakes {
					t.Errorf("wakeRequests = %d over all routes after the counters stopped, want %d", wakes, tc.wakes)
				}
			})
		})
	}
}

// TestStuckRoute: a route whose status writes the API server rejects, or
// does not answer, does not hold up another route's wake and keeps its
// increments; a stalled write is retried. A route deleted under its write
// owes nothing more.
func TestStuckRoute(t *testing.T) {
	routes := gatewayv1alpha1.SchemeGroupVersion.WithResource("minecraftroutes").GroupResource()
	for _, tc := range []struct {
		name  string
		patch func(ctx context.Context, write func() error) error
		wakes int64
		owed  bool
	}{
		{"rejected", func(context.Context, func() error) error {
			return apierrors.NewForbidden(routes, ref.Name, errors.New("denied by policy"))
		}, 0, true},
		{"never answered", func(ctx context.Context, _ func() error) error { <-ctx.Done(); return ctx.Err() }, 0, true},
		{"answered after a stall", func() func(context.Context, func() error) error {
			stalled := false
			return func(ctx context.Context, write func() error) error {
				if !stalled {
					stalled = true
					<-ctx.Done()
					return ctx.Err()
				}
				return write()
			}
		}(), 1, false},
		{"deleted under the write", func(context.Context, func() error) error {
			return apierrors.NewNotFound(routes, ref.Name)
		}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := cluster(nil)
				other := &gatewayv1alpha1.MinecraftRoute{Namespace: "t", Name: "o", UID: "o"}
				if err := api.Create(t.Context(), other); err != nil {
					t.Fatal(err)
				}
				c := interceptor.NewClient(api, interceptor.Funcs{SubResourcePatch: func(ctx context.Context, c client.Client,
					sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					write := func() error { return c.SubResource(sub).Patch(ctx, obj, patch, opts...) }
					if obj.GetName() == ref.Name {
						return tc.patch(ctx, write)
					}
					return write()
				}})
				counters := replica(t, c)
				counters.WakeRequested(ref)
				counters.WakeRequested(routing.RouteRef{NamespacedName: client.ObjectKeyFromObject(other), UID: other.UID})
				synctest.Wait()
				if err := api.Get(t.Context(), client.ObjectKeyFromObject(other), other); err != nil {
					t.Fatal(err)
				}
				if n := other.Status.WakeRequests; n != 1 {
					t.Errorf("wakeRequests of another route = %d, want 1", n)
				}
				synctest.Sleep(2 * time.Minute)
				if n := status(t, api).WakeRequests; n != tc.wakes {
					t.Errorf("wakeRequests = %d, want %d", n, tc.wakes)
				}
				if owed := counters.owed(); owed != tc.owed {
					t.Errorf("owed() = %v, want %v", owed, tc.owed)
				}
			})
		})
	}
}

// TestRefusalBackoff: a route whose status writes the API server refuses
// for good is retried after a second, then after twice the previous wait,
// up to a minute. A write that succeeds starts the backoff again.
func TestRefusalBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var mu sync.Mutex
		var at []time.Duration
		refuse := true
		c := interceptor.NewClient(cluster(nil), interceptor.Funcs{SubResourcePatch: func(ctx context.Context, c client.Client,
			sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			mu.Lock()
			at = append(at, time.Since(start))
			refused := refuse
			mu.Unlock()
			if refused {
				return apierrors.NewForbidden(gatewayv1alpha1.SchemeGroupVersion.WithResource("minecraftroutes").GroupResource(),
					ref.Name, errors.New("denied by policy"))
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		}})
		setRefuse := func(r bool) { mu.Lock(); refuse = r; mu.Unlock() }
		counters := replica(t, c)
		counters.WakeRequested(ref)
		synctest.Sleep(4 * time.Minute)
		setRefuse(false)
		synctest.Sleep(10 * time.Second)
		if n := status(t, c).WakeRequests; n != 1 {
			t.Fatalf("wakeRequests = %d once the API server accepts the write, want 1", n)
		}
		setRefuse(true)
		counters.WakeRequested(ref)
		synctest.Sleep(5 * time.Second)
		var want []time.Duration
		for _, s := range []int{0, 1, 3, 7, 15, 31, 63, 123, 183, 243, 250, 251, 253} {
			want = append(want, time.Duration(s)*time.Second)
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(at, want) {
			t.Errorf("writes at %v, want %v", at, want)
		}
	})
}

// TestHangingRoutes: routes whose status writes the API server never
// answers take at most half of the writes at once, so another route's wake
// goes out at once however many of them hang, and a second after a write
// that failed fast.
func TestHangingRoutes(t *testing.T) {
	for _, tc := range []struct {
		name string
		// fails is how many of the route's first writes fail fast.
		fails int
		after time.Duration
	}{
		{"never failed", 0, 0},
		{"after one fast failure", 1, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := cluster(nil)
				var hanging []routing.RouteRef
				for i := range 2 * maxWrites {
					r := &gatewayv1alpha1.MinecraftRoute{
						Namespace: "t", Name: fmt.Sprint("hanging", i), UID: types.UID(fmt.Sprint("hanging", i))}
					if err := api.Create(t.Context(), r); err != nil {
						t.Fatal(err)
					}
					hanging = append(hanging, routing.RouteRef{NamespacedName: client.ObjectKeyFromObject(r), UID: r.UID})
				}
				var fails atomic.Int32
				fails.Store(int32(tc.fails))
				c := interceptor.NewClient(api, interceptor.Funcs{SubResourcePatch: func(ctx context.Context, c client.Client,
					sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if obj.GetName() != ref.Name {
						<-ctx.Done()
						return ctx.Err()
					}
					if fails.Add(-1) >= 0 {
						return apierrors.NewServiceUnavailable("overloaded")
					}
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				}})
				counters := replica(t, c)
				for _, r := range hanging {
					counters.WakeRequested(r)
				}
				// Every hanging route's write has timed out at least once,
				// and they keep retrying.
				synctest.Sleep(time.Minute + time.Second/2)
				counters.WakeRequested(ref)
				synctest.Sleep(tc.after)
				if n := status(t, api).WakeRequests; n != 1 {
					t.Errorf("wakeRequests = %d after %v while %d routes hang, want 1", n, tc.after, len(hanging))
				}
			})
		})
	}
}

// TestActivity follows two replicas of a route with a 30s interval. One
// report per interval is enough, so the second replica skips its own when
// the first reported since its last tick. activeSequence moves while a
// replica holds counted connections, and once more when the last closes.
func TestActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cluster(&metav1.Duration{Duration: 30 * time.Second})
		snap := &routing.Snapshot{Bindings: map[types.NamespacedName]*routing.Binding{
			ref.NamespacedName: {Route: ref, ActivityInterval: 30 * time.Second}}}
		start := time.Now()
		a := replica(t, c)
		a.Sync(nil, snap)
		synctest.Sleep(10 * time.Second)
		b := replica(t, c)
		b.Sync(nil, snap)
		want := func(report, active int64) {
			t.Helper()
			if got := status(t, c).Activity; got == nil || got.ReportSequence != report || got.ActiveSequence != active {
				t.Fatalf("at %v: activity = %+v, want reportSequence %d, activeSequence %d", time.Since(start), got, report, active)
			}
		}

		// a ticks at 30s and 60s, b at 40s, after a had reported.
		synctest.Sleep(55 * time.Second)
		want(2, 0)
		// At 65s each replica reports its first counted session immediately.
		release := b.SessionCounted(ref)
		synctest.Wait()
		want(2, 1)
		second := b.SessionCounted(ref)
		release()
		synctest.Wait()
		want(2, 1)
		other := a.SessionCounted(ref)
		synctest.Wait()
		want(2, 2)
		// b still reports activity at 70s even though a reported at 60s.
		synctest.Sleep(10 * time.Second)
		want(2, 3)
		second()
		other()
		synctest.Wait()
		want(2, 5)
		// a reports at 90s and 120s while both replicas are idle.
		synctest.Sleep(time.Minute)
		want(4, 5)
	})
}

// TestActivityAfterTheListenerMoved: a replica that lost a route's listener
// keeps reporting the sessions that survived (also those counted later) at
// the route's current interval, reports nothing once they ended, and bound
// again reports after the other replicas' reports.
func TestActivityAfterTheListenerMoved(t *testing.T) {
	interval := func(d time.Duration) func(*testing.T, client.Client) {
		return func(t *testing.T, c client.Client) {
			var r gatewayv1alpha1.MinecraftRoute
			if err := c.Get(t.Context(), ref.NamespacedName, &r); err != nil {
				t.Fatal(err)
			}
			r.Spec.ActivityReportInterval = &metav1.Duration{Duration: d}
			if err := c.Update(t.Context(), &r); err != nil {
				t.Fatal(err)
			}
		}
	}
	reported := func(t *testing.T, c client.Client) {
		var r gatewayv1alpha1.MinecraftRoute
		if err := c.Get(t.Context(), ref.NamespacedName, &r); err != nil {
			t.Fatal(err)
		}
		if r.Status.Activity == nil {
			t.Fatal("missing activity before rebind")
		}
		r.Status.Activity.ReportSequence = 50
		if err := c.Status().Update(t.Context(), &r); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// before is the route's activityReportInterval while it is bound.
		before       time.Duration
		countedAfter bool
		// update changes the route after the move; a snapshot follows,
		// which binds the route again with rebind.
		update func(*testing.T, client.Client)
		rebind bool
		// report is reportSequence after two ticks.
		report int64
		// closedAtOnce closes the session counted after the move before
		// the counters looked up the route's interval.
		closedAtOnce bool
	}{
		{name: "counted before the move", before: 30 * time.Second},
		{name: "counted after the move", before: 30 * time.Second, countedAfter: true},
		{name: "counted after the move, closed before its ticker started", before: 30 * time.Second, countedAfter: true, closedAtOnce: true},
		{name: "enabled after the move", update: interval(30 * time.Second)},
		{name: "interval shortened after the move", before: 10 * time.Minute, update: interval(30 * time.Second)},
		{name: "bound again after other replicas reported", before: 30 * time.Second, update: reported, rebind: true, report: 52},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var before *metav1.Duration
				if tc.before > 0 {
					before = &metav1.Duration{Duration: tc.before}
				}
				c := cluster(before)
				// Reads wait while the test holds the token.
				hold := make(chan struct{}, 1)
				cache := interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch,
					key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					hold <- struct{}{}
					<-hold
					return c.Get(ctx, key, obj, opts...)
				}})
				bound := func() *routing.Snapshot {
					b := &routing.Binding{Route: ref, ActivityInterval: tc.before}
					if act := status(t, c).Activity; act != nil {
						b.ReportSequence = act.ReportSequence
					}
					return &routing.Snapshot{Bindings: map[types.NamespacedName]*routing.Binding{ref.NamespacedName: b}}
				}
				a := replica(t, cache)
				a.Sync(nil, bound())
				var release func()
				if !tc.countedAfter {
					release = a.SessionCounted(ref)
				}
				synctest.Sleep(time.Second)
				if before == nil && status(t, c).Activity != nil {
					t.Fatal("counting a session reported activity on a disabled route")
				}
				a.Sync(nil, &routing.Snapshot{})
				if tc.update != nil {
					tc.update(t, c)
					next := &routing.Snapshot{}
					if tc.rebind {
						next = bound()
					}
					a.Sync(nil, next)
				}
				synctest.Sleep(time.Second)
				if tc.countedAfter {
					if tc.closedAtOnce {
						hold <- struct{}{}
					}
					release = a.SessionCounted(ref)
					if tc.closedAtOnce {
						synctest.Wait()
						release()
						<-hold
					}
				}
				want := func(report, active int64) {
					t.Helper()
					got := status(t, c).Activity
					if got == nil {
						got = &gatewayv1alpha1.RouteActivity{}
					}
					if got.ReportSequence != report || got.ActiveSequence != active {
						t.Fatalf("activity = %+v, want reportSequence %d, activeSequence %d", got, report, active)
					}
				}

				// Two ticks of a ticker that started within the first 2s.
				synctest.Sleep(63 * time.Second)
				if tc.closedAtOnce {
					want(0, 2)
					return
				}
				active := int64(2)
				// Only routes already reporting when the session counted got the first increment.
				if before != nil {
					active++
				}
				want(tc.report, active)
				release()
				synctest.Wait()
				want(tc.report, active+1)
				if !tc.rebind {
					synctest.Sleep(time.Minute)
					want(0, active+1)
				}
			})
		})
	}
}

// TestCountersStop checks that a snapshot applied after the counters
// stopped starts no activity ticker, which nothing would stop.
func TestCountersStop(t *testing.T) {
	c := New(Options{Cache: fake.NewClientBuilder().WithScheme(scheme()).Build(), Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = c.Start(ctx); close(done) }()
	cancel()
	<-done
	c.Sync(nil, &routing.Snapshot{Bindings: map[types.NamespacedName]*routing.Binding{
		ref.NamespacedName: {Route: ref, ActivityInterval: time.Minute}}})
	c.mu.Lock()
	defer c.mu.Unlock()
	if rc := c.routes[ref.UID]; rc != nil && rc.stopTick != nil {
		t.Error("an activity ticker started after the counters stopped")
	}
}

// stalledCache answers no read until release is closed, like a cache that
// has not synced.
type stalledCache struct {
	client.Reader
	release chan struct{}
}

func (c stalledCache) Get(ctx context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	select {
	case <-c.release:
		return errors.New("not synced")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestSyncHoldsNoLockOnTheCache checks that a snapshot applied while the
// cache stalls does not hold the lock the data plane's hooks take.
func TestSyncHoldsNoLockOnTheCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := stalledCache{release: make(chan struct{})}
		defer close(cache.release)
		c := New(Options{Cache: cache, Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() { _ = c.Start(ctx); close(stopped) }()
		defer func() { cancel(); <-stopped }()
		go c.Sync(nil, &routing.Snapshot{Bindings: map[types.NamespacedName]*routing.Binding{
			ref.NamespacedName: {Route: ref, ActivityInterval: time.Minute}}})
		synctest.Wait()
		if !c.mu.TryLock() {
			t.Fatal("Sync holds the counters' lock while it waits for the cache")
		}
		c.mu.Unlock()
	})
}
