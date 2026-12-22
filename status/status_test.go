package status

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	dto "github.com/prometheus/client_model/go"
	coordinationv1 "k8s.io/api/coordination/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
)

func scheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(gatewayv1alpha1.AddToScheme(s))
	utilruntime.Must(gwapiv1.Install(s))
	return s
}

func TestDesiredParents(t *testing.T) {
	gwA := types.NamespacedName{Namespace: "infra", Name: "a"}
	w := &Writer{Options: routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Gateway: &gwA}}
	ref := func(gw, section string) gwapiv1.ParentReference {
		g, k, ns := gwapiv1.Group(gwapiv1.GroupName), gwapiv1.Kind("Gateway"), gwapiv1.Namespace("infra")
		p := gwapiv1.ParentReference{Group: &g, Kind: &k, Namespace: &ns, Name: gwapiv1.ObjectName(gw)}
		if section != "" {
			s := gwapiv1.SectionName(section)
			p.SectionName = &s
		}
		return p
	}
	old := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	entry := func(ctrl string, p gwapiv1.ParentReference, conds ...metav1.Condition) gatewayv1alpha1.RouteParentStatus {
		return gatewayv1alpha1.RouteParentStatus{
			ParentRef: p, ControllerName: gwapiv1.GatewayController(ctrl), Conditions: conds}
	}
	cond := func(t string, s metav1.ConditionStatus, reason string, gen int64) metav1.Condition {
		return metav1.Condition{Type: t, Status: s, Reason: reason, ObservedGeneration: gen, LastTransitionTime: old}
	}
	r := &gatewayv1alpha1.MinecraftRoute{Namespace: "t", Name: "r", Generation: 2}
	r.Status.Parents = []gatewayv1alpha1.RouteParentStatus{
		entry("example.com/other", ref("a", "java")),
		entry(gatewayv1alpha1.ControllerName, ref("b", "java")), // another deployment's Gateway
		entry(gatewayv1alpha1.ControllerName, ref("a", "gone")), // no longer in spec
		entry(gatewayv1alpha1.ControllerName, ref("a", "java"),
			cond("Accepted", metav1.ConditionTrue, "Accepted", 1),
			cond(gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionTrue, ReasonProgrammed, 1),
			cond("Unrelated", metav1.ConditionTrue, "X", 1)),
	}
	java := int32(25565)
	binds := map[int32]error{java: nil}
	res := &routing.RouteResult{Generation: 2, ResolvedRefs: routing.Condition{Status: true, Reason: "ResolvedRefs"},
		Parents: []routing.ParentResult{{Ref: ref("a", "java"), Ports: []int32{java},
			Accepted:   routing.Condition{Status: true, Reason: "Accepted"},
			Conflicted: []gwapiv1.Hostname{"x.example.com"}}}}

	got := w.desiredParents(r, res, false, binds)
	if len(got) != 3 || got[0].ControllerName != "example.com/other" || string(got[1].ParentRef.Name) != "b" {
		t.Fatalf("parents = %+v", got)
	}
	mine := got[2]
	if c := meta.FindStatusCondition(mine.Conditions, "Accepted"); c.ObservedGeneration != 2 || !c.LastTransitionTime.Equal(&old) {
		t.Errorf("Accepted = %+v (an unchanged status keeps its transition time)", c)
	}
	if c := meta.FindStatusCondition(mine.Conditions, gatewayv1alpha1.RouteConditionProgrammed); c == nil || c.ObservedGeneration != 1 {
		t.Errorf("Programmed without acknowledgement = %+v, want the generation 1 condition", c)
	}
	if c := meta.FindStatusCondition(mine.Conditions, "PartiallyInvalid"); c == nil || c.Reason != gatewayv1alpha1.RouteReasonHostnameConflict {
		t.Errorf("PartiallyInvalid = %+v", c)
	}
	if meta.FindStatusCondition(mine.Conditions, "Unrelated") != nil {
		t.Error("unmanaged condition type kept")
	}
	if len(mine.ConflictedHostnames) != 1 {
		t.Errorf("conflictedHostnames = %v", mine.ConflictedHostnames)
	}

	got = w.desiredParents(r, res, true, binds)
	if c := meta.FindStatusCondition(got[2].Conditions, gatewayv1alpha1.RouteConditionProgrammed); c.ObservedGeneration != 2 || c.Status != metav1.ConditionTrue {
		t.Errorf("Programmed with acknowledgement = %+v", c)
	}
	// Without a result (no served parent), only this deployment's entries go.
	got = w.desiredParents(r, nil, false, binds)
	if len(got) != 2 {
		t.Errorf("parents without a result = %+v", got)
	}
}

// TestDesiredParentsOfTwoDeployments checks that two Gateway deployments
// writing one route leave each other's entries where they are, so once both
// wrote, neither changes the list again.
func TestDesiredParentsOfTwoDeployments(t *testing.T) {
	ref := func(gw string) gwapiv1.ParentReference {
		return gwapiv1.ParentReference{Name: gwapiv1.ObjectName(gw)}
	}
	r := &gatewayv1alpha1.MinecraftRoute{Namespace: "t", Name: "r", Generation: 1}
	java := int32(25565)
	var writers []*Writer
	var results []*routing.RouteResult
	for _, gw := range []string{"a", "b"} {
		writers = append(writers, &Writer{Options: routing.Options{ControllerName: gatewayv1alpha1.ControllerName,
			Gateway: &types.NamespacedName{Namespace: "t", Name: gw}}})
		results = append(results, &routing.RouteResult{Generation: 1, ResolvedRefs: routing.Condition{Status: true, Reason: "ResolvedRefs"},
			Parents: []routing.ParentResult{{Ref: ref(gw), Ports: []int32{java}, Accepted: routing.Condition{Status: true, Reason: "Accepted"}}}})
	}
	names := func(ps []gatewayv1alpha1.RouteParentStatus) (out []string) {
		for _, p := range ps {
			out = append(out, string(p.ParentRef.Name))
		}
		return out
	}
	for i := range 6 {
		next := writers[i%2].desiredParents(r, results[i%2], true, map[int32]error{java: nil})
		if i >= 2 && !apiequality.Semantic.DeepEqual(next, r.Status.Parents) {
			t.Fatalf("write %d changed the parents of both deployments from %v to %v", i+1, names(r.Status.Parents), names(next))
		}
		r.Status.Parents = next
	}
	if got := names(r.Status.Parents); len(got) != 2 {
		t.Errorf("parents = %v, want one entry per deployment", got)
	}
}

// TestAcknowledged checks the Programmed acknowledgement against another
// replica's Lease (20s duration) at exact times. The writer asks each
// second, as syncRoute does; the Lease watch delivers the Lease once and
// then stalls, so only API reads show its renewals.
func TestAcknowledged(t *testing.T) {
	for _, c := range []struct {
		name      string
		watermark string // empty: no annotation
		renew     bool   // the replica renews its Lease every 5s
		// gone deletes the Lease at goneAt (zero: as the writer starts):
		// "deleted" seen, "vanished" missed by the watch, "unseen" before
		// the writer watched, "recreated" seen, then created again unseen
		// at the replica's next renewal.
		gone   string
		goneAt time.Duration
		at     time.Duration
		want   bool
	}{
		{"caught up", "100", true, "", 0, time.Second, true},
		{"a live replica lags", "99", true, "", 0, time.Second, false},
		{"a live replica without a watermark", "", true, "", 0, time.Second, false},
		{"a lagging replica renews while the watch stalls", "99", true, "", 0, time.Minute, false},
		{"a lagging replica within its duration and the margin", "99", false, "", 0, 21 * time.Second, false},
		{"a lagging replica after its duration and the margin", "99", false, "", 0, 21*time.Second + time.Millisecond, true},
		// A replica whose Pod was deleted while its node was cut off still
		// serves until its last renewal runs out, also one the writer missed.
		{"a deleted lagging replica within its duration and the margin", "99", false, "deleted", 0, 21 * time.Second, false},
		{"a deleted lagging replica after its duration and the margin", "99", false, "deleted", 0, 21*time.Second + time.Millisecond, true},
		{"a lagging replica whose deletion the watch missed", "99", false, "vanished", 0, 21 * time.Second, false},
		{"a lagging replica deleted after unseen renewals, within its duration and the margin of the deletion", "99", true, "deleted", 16 * time.Second, 37 * time.Second, false},
		{"a lagging replica deleted after unseen renewals, after its duration and the margin of the deletion", "99", true, "deleted", 16 * time.Second, 37*time.Second + time.Millisecond, true},
		{"a lagging replica that vanished after unseen renewals", "99", true, "vanished", 16 * time.Second, 37 * time.Second, false},
		{"a lagging replica that recreated its Lease", "99", true, "recreated", time.Second, time.Minute, false},
		{"a new writer within one Lease duration and the margin", "99", false, "unseen", 0, 21 * time.Second, false},
		{"a new writer after one Lease duration and the margin", "99", false, "unseen", 0, 21*time.Second + time.Millisecond, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				scope := replica.ScopeFor(nil)
				lease := &coordinationv1.Lease{
					Namespace: "qumine-system", Name: replica.LeaseName("pod-b"),
					Labels: map[string]string{replica.LabelReplicaScope: scope.Hash}, Annotations: map[string]string{},
					Spec: coordinationv1.LeaseSpec{LeaseDurationSeconds: new(int32(20))},
				}
				if c.watermark != "" {
					lease.Annotations[replica.AnnotationWatermark] = c.watermark
				}
				api := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(lease).WithGlobalResourceVersionCounter().Build()
				var seen coordinationv1.Lease
				if err := api.Get(t.Context(), client.ObjectKeyFromObject(lease), &seen); err != nil {
					t.Fatal(err)
				}
				w := &Writer{APIReader: api, LeaseNamespace: "qumine-system", Scope: scope}
				w.acks.reset()
				remove := func() {
					if err := api.Delete(t.Context(), lease); err != nil {
						t.Fatal(err)
					}
					if c.gone == "deleted" || c.gone == "recreated" {
						w.acks.leaseChanged(&seen, true)
					}
				}
				switch {
				case c.gone == "unseen":
					remove()
					w.acks.watching(20 * time.Second)
				case c.gone != "" && c.goneAt == 0:
					w.acks.leaseChanged(&seen, false)
					remove()
				default:
					w.acks.leaseChanged(&seen, false)
				}
				r := &gatewayv1alpha1.MinecraftRoute{
					Namespace: "t", Name: "r", UID: "u", Generation: 2, ResourceVersion: "100"}
				w.acks.observeRoute(r)

				var got, recreated bool
				for now := time.Duration(0); now < c.at; {
					step := min(time.Second, c.at-now)
					synctest.Sleep(step)
					now += step
					switch {
					case c.gone != "" && now == c.goneAt:
						remove()
					case c.renew && now%(5*time.Second) == 0 && (c.goneAt == 0 || now < c.goneAt || c.gone == "recreated"):
						lease.Spec.RenewTime = new(metav1.NewMicroTime(time.Now()))
						var err error
						if c.gone == "recreated" && now > c.goneAt && !recreated {
							lease.ResourceVersion, recreated = "", true
							err = api.Create(t.Context(), lease)
						} else {
							err = api.Update(t.Context(), lease)
						}
						if err != nil {
							t.Fatal(err)
						}
					}
					var err error
					if got, err = w.acknowledged(t.Context(), r); err != nil {
						t.Fatal(err)
					}
				}
				if got != c.want {
					t.Errorf("acknowledged at %v = %v, want %v", c.at, got, c.want)
				}
			})
		})
	}
}

// TestStaleLeaseList checks that a Lease list read before a Lease event the
// writer saw first does not replace that event: neither as the cached list
// nor as the Lease's last change. The other replica (20s Lease, watermark
// 99) renews once, while the writer's first list is in flight.
func TestStaleLeaseList(t *testing.T) {
	for _, c := range []struct {
		name    string
		renewal string // the watermark of the renewal
		at      time.Duration
		want    bool
	}{
		{"a renewal that catches up", "100", 2 * time.Second, true},
		{"a lagging renewal within its duration and the margin", "99", 22 * time.Second, false},
		{"a lagging renewal after its duration and the margin", "99", 22*time.Second + time.Millisecond, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				scope := replica.ScopeFor(nil)
				lease := &coordinationv1.Lease{
					Namespace: "qumine-system", Name: replica.LeaseName("pod-b"),
					Labels:      map[string]string{replica.LabelReplicaScope: scope.Hash},
					Annotations: map[string]string{replica.AnnotationWatermark: "99"},
					Spec:        coordinationv1.LeaseSpec{LeaseDurationSeconds: new(int32(20))},
				}
				base := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(lease).Build()
				w := &Writer{LeaseNamespace: "qumine-system", Scope: scope}
				lists := 0
				w.APIReader = interceptor.NewClient(base, interceptor.Funcs{
					List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if err := cl.List(ctx, list, opts...); err != nil {
							return err
						}
						if lists++; lists == 1 {
							var l coordinationv1.Lease
							if err := cl.Get(ctx, client.ObjectKeyFromObject(lease), &l); err != nil {
								return err
							}
							l.Annotations[replica.AnnotationWatermark] = c.renewal
							if err := cl.Update(ctx, &l); err != nil {
								return err
							}
							w.acks.leaseChanged(&l, false)
						}
						return nil
					}})
				var seen coordinationv1.Lease
				if err := base.Get(t.Context(), client.ObjectKeyFromObject(lease), &seen); err != nil {
					t.Fatal(err)
				}
				w.acks.reset()
				w.acks.leaseChanged(&seen, false)
				r := &gatewayv1alpha1.MinecraftRoute{
					Namespace: "t", Name: "r", UID: "u", Generation: 2, ResourceVersion: "100"}
				w.acks.observeRoute(r)

				var got bool
				for left := c.at; left > 0; {
					step := min(time.Second, left)
					synctest.Sleep(step)
					left -= step
					var err error
					if got, err = w.acknowledged(t.Context(), r); err != nil {
						t.Fatal(err)
					}
				}
				if got != c.want {
					t.Errorf("acknowledged at %v = %v, want %v", c.at, got, c.want)
				}
			})
		})
	}
}

func TestAckDurationOncePerGeneration(t *testing.T) {
	sample := func() *dto.Histogram {
		var m dto.Metric
		if err := ackDuration.Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetHistogram()
	}
	before := sample()
	synctest.Test(t, func(t *testing.T) {
		w := &Writer{APIReader: fake.NewClientBuilder().WithScheme(scheme()).Build(), Scope: replica.ScopeFor(nil)}
		w.acks.reset()
		r := &gatewayv1alpha1.MinecraftRoute{UID: "u", Generation: 1, ResourceVersion: "100"}
		w.Dataplane = dataplane.New(dataplane.Options{})
		q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[statusKey]())
		defer q.ShutDown()
		w.queue = q
		check := func(count int, age time.Duration) {
			t.Helper()
			if n, a := w.pendingAcks(); n != count || a != age {
				t.Fatalf("pending = %d, %v, want %d, %v", n, a, count, age)
			}
		}
		w.acks.observeRoute(&gatewayv1alpha1.MinecraftRoute{UID: "other-scope", Generation: 1, ResourceVersion: "99"})
		for range 2 {
			w.acks.observeRoute(r)
			synctest.Sleep(time.Second)
			second := &gatewayv1alpha1.MinecraftRoute{UID: "second", Generation: 1, ResourceVersion: "101"}
			w.acks.observeRoute(second)
			w.Dataplane.Apply(&routing.Snapshot{Routes: map[types.NamespacedName]*routing.RouteResult{
				{Name: "world"}:  {Route: routing.RouteRef{UID: r.UID}, Generation: r.Generation},
				{Name: "second"}: {Route: routing.RouteRef{UID: second.UID}, Generation: second.Generation},
			}})
			synctest.Sleep(2 * time.Second)
			check(2, 3*time.Second)
			w.acks.forgetRoute(second.UID)
			check(1, 3*time.Second)
			w.queue = nil
			check(0, 0)
			w.queue = q
			for range 2 {
				if ok, err := w.acknowledged(t.Context(), r); err != nil || !ok {
					t.Fatalf("acknowledged = %v, %v", ok, err)
				}
			}
			check(0, 0)
			r.Generation++
			r.ResourceVersion = "101"
		}
	})
	after := sample()
	if after.GetSampleCount()-before.GetSampleCount() != 2 || math.Abs(after.GetSampleSum()-before.GetSampleSum()-6) > 1e-6 {
		t.Errorf("want two 3s acknowledgements, got %v -> %v", before, after)
	}
}

// TestUnparsedResourceVersion checks that a route generation whose
// resourceVersion does not parse is never acknowledged, also after an
// earlier generation was observed.
func TestUnparsedResourceVersion(t *testing.T) {
	w := &Writer{APIReader: fake.NewClientBuilder().WithScheme(scheme()).Build(), LeaseNamespace: "qumine-system",
		Scope: replica.ScopeFor(nil)}
	w.acks.reset()
	r := &gatewayv1alpha1.MinecraftRoute{
		Namespace: "t", Name: "r", UID: "u", Generation: 1, ResourceVersion: "100"}
	w.acks.observeRoute(r)
	r.Generation, r.ResourceVersion = 2, "not-a-number"
	if ack, err := w.acknowledged(t.Context(), r); err != nil || ack {
		t.Errorf("acknowledged = %v, %v; want false", ack, err)
	}
}

// TestStatusPatchKeepsSnapshot checks that a status write never decodes the
// server's answer into snapshot memory, which the watcher reads
// concurrently and which must not change after Build.
func TestStatusPatchKeepsSnapshot(t *testing.T) {
	key := types.NamespacedName{Namespace: "infra", Name: "a"}
	class := gwapiv1.GatewayClass{Name: "c",
		Spec: gwapiv1.GatewayClassSpec{ControllerName: gatewayv1alpha1.ControllerName}}
	gw := gwapiv1.Gateway{Namespace: key.Namespace, Name: key.Name,
		Spec: gwapiv1.GatewaySpec{GatewayClassName: "c", Listeners: []gwapiv1.Listener{
			{Name: "java", Port: 25565, Protocol: gatewayv1alpha1.ListenerProtocol}}}}
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName}
	snap := routing.Build(opts, routing.Input{Classes: []gwapiv1.GatewayClass{class}, Gateways: []gwapiv1.Gateway{gw}})
	dp := dataplane.New(dataplane.Options{Log: slog.New(slog.DiscardHandler)})
	dp.Apply(snap)
	dp.SetServing(time.Now().Add(time.Hour))

	base := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(&gw).WithStatusSubresource(&gw).Build()
	c := interceptor.NewClient(base, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			answer := obj.DeepCopyObject().(*gwapiv1.Gateway)
			if err := c.SubResource(sub).Patch(ctx, answer, patch, opts...); err != nil {
				return err
			}
			// The REST client decodes the answer into obj without clearing
			// it, through its pointers and slice elements. An answer that
			// differs makes such a write visible.
			answer.Status.Listeners[0].SupportedKinds[0].Kind = "Rewritten"
			data, err := json.Marshal(answer)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, obj)
		},
	})
	w := &Writer{Client: c, Cache: readCache{Reader: base}, Options: opts, Dataplane: dp, Log: slog.New(slog.DiscardHandler)}
	if _, err := w.syncGateway(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if k := snap.Gateways[key].Listeners[0].SupportedKinds[0]; k.Kind != "MinecraftRoute" {
		t.Errorf("snapshot supportedKinds = %+v after a status write", k)
	}
}

// TestClassAcceptedWhenItsGatewayAppears checks that a writer serving one
// Gateway accepts a GatewayClass created before that Gateway.
func TestClassAcceptedWhenItsGatewayAppears(t *testing.T) {
	key := types.NamespacedName{Namespace: "infra", Name: "a"}
	class := gwapiv1.GatewayClass{Name: "c",
		Spec: gwapiv1.GatewayClassSpec{ControllerName: gatewayv1alpha1.ControllerName}}
	gw := gwapiv1.Gateway{Namespace: key.Namespace, Name: key.Name,
		Spec: gwapiv1.GatewaySpec{GatewayClassName: "c", Listeners: []gwapiv1.Listener{
			{Name: "java", Port: 25565, Protocol: gatewayv1alpha1.ListenerProtocol}}}}
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Gateway: &key}
	c := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(&class, &gw).WithStatusSubresource(&class, &gw).Build()
	dp := dataplane.New(dataplane.Options{Log: slog.New(slog.DiscardHandler)})
	w := &Writer{Client: c, Cache: readCache{Reader: c}, Options: opts, Dataplane: dp, Log: slog.New(slog.DiscardHandler)}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[statusKey]())
	defer q.ShutDown()
	w.queue, w.pending = q, map[types.NamespacedName]bool{}
	apply := func(in routing.Input) {
		next := routing.Build(opts, in)
		w.SnapshotApplied(dp.Apply(next), next)
		for q.Len() > 0 {
			w.next(t.Context(), q)
		}
	}

	apply(routing.Input{Classes: []gwapiv1.GatewayClass{class}})
	apply(routing.Input{Classes: []gwapiv1.GatewayClass{class}, Gateways: []gwapiv1.Gateway{gw}})
	var got gwapiv1.GatewayClass
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(&class), &got); err != nil {
		t.Fatal(err)
	}
	if !meta.IsStatusConditionTrue(got.Status.Conditions, string(gwapiv1.GatewayClassConditionStatusAccepted)) {
		t.Errorf("GatewayClass conditions = %+v, want Accepted", got.Status.Conditions)
	}
}

// TestStatusLeavesReplacedObjects checks that the writer does not patch a
// Gateway or GatewayClass replaced by one of another controller while its
// snapshot still shows the old one.
func TestStatusLeavesReplacedObjects(t *testing.T) {
	key := types.NamespacedName{Namespace: "infra", Name: "a"}
	class := func(controller gwapiv1.GatewayController) *gwapiv1.GatewayClass {
		return &gwapiv1.GatewayClass{Name: "c", Generation: 1,
			Spec: gwapiv1.GatewayClassSpec{ControllerName: controller}}
	}
	gateway := func(uid types.UID, class gwapiv1.ObjectName) *gwapiv1.Gateway {
		return &gwapiv1.Gateway{Namespace: key.Namespace, Name: key.Name, UID: uid, Generation: 1,
			Spec: gwapiv1.GatewaySpec{GatewayClassName: class, Listeners: []gwapiv1.Listener{
				{Name: "java", Port: 25565, Protocol: gatewayv1alpha1.ListenerProtocol}}}}
	}
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName}
	for _, c := range []struct {
		name        string
		class       *gwapiv1.GatewayClass
		gateway     *gwapiv1.Gateway
		classIsOurs bool
	}{
		{"the Gateway is recreated for another class", class(gatewayv1alpha1.ControllerName), gateway("new", "other"), true},
		{"the class is recreated for another controller", class("example.com/other"), gateway("old", "c"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dp := dataplane.New(dataplane.Options{Log: slog.New(slog.DiscardHandler)})
			dp.Apply(routing.Build(opts, routing.Input{
				Classes: []gwapiv1.GatewayClass{*class(gatewayv1alpha1.ControllerName)}, Gateways: []gwapiv1.Gateway{*gateway("old", "c")}}))
			dp.SetServing(time.Now().Add(time.Hour))
			api := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(c.class, c.gateway).
				WithStatusSubresource(c.class, c.gateway).Build()
			w := &Writer{Client: api, Cache: readCache{Reader: api}, Options: opts, Dataplane: dp, Log: slog.New(slog.DiscardHandler)}
			if _, err := w.syncGateway(t.Context(), key); err != nil {
				t.Fatal(err)
			}
			if err := w.syncClass(t.Context(), "c"); err != nil {
				t.Fatal(err)
			}
			var gw gwapiv1.Gateway
			var gc gwapiv1.GatewayClass
			if err := api.Get(t.Context(), key, &gw); err != nil {
				t.Fatal(err)
			}
			if err := api.Get(t.Context(), types.NamespacedName{Name: "c"}, &gc); err != nil {
				t.Fatal(err)
			}
			if len(gw.Status.Conditions) != 0 {
				t.Errorf("Gateway conditions = %+v, want none", gw.Status.Conditions)
			}
			if !c.classIsOurs && len(gc.Status.Conditions) != 0 {
				t.Errorf("GatewayClass conditions = %+v, want none", gc.Status.Conditions)
			}
		})
	}
}

// readCache serves a cache's reads from a client; nothing else is used.
type readCache struct {
	cache.Cache
	client.Reader
}

func (c readCache) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.Reader.Get(ctx, key, obj, opts...)
}

func (c readCache) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return c.Reader.List(ctx, list, opts...)
}

// TestElectorRestartsLead checks that a status writer that fails to start
// does not keep the election: the term ends, the Lease is released and the
// replica campaigns again; without election, Lead is retried.
func TestElectorRestartsLead(t *testing.T) {
	klog.SetSlogLogger(slog.New(slog.DiscardHandler)) // client-go's leader election logs through klog
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("disabled=%v", disabled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				e := &Elector{Leases: k8sfake.NewClientset().CoordinationV1(), Namespace: "qumine-system", Name: "qumine-gateway-x",
					Identity: "pod-a", LeaseDuration: 15 * time.Second, RenewDeadline: 10 * time.Second,
					RetryPeriod: 2 * time.Second, Disabled: disabled, Log: slog.New(slog.DiscardHandler),
					Lead: func(ctx context.Context) {
						if calls.Add(1) > 1 {
							<-ctx.Done()
						}
					}}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { _ = e.Start(ctx); close(done) }()
				synctest.Sleep(time.Minute)
				if n := calls.Load(); n != 2 {
					t.Errorf("Lead ran %d times, want 2 (a second term after the first returned)", n)
				}
				cancel()
				<-done
			})
		})
	}
}

// TestElectorReleasesAfterTheWriter checks that the election Lease is
// released only once the status writer returned, so a peer that takes it
// over never writes beside it: after a failed renewal and at shutdown.
func TestElectorReleasesAfterTheWriter(t *testing.T) {
	klog.SetSlogLogger(slog.New(slog.DiscardHandler))
	for _, c := range []struct {
		name string
		end  func(failRenewals *atomic.Bool, shutdown context.CancelFunc)
	}{
		{"a renewal fails", func(f *atomic.Bool, _ context.CancelFunc) { f.Store(true) }},
		{"shutdown", func(_ *atomic.Bool, shutdown context.CancelFunc) { shutdown() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var writing, failRenewals, releasedWhileWriting atomic.Bool
				cs := k8sfake.NewClientset()
				cs.PrependReactor("update", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
					l := a.(k8stesting.UpdateAction).GetObject().(*coordinationv1.Lease)
					switch {
					case l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity == "":
						releasedWhileWriting.Store(releasedWhileWriting.Load() || writing.Load())
					case failRenewals.Load():
						return true, nil, errors.New("the API server timed out")
					}
					return false, nil, nil
				})
				lastWrite := make(chan struct{})
				e := &Elector{Leases: cs.CoordinationV1(), Namespace: "qumine-system", Name: "qumine-gateway-x",
					Identity: "pod-a", LeaseDuration: 15 * time.Second, RenewDeadline: 10 * time.Second,
					RetryPeriod: 2 * time.Second, Log: slog.New(slog.DiscardHandler),
					Lead: func(ctx context.Context) {
						writing.Store(true)
						defer writing.Store(false)
						<-ctx.Done()
						<-lastWrite
					}}
				ctx, shutdown := context.WithCancel(t.Context())
				defer shutdown()
				done := make(chan struct{})
				go func() { _ = e.Start(ctx); close(done) }()
				synctest.Wait()
				if !writing.Load() {
					t.Fatal("not leading")
				}
				c.end(&failRenewals, shutdown)
				synctest.Sleep(time.Minute)
				if releasedWhileWriting.Load() {
					t.Error("the Lease was released while the writer still ran")
				}
				close(lastWrite)
				synctest.Wait()
				l, err := cs.CoordinationV1().Leases("qumine-system").Get(t.Context(), "qumine-gateway-x", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if h := l.Spec.HolderIdentity; h != nil && *h != "" {
					t.Errorf("the Lease is held by %q after the writer returned, want it released", *h)
				}
				shutdown()
				<-done
			})
		})
	}
}

// TestLeadershipEndsWithLead checks that a term ends after its Lead
// returned, and starts none once it ended: client-go may start
// OnStartedLeading after Run returned.
func TestLeadershipEndsWithLead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ran atomic.Int32
		late := &leadership{lead: func(context.Context) { ran.Add(1) }, end: func() {}, done: make(chan struct{})}
		if late.close() {
			t.Error("close reported a Lead that never started")
		}
		late.run(t.Context())
		if ran.Load() != 0 {
			t.Error("Lead ran after its term ended")
		}

		release := make(chan struct{})
		l := &leadership{lead: func(context.Context) { <-release }, end: func() {}, done: make(chan struct{})}
		go l.run(t.Context())
		synctest.Wait()
		closed := make(chan bool)
		go func() { closed <- l.close() }()
		synctest.Wait()
		select {
		case <-closed:
			t.Fatal("the term ended while Lead ran")
		default:
		}
		close(release)
		if !<-closed {
			t.Error("close did not report the Lead that ran")
		}
	})
}

// TestProgrammedNeedsAnOpenSocket: a parent is Programmed only while a
// socket that serves it is open. A port another process holds gives False
// at the route's generation (also before the first bind and through a
// serving lapse); the route is written again once the socket opens.
func TestProgrammedNeedsAnOpenSocket(t *testing.T) {
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	port := gwapiv1.PortNumber(blocker.Addr().(*net.TCPAddr).Port)

	class := gwapiv1.GatewayClass{Name: "c",
		Spec: gwapiv1.GatewayClassSpec{ControllerName: gatewayv1alpha1.ControllerName}}
	gw := gwapiv1.Gateway{Namespace: "infra", Name: "a",
		Spec: gwapiv1.GatewaySpec{GatewayClassName: "c", Listeners: []gwapiv1.Listener{{Name: "java", Port: port,
			Protocol: gatewayv1alpha1.ListenerProtocol, AllowedRoutes: &gwapiv1.AllowedRoutes{
				Namespaces: &gwapiv1.RouteNamespaces{From: new(gwapiv1.NamespacesFromAll)}}}}}}
	ns := gwapiv1.Namespace("infra")
	route := gatewayv1alpha1.MinecraftRoute{Namespace: "t", Name: "r", UID: "u", Generation: 1,
		Spec: gatewayv1alpha1.MinecraftRouteSpec{
			ParentRefs: []gwapiv1.ParentReference{{Namespace: &ns, Name: "a"}},
			Hostnames:  []gwapiv1.Hostname{"play.example.com"},
			BackendRef: gatewayv1alpha1.BackendRef{Name: "srv", Port: 25565}}}
	api := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(&class, &gw, &route).
		WithStatusSubresource(&class, &gw, &route).Build()
	if err := api.Get(t.Context(), client.ObjectKeyFromObject(&route), &route); err != nil {
		t.Fatal(err)
	}
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName}

	dp := dataplane.New(dataplane.Options{BindAddress: "127.0.0.1", Log: slog.New(slog.DiscardHandler)})
	w := &Writer{Client: api, Cache: readCache{Reader: api}, APIReader: api, Options: opts, Dataplane: dp,
		LeaseNamespace: "qumine-system", Scope: replica.ScopeFor(nil), Log: slog.New(slog.DiscardHandler)}
	w.acks.reset()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[statusKey]())
	defer q.ShutDown()
	w.queue, w.pending = q, map[types.NamespacedName]bool{}
	sockets := make(chan struct{}, 1)
	go func() {
		binds := dp.Binds()
		for {
			select {
			case <-t.Context().Done():
				return
			case <-dp.Changed():
				next := dp.Binds()
				w.socketsChanged(q, binds, next)
				binds = next
				sockets <- struct{}{}
			}
		}
	}()
	programmed := func() *metav1.Condition {
		t.Helper()
		for q.Len() > 0 {
			w.next(t.Context(), q)
		}
		var got gatewayv1alpha1.MinecraftRoute
		if err := api.Get(t.Context(), client.ObjectKeyFromObject(&route), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Status.Parents) != 1 {
			t.Fatalf("parents = %+v", got.Status.Parents)
		}
		return meta.FindStatusCondition(got.Status.Parents[0].Conditions, gatewayv1alpha1.RouteConditionProgrammed)
	}

	notProgrammed := func(when string) {
		t.Helper()
		if c := programmed(); c == nil || c.Status != metav1.ConditionFalse || c.Reason != ReasonNotProgrammed || c.ObservedGeneration != 1 {
			t.Errorf("Programmed %s = %+v, want False (NotProgrammed) at generation 1", when, c)
		}
	}

	next := routing.Build(opts, routing.Input{Classes: []gwapiv1.GatewayClass{class}, Gateways: []gwapiv1.Gateway{gw},
		Routes: []gatewayv1alpha1.MinecraftRoute{route}})
	w.SnapshotApplied(dp.Apply(next), next)
	notProgrammed("before this replica served")
	deadline := time.Now().Add(time.Hour)
	dp.SetServing(deadline)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = dp.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	<-sockets // the bind failed
	notProgrammed("while the port is taken")

	dp.SetServing(time.Time{})
	<-sockets
	notProgrammed("after this replica stopped serving with the port taken")

	blocker.Close()
	dp.SetServing(deadline) // opens the socket now instead of at the next retry
	<-sockets
	if c := programmed(); c == nil || c.Status != metav1.ConditionTrue || c.ObservedGeneration != 1 {
		t.Errorf("Programmed once the socket opened = %+v, want True at generation 1", c)
	}

	// A replica that stops serving, as on shutdown, closes its sockets
	// without saying anything about the other replicas.
	dp.SetServing(time.Time{})
	<-sockets
	if c := programmed(); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("Programmed after this replica stopped serving = %+v, want True", c)
	}

	// The last bind result counts also when it came between two terms of
	// the writer: another process took the port, and the bind failed.
	if blocker, err = net.Listen("tcp", blocker.Addr().String()); err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	dp.SetServing(deadline)
	<-sockets
	dp.SetServing(time.Time{})
	<-sockets
	q.Add(statusKey{kindRoute, client.ObjectKeyFromObject(&route)}) // as the informers do as a term starts
	notProgrammed("in a term that started after the bind failed and this replica stopped serving")
}

// freePort returns a loopback port nothing listens on.
func freePort(t *testing.T) gwapiv1.PortNumber {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return gwapiv1.PortNumber(ln.Addr().(*net.TCPAddr).Port)
}

// servingWriter returns a writer to api whose data plane serves on
// loopback until the test ends, as the only replica, and a function that
// builds and applies the next snapshot and writes the status it changed.
// The first apply returns once the sockets opened.
func servingWriter(t *testing.T, api client.Client) (*dataplane.Dataplane, func(routing.Input)) {
	opts := routing.Options{ControllerName: gatewayv1alpha1.ControllerName}
	dp := dataplane.New(dataplane.Options{BindAddress: "127.0.0.1", Log: slog.New(slog.DiscardHandler)})
	w := &Writer{Client: api, Cache: readCache{Reader: api}, APIReader: api, Options: opts, Dataplane: dp,
		LeaseNamespace: "qumine-system", Scope: replica.ScopeFor(nil), Log: slog.New(slog.DiscardHandler)}
	w.acks.reset()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[statusKey]())
	t.Cleanup(q.ShutDown)
	w.queue, w.pending = q, map[types.NamespacedName]bool{}
	var done chan struct{}
	ctx := t.Context()
	t.Cleanup(func() {
		if done != nil {
			<-done
		}
	})
	return dp, func(in routing.Input) {
		t.Helper()
		next := routing.Build(opts, in)
		w.SnapshotApplied(dp.Apply(next), next)
		if done == nil {
			done = make(chan struct{})
			dp.SetServing(time.Now().Add(time.Hour))
			go func() { _ = dp.Run(ctx); close(done) }()
			<-dp.Changed()
		}
		for q.Len() > 0 {
			w.next(t.Context(), q)
		}
	}
}

func expectCondition(t *testing.T, what string, cs []metav1.Condition, typ string, want metav1.ConditionStatus, reason string) {
	t.Helper()
	c := meta.FindStatusCondition(cs, typ)
	switch {
	case c == nil:
		t.Errorf("%s: no %s condition in %+v", what, typ, cs)
	case c.Status != want || c.Reason != reason:
		t.Errorf("%s: %s = %s/%s (%s), want %s/%s", what, typ, c.Status, c.Reason, c.Message, want, reason)
	case c.ObservedGeneration != 1:
		t.Errorf("%s: %s observedGeneration = %d, want 1", what, typ, c.ObservedGeneration)
	}
}

func ourClass() *gwapiv1.GatewayClass {
	return &gwapiv1.GatewayClass{Name: "c", Generation: 1,
		Spec: gwapiv1.GatewayClassSpec{ControllerName: gatewayv1alpha1.ControllerName}}
}

// TestConditionsAndConflicts follows the status of routes that share a
// hostname or do not attach: the oldest route serves the hostname, a newer
// one keeps its other hostname as PartiallyInvalid, one left without
// hostnames is not accepted, and the next oldest takes the hostname once
// the oldest is deleted.
func TestConditionsAndConflicts(t *testing.T) {
	port := freePort(t)
	class := ourClass()
	fromSelector := gwapiv1.NamespacesFromSelector
	gw := &gwapiv1.Gateway{Namespace: "infra", Name: "a", UID: "gw", Generation: 1,
		Spec: gwapiv1.GatewaySpec{GatewayClassName: "c", Listeners: []gwapiv1.Listener{{Name: "java", Port: port,
			Protocol: gatewayv1alpha1.ListenerProtocol, AllowedRoutes: &gwapiv1.AllowedRoutes{Namespaces: &gwapiv1.RouteNamespaces{
				From: &fromSelector, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"qumine.io/minecraft": "true"}}}}}}}}
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	route := func(ns, name string, age time.Duration, section string, hostnames ...gwapiv1.Hostname) *gatewayv1alpha1.MinecraftRoute {
		infra, s := gwapiv1.Namespace("infra"), gwapiv1.SectionName(section)
		return &gatewayv1alpha1.MinecraftRoute{
			Namespace: ns, Name: name, UID: types.UID(name), Generation: 1,
			CreationTimestamp: metav1.NewTime(created.Add(age)),
			Spec: gatewayv1alpha1.MinecraftRouteSpec{
				ParentRefs: []gwapiv1.ParentReference{{Namespace: &infra, Name: "a", SectionName: &s}},
				Hostnames:  hostnames, BackendRef: gatewayv1alpha1.BackendRef{Name: name, Port: 25565}}}
	}
	const shared = "shared.example.com"
	older := route("games", "older", 0, "java", shared)
	newer := route("games", "newer", time.Second, "java", shared, "own.example.com")
	newest := route("games", "newest", 2*time.Second, "java", shared)
	outsider := route("outsider", "outsider", 0, "java", "out.example.com")
	noSection := route("games", "nosection", 0, "nope", "ns.example.com")
	objs := []client.Object{class, gw, older, newer, newest, outsider, noSection}
	api := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(objs...).WithStatusSubresource(objs...).Build()
	input := func() routing.Input {
		t.Helper()
		var routes gatewayv1alpha1.MinecraftRouteList
		if err := api.List(t.Context(), &routes); err != nil {
			t.Fatal(err)
		}
		return routing.Input{Classes: []gwapiv1.GatewayClass{*class}, Gateways: []gwapiv1.Gateway{*gw}, Routes: routes.Items,
			NamespaceLabels: map[string]map[string]string{"infra": {}, "games": {"qumine.io/minecraft": "true"}, "outsider": {}}}
	}
	parent := func(r *gatewayv1alpha1.MinecraftRoute, section string) gatewayv1alpha1.RouteParentStatus {
		t.Helper()
		var got gatewayv1alpha1.MinecraftRoute
		if err := api.Get(t.Context(), client.ObjectKeyFromObject(r), &got); err != nil {
			t.Fatal(err)
		}
		for _, p := range got.Status.Parents {
			if string(p.ControllerName) == gatewayv1alpha1.ControllerName && p.ParentRef.SectionName != nil &&
				string(*p.ParentRef.SectionName) == section {
				return p
			}
		}
		t.Fatalf("%s: no parent status for section %s in %+v", r.Name, section, got.Status.Parents)
		return gatewayv1alpha1.RouteParentStatus{}
	}
	dp, apply := servingWriter(t, api)
	apply(input())

	// Without a Service the route is accepted and answers as unavailable.
	p := parent(older, "java")
	expectCondition(t, "older", p.Conditions, string(gwapiv1.RouteConditionAccepted), metav1.ConditionTrue, "Accepted")
	expectCondition(t, "older", p.Conditions, gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionTrue, ReasonProgrammed)
	expectCondition(t, "older", p.Conditions, string(gwapiv1.RouteConditionResolvedRefs), metav1.ConditionFalse, "BackendNotFound")

	p = parent(newer, "java")
	if !slices.Equal(p.ConflictedHostnames, []gwapiv1.Hostname{shared}) {
		t.Errorf("newer conflictedHostnames = %v", p.ConflictedHostnames)
	}
	expectCondition(t, "newer", p.Conditions, string(gwapiv1.RouteConditionAccepted), metav1.ConditionTrue, "Accepted")
	expectCondition(t, "newer", p.Conditions, string(gwapiv1.RouteConditionPartiallyInvalid), metav1.ConditionTrue,
		gatewayv1alpha1.RouteReasonHostnameConflict)
	expectCondition(t, "newer", p.Conditions, gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionTrue, ReasonProgrammed)

	p = parent(newest, "java")
	expectCondition(t, "newest", p.Conditions, string(gwapiv1.RouteConditionAccepted), metav1.ConditionFalse,
		gatewayv1alpha1.RouteReasonHostnameConflict)
	expectCondition(t, "newest", p.Conditions, gatewayv1alpha1.RouteConditionProgrammed, metav1.ConditionFalse, ReasonNotProgrammed)

	expectCondition(t, "outsider", parent(outsider, "java").Conditions, string(gwapiv1.RouteConditionAccepted),
		metav1.ConditionFalse, "NotAllowedByListeners")
	expectCondition(t, "nosection", parent(noSection, "nope").Conditions, string(gwapiv1.RouteConditionAccepted),
		metav1.ConditionFalse, "NoMatchingParent")

	// The data plane agrees: the shared hostname goes to the oldest route.
	if b := dp.Snapshot().Lookup(port, shared); b == nil || b.Route.Name != older.Name {
		t.Errorf("the shared hostname routes to %+v, want the older route", b)
	}

	if b := dp.Snapshot().Lookup(port, "own.example.com"); b == nil || b.Route.Name != newer.Name {
		t.Errorf("the uncontested hostname routes to %+v, want the newer route", b)
	}

	// When the older route goes away, the next oldest takes the hostname.
	if err := api.Delete(t.Context(), older); err != nil {
		t.Fatal(err)
	}
	apply(input())
	if p := parent(newer, "java"); len(p.ConflictedHostnames) != 0 ||
		meta.FindStatusCondition(p.Conditions, string(gwapiv1.RouteConditionPartiallyInvalid)) != nil {
		t.Errorf("newer after the older route was deleted = %+v", p)
	}
	expectCondition(t, "newest after the older route was deleted", parent(newest, "java").Conditions,
		string(gwapiv1.RouteConditionAccepted), metav1.ConditionFalse, gatewayv1alpha1.RouteReasonHostnameConflict)
}

// TestInvalidListener checks listener status for an unsupported protocol
// and for two listeners sharing a port.
func TestInvalidListener(t *testing.T) {
	javaPort, bedrockPort := freePort(t), freePort(t)
	class := ourClass()
	all := gwapiv1.NamespacesFromAll
	allowed := &gwapiv1.AllowedRoutes{Namespaces: &gwapiv1.RouteNamespaces{From: &all}}
	org := gwapiv1.Hostname("*.example.org")
	gw := &gwapiv1.Gateway{Namespace: "infra", Name: "a", UID: "gw", Generation: 1,
		Spec: gwapiv1.GatewaySpec{GatewayClassName: "c", Listeners: []gwapiv1.Listener{
			{Name: "java", Port: javaPort, Protocol: gatewayv1alpha1.ListenerProtocol, AllowedRoutes: allowed},
			{Name: "bedrock", Port: bedrockPort, Protocol: "example.com/Bedrock"},
			// Shares the java listener's socket, with its own hostname.
			{Name: "shared", Port: javaPort, Protocol: gatewayv1alpha1.ListenerProtocol, Hostname: &org, AllowedRoutes: allowed},
		}}}
	api := fake.NewClientBuilder().WithScheme(scheme()).WithObjects(class, gw).WithStatusSubresource(class, gw).Build()
	dp, apply := servingWriter(t, api)
	apply(routing.Input{Classes: []gwapiv1.GatewayClass{*class}, Gateways: []gwapiv1.Gateway{*gw}})

	var got gwapiv1.Gateway
	if err := api.Get(t.Context(), client.ObjectKeyFromObject(gw), &got); err != nil {
		t.Fatal(err)
	}
	expectCondition(t, "gateway", got.Status.Conditions, string(gwapiv1.GatewayConditionAccepted), metav1.ConditionTrue,
		string(gwapiv1.GatewayReasonListenersNotValid))
	ls := map[gwapiv1.SectionName]gwapiv1.ListenerStatus{}
	for _, l := range got.Status.Listeners {
		ls[l.Name] = l
	}
	expectCondition(t, "bedrock", ls["bedrock"].Conditions, string(gwapiv1.ListenerConditionAccepted), metav1.ConditionFalse,
		string(gwapiv1.ListenerReasonUnsupportedProtocol))
	if len(ls["bedrock"].SupportedKinds) != 0 {
		t.Errorf("supportedKinds of an unsupported protocol = %v", ls["bedrock"].SupportedKinds)
	}
	expectCondition(t, "bedrock", ls["bedrock"].Conditions, string(gwapiv1.ListenerConditionProgrammed), metav1.ConditionFalse,
		string(gwapiv1.ListenerReasonInvalid))
	for _, name := range []gwapiv1.SectionName{"shared", "java"} {
		expectCondition(t, string(name), ls[name].Conditions, string(gwapiv1.ListenerConditionConflicted), metav1.ConditionFalse,
			string(gwapiv1.ListenerReasonNoConflicts))
		expectCondition(t, string(name), ls[name].Conditions, string(gwapiv1.ListenerConditionProgrammed), metav1.ConditionTrue,
			string(gwapiv1.ListenerReasonProgrammed))
	}
	if _, ok := dp.Binds()[bedrockPort]; ok {
		t.Error("bind attempted for an unsupported protocol")
	}
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(bedrockPort))), time.Second); err == nil {
		_ = c.Close()
		t.Error("socket opened for an unsupported protocol")
	}
}
