package activity

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
	"github.com/qumine/gateway/routing"
)

func TestGatewayHeartbeats(t *testing.T) {
	ctx := t.Context()
	api := cluster(&metav1.Duration{Duration: time.Minute})
	var r gatewayv1alpha1.MinecraftRoute
	read := func() {
		t.Helper()
		if err := api.Get(ctx, ref.NamespacedName, &r); err != nil {
			t.Fatal(err)
		}
	}
	read()
	java := gwapiv1.ParentReference{Namespace: new(gwapiv1.Namespace("java")), Name: "edge", SectionName: new(gwapiv1.SectionName("game"))}
	voice := java
	voice.SectionName = new(gwapiv1.SectionName("voice"))
	bedrock := gwapiv1.ParentReference{Namespace: new(gwapiv1.Namespace("bedrock")), Name: "edge"}
	other := gwapiv1.ParentReference{Namespace: java.Namespace, Name: "other"}
	r.Spec.ParentRefs = []gwapiv1.ParentReference{java, voice, bedrock, other}
	r.Generation = 1
	if err := api.Update(ctx, &r); err != nil {
		t.Fatal(err)
	}

	// Drive ticks and flushes separately so a spec change can race a report.
	reporter := func(served ...gwapiv1.ParentReference) *Counters {
		c := New(Options{Client: api, Cache: api, APIReader: api})
		rc := c.get(ref)
		rc.bound = true
		result := &routing.RouteResult{Generation: r.Generation}
		for _, p := range served {
			result.Parents = append(result.Parents, routing.ParentResult{Ref: p, Ports: []int32{1}})
		}
		result.Parents = append(result.Parents, routing.ParentResult{Ref: bedrock})
		rc.syncHeartbeat(result, 0)
		return c
	}
	flush := func(c *Counters) {
		rc := c.get(ref)
		c.tick(ctx, rc)
		if rc.pending() {
			c.write(ctx, rc)
		}
	}
	want := func(report int64, reports ...gatewayv1alpha1.GatewayReport) {
		t.Helper()
		a := status(t, api).Activity
		if a == nil || a.ReportSequence != report || !slices.Equal(a.GatewayReports, reports) {
			t.Fatalf("activity = %+v, want aggregate %d, reports %+v", a, report, reports)
		}
	}
	a, b := reporter(java, voice, other), reporter(bedrock)
	flush(a)
	flush(b)
	flush(reporter(java, voice, other)) // already covered by a
	flush(a)
	want(3, gatewayv1alpha1.GatewayReport{Namespace: "java", Name: "edge", ReportSequence: 3},
		gatewayv1alpha1.GatewayReport{Namespace: "bedrock", Name: "edge", ReportSequence: 2},
		gatewayv1alpha1.GatewayReport{Namespace: "java", Name: "other", ReportSequence: 3})

	// Force a conflict by keeping a stale cached copy through the first patch.
	read()
	b.opts.Cache = fake.NewClientBuilder().WithScheme(scheme()).WithObjects(r.DeepCopy()).Build()
	b.tick(ctx, b.get(ref))
	if b.get(ref).report != 1 {
		t.Fatal("expected a pending Bedrock report before removing the parent")
	}
	r.Spec.ParentRefs = r.Spec.ParentRefs[:2]
	r.Generation++
	if err := api.Update(ctx, &r); err != nil {
		t.Fatal(err)
	}
	b.write(ctx, b.get(ref))
	if got := status(t, api).Activity.ReportSequence; got != 3 {
		t.Fatalf("removed Bedrock parent advanced aggregate to %d", got)
	}
	remaining := reporter(java, voice)
	remaining.get(ref).reportBaseline = r.Status.Activity.ReportSequence
	flush(remaining)
	want(4)

	// An old incarnation's pending counts cannot reach a replacement.
	if err := api.Delete(ctx, &r); err != nil {
		t.Fatal(err)
	}
	r.UID = "new"
	r.ResourceVersion = ""
	r.Status = gatewayv1alpha1.MinecraftRouteStatus{}
	if err := api.Create(ctx, &r); err != nil {
		t.Fatal(err)
	}
	a.get(ref).activeInc++
	flush(a)
	if got := status(t, api).Activity; got != nil {
		t.Fatalf("replacement inherited activity %+v", got)
	}
}
