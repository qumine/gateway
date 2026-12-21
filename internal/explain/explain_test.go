package explain

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/qumine/gateway"
	api "github.com/qumine/gateway/api/gateway/v1alpha1"
	"github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
)

func TestExplain(t *testing.T) {
	class := &gwapiv1.GatewayClass{Name: "mc", Spec: gwapiv1.GatewayClassSpec{ControllerName: api.ControllerName}}
	gw := &gwapiv1.Gateway{Namespace: "games", Name: "edge", Spec: gwapiv1.GatewaySpec{
		GatewayClassName: "mc", Listeners: []gwapiv1.Listener{
			{Name: "java", Port: 25565, Protocol: api.ListenerProtocol},
			{Name: "reserved", Port: 25565, Protocol: api.ListenerProtocol, Hostname: new(gwapiv1.Hostname("reserved.example.org"))},
			{Name: "voice", Port: 24454, Protocol: api.ListenerProtocolVoice},
			{Name: "bedrock", Port: 19132, Protocol: api.ListenerProtocolBedrock},
		}}}
	ref := gwapiv1.ParentReference{Name: "edge", SectionName: new(gwapiv1.SectionName("java"))}
	r := &api.MinecraftRoute{Namespace: "games", Name: "world", Generation: 2, Spec: api.MinecraftRouteSpec{
		ParentRefs: []gwapiv1.ParentReference{ref, {Name: "edge", SectionName: new(gwapiv1.SectionName("bedrock"))}},
		Hostnames:  []gwapiv1.Hostname{"*.example.org"}, BackendRef: api.BackendRef{Name: "game", Port: 25565},
		BedrockPort: new(int32(19132)), Drain: true, Unavailable: &api.UnavailableResponse{WakeOnJoin: true, HoldTimeout: &metav1.Duration{Duration: time.Minute}},
	}}
	r.Status.Parents = []api.RouteParentStatus{{ParentRef: ref, ControllerName: api.ControllerName, Conditions: []metav1.Condition{
		{Type: api.RouteConditionProgrammed, Status: metav1.ConditionTrue, ObservedGeneration: 1},
	}}}
	svc := &corev1.Service{Namespace: "games", Name: "game", Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 25565}}}}
	ep := &discoveryv1.EndpointSlice{Namespace: "games", Name: "targets", Labels: map[string]string{discoveryv1.LabelServiceName: "game"},
		AddressType: discoveryv1.AddressTypeIPv4, Ports: []discoveryv1.EndpointPort{{Port: new(int32(25565))}}, Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"127.0.0.1"}}}}
	ready := r.DeepCopy()
	ready.ResourceVersion = "101"
	ready.Name = "ready"
	ready.Spec.Hostnames = []gwapiv1.Hostname{"ready.example.org"}
	ready.Spec.Drain = false
	ready.Status.Parents[0].Conditions[0].ObservedGeneration = ready.Generation
	ready.Status.Parents[0].Conditions[0].Status = metav1.ConditionFalse
	unknown := ready.DeepCopy()
	unknown.Name = "unknown"
	unknown.Spec.Unavailable.BedrockWakePolicy = "Disabled"
	unknown.Spec.Unavailable.BedrockJoinWaitTimeout = &metav1.Duration{Duration: 8 * time.Second}
	unknown.Spec.Hostnames = []gwapiv1.Hostname{"unknown.example.org"}
	unknown.Status.Parents[0].Conditions[0].Status = metav1.ConditionUnknown
	ready.Spec.Unavailable.BedrockWakePolicy = "OnJoin"
	ready.Spec.Unavailable.BedrockJoinWaitTimeout = &metav1.Duration{Duration: 8 * time.Second}
	ready.Spec.VoiceChatPort = 24455
	ready.Spec.ParentRefs = append(ready.Spec.ParentRefs, gwapiv1.ParentReference{Name: "edge", SectionName: new(gwapiv1.SectionName("voice"))})
	svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "control", Port: 24455}, corev1.ServicePort{Name: "media", Port: 24455, Protocol: corev1.ProtocolUDP})
	bridge := ep.DeepCopy()
	bridge.Name = "bridge"
	bridge.Ports = []discoveryv1.EndpointPort{
		{Name: new("control"), Port: new(int32(24455))},
		{Name: new("media"), Port: new(int32(24456)), Protocol: new(corev1.ProtocolUDP)},
	}
	bridge.Endpoints[0].Addresses[0] = "127.0.0.2"
	reader := fake.NewClientBuilder().WithScheme(gateway.NewScheme()).WithObjects(class, gw, r, ready, unknown, svc, ep, bridge).Build()
	for _, tc := range []struct {
		args string
		want []string
	}{
		{"Play.Example.org. --gateway games/edge", []string{"listener java", "MinecraftRoute games/world generation 2 matches *.example.org", "ready endpoints=1 drain=true", "Unavailable for new connections", "login/transfer=true", "status ping never wakes", "hold=1m0s", "Programmed=True observedGeneration=1 acknowledged=false"}},
		{"ready.example.org", []string{"games/ready generation 2 matches ready.example.org", "Eligible for forwarding", "Programmed=False observedGeneration=2 acknowledged=true"}},
		{"unknown.example.org", []string{"Programmed=Unknown observedGeneration=2 acknowledged=false"}},
		{"unknown.example.org --output json", []string{`"programmed":"Unknown","observedGeneration":2,"acknowledged":false`}},
		{"ready.example.org --protocol voice", []string{"listener voice", "game:24455", "ready TCP/UDP pairs=1", "sharing a ready Java address=0", "Unavailable for voice subscriptions", "audio delivery are unknown", "Voice never wakes or holds"}},
		{"play.example.org --protocol voice", []string{"listener voice", "No matching route"}},
		{"ready.example.org --protocol voice --output json", []string{`"result":"unavailable"`, `"readyEndpoints":0`, `"readyBridgePairs":1`, `"javaReadyEndpoints":1`, `"wakeOnJoin":false`, "audio delivery are unknown"}},
		{"reserved.example.org", []string{"listener reserved", "No matching route"}},
		{"play.example.org --gateway games/other", []string{"No serving listener"}},
		{"play.example.org --port 19132", []string{"Protocol mismatch"}},
		{"play.example.org --port 19132 --bedrock-enabled=false", []string{"No serving listener"}},
		{"play.example.org --protocol bedrock --bedrock-enabled=false", []string{"No serving listener", "set --bedrock-advertise-addresses"}},
		{"play.example.org --protocol bedrock --port 25565", []string{"Protocol mismatch"}},
		{"play.example.org --protocol bedrock", []string{"listener bedrock", "game:19132", "BackendNotFound", "join=true discovery=false", "requested=0s admin cap=0s enabled=false effective=0s", "Programmed missing"}},
		{"unknown.example.org --protocol bedrock --bedrock-wake-policy OnDiscovery --bedrock-join-wait-timeout 3s", []string{"(Disabled)", "join=false discovery=false", "requested=8s admin cap=3s enabled=false effective=0s"}},
		{"ready.example.org --protocol bedrock", []string{"requested=8s admin cap=0s enabled=false effective=0s"}},
		{"ready.example.org --protocol bedrock --bedrock-wake-policy OnDiscovery --bedrock-join-wait-timeout 3s", []string{"(OnJoin)", "join=true discovery=false", "requested=8s admin cap=3s enabled=true effective=3s"}},
		{"ready.example.org --protocol bedrock --bedrock-wake-policy OnDiscovery --bedrock-join-wait-timeout 10s --output json", []string{`"wakePolicy":"OnJoin"`, `"wakeOnDiscovery":false`, `"joinWait":{"requested":"8s","adminCap":"10s","enabled":true,"effective":"8s"}`}},
		{"ready.example.org --protocol bedrock --bedrock-wake-policy Disabled --bedrock-join-wait-timeout 3s --output json", []string{`"wakeOnJoin":false`, `"wakePolicy":"Disabled"`, `"joinWait":{"requested":"8s","adminCap":"3s","enabled":false,"effective":"0s"}`}},
		{"play.example.org --protocol bedrock --bedrock-wake-policy OnDiscovery", []string{"join=true discovery=true"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			q, err := parseExplain("gateway explain", strings.Fields(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			in, err := routing.ReadInput(t.Context(), reader, q.opts)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			if err := q.explain(&out, *in, nil); err != nil {
				t.Fatal(err)
			}
			if q.protocol != api.ListenerProtocolBedrock && (strings.Contains(out.String(), "joinWait") || strings.Contains(out.String(), "Join POST wait")) {
				t.Fatalf("unexpected Bedrock wait in %s", out.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %s", want, out.String())
				}
			}
		})
	}

	t.Run("replica evidence is separate from acknowledgement", func(t *testing.T) {
		q, err := parseExplain("qumine-gateway explain", strings.Fields("ready.example.org --gateway games/edge --output json --replicas --lease-namespace infra"))
		if err != nil {
			t.Fatal(err)
		}
		in, err := routing.ReadInput(t.Context(), reader, q.opts)
		if err != nil {
			t.Fatal(err)
		}
		scope := replica.ScopeFor(q.opts.Gateway).Hash
		lease := func(name, ns, hash, wm string, ports *string) *coordinationv1.Lease {
			l := &coordinationv1.Lease{Name: name, Namespace: ns, Labels: map[string]string{replica.LabelReplicaScope: hash}, Annotations: map[string]string{replica.AnnotationWatermark: wm, replica.AnnotationActivity: "private"}}
			if ports != nil {
				l.Annotations[replica.AnnotationOpenPorts] = *ports
			}
			return l
		}
		leases := fake.NewClientBuilder().WithScheme(gateway.NewScheme()).WithObjects(
			lease("legacy", "infra", scope, "bad", nil),
			lease("broken", "infra", scope, "100", new("")),
			lease("healthy", "infra", scope, "101", new("19132,25565")),
			lease("malformed", "infra", scope, "", new("bad")),
			lease("foreign", "infra", replica.ScopeFor(nil).Hash, "1", new("")),
			lease("elsewhere", "other", scope, "1", new("")),
		).Build()
		var out strings.Builder
		if err := q.explain(&out, *in, leases); err != nil {
			t.Fatal(err)
		}
		var d prediction
		if err := json.Unmarshal([]byte(out.String()), &d); err != nil {
			t.Fatal(err)
		}
		want := []leaseEvidence{{"broken", "belowCurrentVersion", "missing"}, {"healthy", "coversCurrentVersion", "open"}, {"legacy", "unknown", "unknown"}, {"malformed", "unknown", "unknown"}}
		if d.Result != "eligible" || len(d.Parents) != 1 || d.Parents[0].Acknowledged == nil || !*d.Parents[0].Acknowledged {
			t.Fatal(out.String())
		}
		if d.Replicas == nil || !slices.Equal(d.Replicas.Items, want) {
			t.Fatal(out.String())
		}
		if strings.Contains(out.String(), "private") || strings.Contains(out.String(), "127.0.0.1") {
			t.Fatal(out.String())
		}
	})
}
