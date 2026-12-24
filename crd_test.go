package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

// The tests in this file check that the schemas, defaults and CEL rules of
// the generated CRDs behave as documented. A CEL rule that does not compile
// or exceeds the cost budget fails the suite's CRD installation.

// validRoute names Gateways that do not exist: the replicas this suite runs
// would otherwise write the status of its routes while a test changes it.
var validRoute = `
apiVersion: gateway.qumine.io/v1alpha1
kind: MinecraftRoute
metadata:
  name: srv-valid
  namespace: games
spec:
  parentRefs:
  - name: unserved
    namespace: qumine-system
    sectionName: java
  - name: unserved-eu
    namespace: qumine-system
  hostnames: [acme.play.example.com, "*.acme.example"]
  backendRef:
    name: srv-valid
    port: 25565
  unavailable:
    motd: "§7Sleeping\n§8Join to wake me up"
    disconnectMessage: "Starting the server.\nTry again in about 30 seconds."
    wakeOnJoin: true
    bedrockJoinWaitTimeout: 30s
    bedrockWakePolicy: OnJoin
    holdTimeout: 5m0s
  drain: true
  bedrockPort: 19132
  voiceChatPort: 24455
  activityReportInterval: 1m
`

func TestMinecraftRoute(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	u := mustCreate(t, object(t, validRoute))
	var r gatewayv1alpha1.MinecraftRoute
	get(t, u, &r)
	if r.Spec.ProxyProtocol != gatewayv1alpha1.ProxyProtocolNone {
		t.Errorf("proxyProtocol default = %q, want None", r.Spec.ProxyProtocol)
	}

	if r.Spec.VoiceChatPort != 24455 {
		t.Fatal("voice port missing")
	}
	if r.Spec.BedrockPort == nil || *r.Spec.BedrockPort != 19132 {
		t.Errorf("bedrockPort = %v", r.Spec.BedrockPort)
	}
	for i, port := range []int64{0, 65536} {
		expectRejected(t, variant(t, validRoute, fmt.Sprintf("route-bedrock-invalid-%d", i), func(o map[string]any) {
			set(o, port, "spec", "bedrockPort")
		}), "spec.bedrockPort: Invalid value")
	}

	cases := []struct {
		name string
		f    func(obj map[string]any)
		want string
	}{
		{"parentRef to a Service", func(o map[string]any) {
			set(o, []any{map[string]any{"name": "srv", "group": "", "kind": "Service"}}, "spec", "parentRefs")
		}, "parentRefs must reference Gateways"},
		{"duplicate parentRefs", func(o map[string]any) {
			ref := map[string]any{"name": "unserved", "namespace": "qumine-system", "sectionName": "java"}
			set(o, []any{ref, ref}, "spec", "parentRefs")
		}, "parentRefs must be unique"},
		{"parentRef without namespace", func(o map[string]any) {
			set(o, []any{map[string]any{"name": "unserved"}}, "spec", "parentRefs")
		}, "parentRefs must set namespace"},
		{"whole Gateway and one of its listeners", func(o map[string]any) {
			set(o, []any{
				map[string]any{"name": "unserved", "namespace": "qumine-system"},
				map[string]any{"name": "unserved", "namespace": "qumine-system", "sectionName": "java"},
			}, "spec", "parentRefs")
		}, "several parentRefs to the same Gateway must each set sectionName"},
		{"listener selected by port", func(o map[string]any) {
			set(o, []any{
				map[string]any{"name": "unserved", "namespace": "qumine-system", "sectionName": "java"},
				map[string]any{"name": "unserved", "namespace": "qumine-system", "port": int64(25565)},
			}, "spec", "parentRefs")
		}, "parentRefs must select listeners by sectionName, not port"},
		{"wildcard IP address", func(o map[string]any) { set(o, []any{"*.0.113.7"}, "spec", "hostnames") }, "hostnames must be DNS names, not IP addresses"},
		{"activity reported too often", func(o map[string]any) { set(o, "5s", "spec", "activityReportInterval") }, "activityReportInterval must be between 30s and 1h"},
		{"hold longer than 10m", func(o map[string]any) { set(o, "15m", "spec", "unavailable", "holdTimeout") }, "holdTimeout must be positive and at most 10m"},
		{"negative slots", func(o map[string]any) { set(o, int64(-1), "spec", "unavailable", "javaMaxPlayers") }, "spec.unavailable.javaMaxPlayers"},
		{"remote icon", func(o map[string]any) { set(o, "https://example.com/icon.png", "spec", "unavailable", "javaIcon") }, "spec.unavailable.javaIcon"},
		{"partial version", func(o map[string]any) { set(o, "26.60", "spec", "unavailable", "bedrockVersion") }, "set bedrockVersion and bedrockProtocol together"},
		{"long Bedrock wait", func(o map[string]any) { set(o, "31s", "spec", "unavailable", "bedrockJoinWaitTimeout") }, "bedrockJoinWaitTimeout must be positive and at most 30s"},
		{"unknown Bedrock policy", func(o map[string]any) { set(o, "Always", "spec", "unavailable", "bedrockWakePolicy") }, "spec.unavailable.bedrockWakePolicy"},
		{"zero hold", func(o map[string]any) { set(o, "0s", "spec", "unavailable", "holdTimeout") }, "holdTimeout must be positive and at most 10m"},
		{"disconnect message with escape character", func(o map[string]any) {
			set(o, "bye\x1b[2J", "spec", "unavailable", "disconnectMessage")
		}, "must not contain control characters other than newlines"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectRejected(t, variant(t, validRoute, fmt.Sprintf("route-invalid-%02d", i), tc.f), tc.want)
		})
	}
}

func TestMinecraftRouteStatus(t *testing.T) {
	needEnvtest(t)
	t.Parallel()
	v := mustCreate(t, variant(t, validRoute, "route-status", nil))

	// A stored zero must allow updates from typed clients that omit it.
	if err := mutateStatus(t, v, func(o map[string]any) {
		set(o, map[string]any{"wakeRequests": int64(0)}, "status")
	}); err != nil {
		t.Fatalf("writing a zero counter: %v", err)
	}
	var r gatewayv1alpha1.MinecraftRoute
	get(t, v, &r)
	r.Status.Activity = &gatewayv1alpha1.RouteActivity{ReportSequence: 1}
	if err := k8s.Status().Update(t.Context(), &r); err != nil {
		t.Fatalf("a typed status update after a stored zero must succeed: %v", err)
	}

	// A gateway can record a wake request before it has written parents.
	if err := mutateStatus(t, v, func(o map[string]any) {
		set(o, map[string]any{"wakeRequests": int64(1)}, "status")
	}); err != nil {
		t.Fatalf("writing wakeRequests without parents: %v", err)
	}
	if err := mutateStatus(t, v, func(o map[string]any) {
		set(o, map[string]any{
			"wakeRequests": int64(2),
			"activity":     map[string]any{"reportSequence": int64(40), "activeSequence": int64(12)},
			"parents": []any{map[string]any{
				"parentRef":           map[string]any{"name": "unserved", "namespace": "qumine-system", "sectionName": "java"},
				"controllerName":      gatewayv1alpha1.ControllerName,
				"conflictedHostnames": []any{"*.acme.example"},
				"conditions": []any{
					map[string]any{"type": "Accepted", "status": "True", "reason": "Accepted", "message": "", "lastTransitionTime": "2026-12-04T10:00:00Z"},
					map[string]any{"type": "PartiallyInvalid", "status": "True", "reason": "HostnameConflict", "message": "*.acme.example is claimed by an older route", "lastTransitionTime": "2026-12-04T10:00:00Z"},
					map[string]any{"type": gatewayv1alpha1.RouteConditionProgrammed, "status": "True", "reason": "Programmed", "message": "", "observedGeneration": int64(1), "lastTransitionTime": "2026-12-04T10:00:00Z"},
				},
			}},
		}, "status")
	}); err != nil {
		t.Fatalf("writing route status: %v", err)
	}
	// The rule sits on the whole object, so removing status cannot reset
	// the counter either.
	expectInvalid(t, mutateStatus(t, v, func(o map[string]any) {
		set(o, int64(1), "status", "wakeRequests")
	}), "wakeRequests must not decrease")
	expectInvalid(t, mutateStatus(t, v, func(o map[string]any) {
		remove(o, "status", "wakeRequests")
	}), "wakeRequests must not decrease")
	expectInvalid(t, mutateStatus(t, v, func(o map[string]any) {
		set(o, map[string]any{}, "status")
	}), "wakeRequests must not decrease")
	// Activity counters are only compared for change, so they may be reset
	// or removed (for example when the server leaves OnDemand).
	if err := mutateStatus(t, v, func(o map[string]any) {
		set(o, int64(3), "status", "wakeRequests")
		set(o, map[string]any{"reportSequence": int64(0), "activeSequence": int64(0)}, "status", "activity")
	}); err != nil {
		t.Fatalf("resetting activity counters: %v", err)
	}
	if err := mutateStatus(t, v, func(o map[string]any) { remove(o, "status", "activity") }); err != nil {
		t.Fatalf("removing activity: %v", err)
	}
}

// object parses a YAML manifest.
func object(t *testing.T, manifest string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(manifest), &u.Object); err != nil {
		t.Fatalf("parsing manifest: %v", err)
	}
	return u
}

// variant parses manifest, renames the object and applies f to it.
func variant(t *testing.T, manifest, name string, f func(obj map[string]any)) *unstructured.Unstructured {
	t.Helper()
	u := object(t, manifest)
	u.SetName(name)
	if f != nil {
		f(u.Object)
	}
	return u
}

// mustCreate creates u, fails the test if the API server rejects it, and
// deletes it when the test ends.
func mustCreate(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	if err := k8s.Create(t.Context(), u); err != nil {
		t.Fatalf("expected %s to be accepted, got: %v", u.GetName(), err)
	}
	deleteWhenDone(t, u)
	return u
}

// deleteWhenDone deletes obj when the test ends. t.Context() is canceled
// before cleanups run, so the delete gets its own bounded context.
func deleteWhenDone(t *testing.T, obj client.Object) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = k8s.Delete(ctx, obj)
	})
}

// expectRejected asserts that creating u fails as Invalid with a message
// containing each of wants.
func expectRejected(t *testing.T, u *unstructured.Unstructured, wants ...string) {
	t.Helper()
	err := k8s.Create(t.Context(), u)
	if err == nil {
		_ = k8s.Delete(t.Context(), u)
	}
	for _, want := range wants {
		expectInvalid(t, err, want)
	}
}

// expectInvalid asserts that err is an Invalid error whose message contains want.
func expectInvalid(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected the API server to reject the object with %q, but it was accepted", want)
	}
	if !apierrors.IsInvalid(err) {
		t.Fatalf("expected an Invalid error containing %q, got: %v", want, err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error to contain %q, got: %v", want, err)
	}
}

// refetch reads the stored version of u.
func refetch(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
	t.Helper()
	fresh := &unstructured.Unstructured{}
	fresh.SetGroupVersionKind(u.GroupVersionKind())
	if err := k8s.Get(t.Context(), client.ObjectKeyFromObject(u), fresh); err != nil {
		t.Fatalf("reading %s: %v", u.GetName(), err)
	}
	return fresh
}

// mutateStatus applies f to the stored version of u and updates its status
// subresource.
func mutateStatus(t *testing.T, u *unstructured.Unstructured, f func(obj map[string]any)) error {
	t.Helper()
	fresh := refetch(t, u)
	f(fresh.Object)
	return k8s.Status().Update(t.Context(), fresh)
}

// set sets a nested field, creating intermediate maps.
func set(obj map[string]any, value any, path ...string) {
	if err := unstructured.SetNestedField(obj, value, path...); err != nil {
		panic(err)
	}
}

// remove deletes a nested field.
func remove(obj map[string]any, path ...string) {
	unstructured.RemoveNestedField(obj, path...)
}

// get reads an object into a typed struct, which also checks that the Go
// types round-trip what the API server stored.
func get(t *testing.T, u *unstructured.Unstructured, into client.Object) {
	t.Helper()
	if err := k8s.Get(t.Context(), client.ObjectKeyFromObject(u), into); err != nil {
		t.Fatalf("reading typed object: %v", err)
	}
}
