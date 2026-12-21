package explain

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/qumine/gateway"
	api "github.com/qumine/gateway/api/gateway/v1alpha1"
	"github.com/qumine/gateway/routing"
)

func TestExplain(t *testing.T) {
	class := &gwapiv1.GatewayClass{Name: "mc", Spec: gwapiv1.GatewayClassSpec{ControllerName: api.ControllerName}}
	gw := &gwapiv1.Gateway{Namespace: "games", Name: "edge", Spec: gwapiv1.GatewaySpec{
		GatewayClassName: "mc", Listeners: []gwapiv1.Listener{
			{Name: "java", Port: 25565, Protocol: api.ListenerProtocol},
			{Name: "reserved", Port: 25565, Protocol: api.ListenerProtocol, Hostname: new(gwapiv1.Hostname("reserved.example.org"))},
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
	ready.Name = "ready"
	ready.Spec.Hostnames = []gwapiv1.Hostname{"ready.example.org"}
	ready.Spec.Drain = false
	ready.Status.Parents[0].Conditions[0].ObservedGeneration = ready.Generation
	ready.Status.Parents[0].Conditions[0].Status = metav1.ConditionFalse
	reader := fake.NewClientBuilder().WithScheme(gateway.NewScheme()).WithObjects(class, gw, r, ready, svc, ep).Build()
	for _, tc := range []struct {
		args string
		want []string
	}{
		{"Play.Example.org. --gateway games/edge", []string{"listener java", "MinecraftRoute games/world generation 2 matches *.example.org", "ready endpoints=1 drain=true", "Unavailable for new connections", "login/transfer=true", "status ping never wakes", "hold=1m0s", "Programmed=True observedGeneration=1 acknowledged=false"}},
		{"ready.example.org", []string{"games/ready generation 2 matches ready.example.org", "Eligible for forwarding", "Programmed=False observedGeneration=2 acknowledged=true"}},
		{"reserved.example.org", []string{"listener reserved", "No matching route"}},
		{"play.example.org --gateway games/other", []string{"No serving listener"}},
		{"play.example.org --port 19132", []string{"Protocol mismatch"}},
		{"play.example.org --port 19132 --bedrock-enabled=false", []string{"No serving listener"}},
		{"play.example.org --protocol bedrock --bedrock-enabled=false", []string{"No serving listener", "set --bedrock-advertise-addresses"}},
		{"play.example.org --protocol bedrock --port 25565", []string{"Protocol mismatch"}},
		{"play.example.org --protocol bedrock", []string{"listener bedrock", "game:19132", "BackendNotFound", "join=true discovery=false", "no hold", "Programmed missing"}},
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
			q.explain(&out, *in)
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %s", want, out.String())
				}
			}
		})
	}
}
