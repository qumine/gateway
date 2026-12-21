package routing

import (
	"net/netip"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

const bedrock = gwapiv1.ProtocolType(gatewayv1alpha1.ListenerProtocolBedrock)

var (
	bedrockOpts = Options{ControllerName: controller, Bedrock: true}
	bedrockPort = int32(19132)
)

func withProtocol(p gwapiv1.ProtocolType) func(*gwapiv1.Listener) {
	return func(l *gwapiv1.Listener) { l.Protocol = p }
}

func bedrockRoute(name string, parents []gwapiv1.ParentReference) gatewayv1alpha1.MinecraftRoute {
	r := route("t1", name, 0, parents, "play.example.com")
	r.Spec.BedrockPort = new(bedrockPort)
	return r
}

// bedrockInput is a Gateway with a Java and a Bedrock listener, and the
// Services and EndpointSlices of the routes' backends: the game port over
// TCP and the Bedrock port over TCP and UDP, the UDP target port differing
// so the test can tell them apart.
func bedrockInput(routes ...gatewayv1alpha1.MinecraftRoute) Input {
	in := baseInput(routes...)
	in.Gateways = []gwapiv1.Gateway{gateway("gw", "minecraft", 0,
		listener("java", 25565), listener("bedrock", 19132, withProtocol(bedrock)))}
	in.Services = map[types.NamespacedName]*corev1.Service{}
	in.EndpointSlices = map[types.NamespacedName][]discoveryv1.EndpointSlice{}
	for _, r := range routes {
		k := key(r.Namespace, r.Spec.BackendRef.Name)
		in.Services[k] = bedrockService(k)
		in.EndpointSlices[k] = []discoveryv1.EndpointSlice{bedrockSlice("10.0.0.1")}
	}
	return in
}

func bedrockService(k types.NamespacedName) *corev1.Service {
	return &corev1.Service{Namespace: k.Namespace, Name: k.Name,
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
			{Name: "minecraft", Port: 25565, Protocol: corev1.ProtocolTCP},
			{Name: "bedrock", Port: 19132, Protocol: corev1.ProtocolTCP},
			{Name: "bedrock-rtc", Port: 19132, Protocol: corev1.ProtocolUDP},
		}}}
}

func bedrockSlice(addrs ...string) discoveryv1.EndpointSlice {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(name string, p int32, proto *corev1.Protocol) discoveryv1.EndpointPort {
		return discoveryv1.EndpointPort{Name: &name, Port: &p, Protocol: proto}
	}
	s := discoveryv1.EndpointSlice{AddressType: discoveryv1.AddressTypeIPv4, Ports: []discoveryv1.EndpointPort{
		port("minecraft", 25565, &tcp), port("bedrock", 19132, &tcp), port("bedrock-rtc", 19133, &udp),
	}}
	for _, a := range addrs {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{Addresses: []string{a}})
	}
	return s
}

func listenerResult(s *Snapshot, gw types.NamespacedName, name string) *ListenerResult {
	for _, l := range s.Gateways[gw].Listeners {
		if string(l.Name) == name {
			return l
		}
	}
	return nil
}

func TestBedrockListener(t *testing.T) {
	ps := []gwapiv1.ParentReference{parent("gw", "java"), parent("gw", "bedrock")}
	s := Build(bedrockOpts, bedrockInput(bedrockRoute("srv", ps)))

	if p := s.Ports[bedrockPort]; p == nil || p.Protocol != bedrock || len(p.Listeners) != 1 {
		t.Fatalf("port 19132 = %+v", p)
	}
	if p := s.Ports[javaPort]; p == nil || p.Protocol != java {
		t.Fatalf("port 25565 = %+v", p)
	}
	l := listenerResult(s, key("infra", "gw"), "bedrock")
	if !l.Accepted.Status || !l.Serving || l.AttachedRoutes != 1 || l.Protocol != bedrock ||
		!slices.EqualFunc(l.SupportedKinds, []gwapiv1.RouteGroupKind{RouteKind}, sameKind) {
		t.Errorf("bedrock listener = %+v", l)
	}
	if acc := s.Gateways[key("infra", "gw")].Accepted; !acc.Status || acc.Reason != string(gwapiv1.GatewayReasonAccepted) {
		t.Errorf("gateway accepted = %+v", acc)
	}

	b := s.Lookup(bedrockPort, "play.example.com")
	if b == nil || b != s.Lookup(javaPort, "play.example.com") {
		t.Fatalf("lookup = %+v; want the route's one binding on both ports", b)
	}
	if !b.Bedrock.Resolved ||
		!slices.Equal(b.Bedrock.Endpoints, []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:19132")}) ||
		!slices.Equal(b.Bedrock.Media, []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:19133")}) {
		t.Errorf("bedrock backend = %+v", b.Bedrock)
	}
	if !slices.Equal(b.Backend.Endpoints, []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:25565")}) || b.Backend.Media != nil {
		t.Errorf("java backend = %+v", b.Backend)
	}
	rr := s.Routes[key("t1", "srv")]
	if !rr.ResolvedRefs.Status || len(rr.Parents) != 2 {
		t.Fatalf("route = %+v", rr)
	}
	for i, want := range [][]int32{{javaPort}, {bedrockPort}} {
		if p := rr.Parents[i]; !p.Accepted.Status || !slices.Equal(p.Ports, want) {
			t.Errorf("parent %d = %+v, want ports %v", i, p, want)
		}
	}
}

func TestBedrockListenerRefusals(t *testing.T) {
	ps := []gwapiv1.ParentReference{parent("gw", "bedrock")}
	r := bedrockRoute("srv", ps)

	// Without addresses to advertise, the gateway can't serve Bedrock.
	s := Build(opts, bedrockInput(r))
	l := listenerResult(s, key("infra", "gw"), "bedrock")
	if l.Accepted.Status || l.Accepted.Reason != string(gwapiv1.GatewayReasonUnsupportedAddress) ||
		l.Serving {
		t.Errorf("listener without advertise addresses = %+v", l)
	}
	if s.Ports[bedrockPort] != nil || s.Lookup(bedrockPort, "play.example.com") != nil {
		t.Error("a Bedrock listener without advertise addresses is served")
	}
	if acc := s.Gateways[key("infra", "gw")].Accepted; !acc.Status || acc.Reason != string(gwapiv1.GatewayReasonListenersNotValid) {
		t.Errorf("gateway accepted = %+v", acc)
	}
	if s.Ports[javaPort] == nil {
		t.Error("the Java listener is not served")
	}

	// tls is refused as on Java listeners.
	in := bedrockInput(r)
	mode := gwapiv1.TLSModeTerminate
	in.Gateways[0].Spec.Listeners[1].TLS = &gwapiv1.ListenerTLSConfig{Mode: &mode}
	s = Build(bedrockOpts, in)
	l = listenerResult(s, key("infra", "gw"), "bedrock")
	if l.Accepted.Status || l.Accepted.Reason != string(gwapiv1.ListenerReasonUnsupportedValue) || l.Serving || s.Ports[bedrockPort] != nil {
		t.Errorf("listener with tls = %+v", l)
	}
}

// A Java and a Bedrock listener can't share a port: Java is raw TCP,
// Bedrock signaling HTTP.
func TestJavaAndBedrockOnOnePort(t *testing.T) {
	in := bedrockInput()
	in.Gateways = []gwapiv1.Gateway{gateway("gw", "minecraft", 0,
		listener("java", 19132), listener("bedrock", 19132, withProtocol(bedrock)))}
	s := Build(bedrockOpts, in)
	if l := listenerResult(s, key("infra", "gw"), "bedrock"); l.Accepted.Status ||
		l.Accepted.Reason != string(gwapiv1.ListenerReasonPortUnavailable) || l.Serving {
		t.Errorf("bedrock listener = %+v", l)
	}
	if l := listenerResult(s, key("infra", "gw"), "java"); !l.Accepted.Status || !l.Serving {
		t.Errorf("java listener = %+v", l)
	}
	if p := s.Ports[19132]; p == nil || p.Protocol != java {
		t.Errorf("port = %+v", p)
	}

	// Across Gateways the older one keeps the port, whatever the protocol.
	in.Gateways = []gwapiv1.Gateway{
		gateway("old", "minecraft", 0, listener("bedrock", 19132, withProtocol(bedrock))),
		gateway("new", "minecraft", 5, listener("java", 19132)),
	}
	s = Build(bedrockOpts, in)
	if l := listenerResult(s, key("infra", "new"), "java"); l.Accepted.Status || l.Accepted.Reason != string(gwapiv1.ListenerReasonPortUnavailable) {
		t.Errorf("newer java listener = %+v", l)
	}
	if p := s.Ports[19132]; p == nil || p.Protocol != bedrock || p.Gateway != key("infra", "old") {
		t.Errorf("port = %+v", p)
	}
}

func TestRouteWithoutBedrockPortSkipsBedrockListeners(t *testing.T) {
	// A whole-Gateway parent attaches only to the Java listener.
	r := route("t1", "srv", 0, []gwapiv1.ParentReference{parent("gw", "")}, "play.example.com")
	s := Build(bedrockOpts, bedrockInput(r))
	if b := s.Bindings[key("t1", "srv")]; b == nil || b.Bedrock != nil {
		t.Fatalf("Java-only binding = %+v", b)
	}
	rr := s.Routes[key("t1", "srv")]
	if p := rr.Parents[0]; !p.Accepted.Status || !slices.Equal(p.Ports, []int32{javaPort}) {
		t.Errorf("parent = %+v", p)
	}
	if l := listenerResult(s, key("infra", "gw"), "bedrock"); l.AttachedRoutes != 0 {
		t.Errorf("bedrock listener attached routes = %d", l.AttachedRoutes)
	}
	if s.Lookup(bedrockPort, "play.example.com") != nil {
		t.Error("a route without bedrockPort is served on the Bedrock listener")
	}

	// Naming the Bedrock listener is not allowed.
	r = route("t1", "srv", 0, []gwapiv1.ParentReference{parent("gw", "bedrock")}, "play.example.com")
	s = Build(bedrockOpts, bedrockInput(r))
	if p := s.Routes[key("t1", "srv")].Parents[0]; p.Accepted.Status ||
		p.Accepted.Reason != string(gwapiv1.RouteReasonNotAllowedByListeners) ||
		p.Accepted.Message != "gateway.qumine.io/Bedrock listeners only accept routes with bedrockPort" {
		t.Errorf("parent = %+v", p)
	}
}

func TestBedrockBackendNeedsTCPAndUDP(t *testing.T) {
	ps := []gwapiv1.ParentReference{parent("gw", "java"), parent("gw", "bedrock")}
	r := bedrockRoute("srv", ps)
	k := key("t1", "srv")
	for _, c := range []struct {
		name    string
		ports   []int // indexes into bedrockService's ports
		reason  gwapiv1.RouteConditionReason
		message string
	}{
		{"no UDP", []int{0, 1}, gwapiv1.RouteReasonUnsupportedProtocol, "bedrockPort: Service port 19132 has no UDP port of that number"},
		{"no TCP", []int{0, 2}, gwapiv1.RouteReasonUnsupportedProtocol, "bedrockPort: Service port 19132 is not TCP"},
		{"neither", []int{0}, gwapiv1.RouteReasonBackendNotFound, "bedrockPort: Service srv has no port 19132"},
	} {
		in := bedrockInput(r)
		all := in.Services[k].Spec.Ports
		in.Services[k].Spec.Ports = nil
		for _, i := range c.ports {
			in.Services[k].Spec.Ports = append(in.Services[k].Spec.Ports, all[i])
		}
		s := Build(bedrockOpts, in)
		rr := s.Routes[k]
		if rr.ResolvedRefs.Status || rr.ResolvedRefs.Reason != string(c.reason) || rr.ResolvedRefs.Message != c.message {
			t.Errorf("%s: resolvedRefs = %+v", c.name, rr.ResolvedRefs)
		}
		b := s.Bindings[k]
		if b == nil || !b.Backend.Resolved || b.Bedrock.Resolved || len(b.Bedrock.Endpoints) != 0 {
			t.Errorf("%s: binding = %+v", c.name, b)
		}
		// The route stays accepted and answers as unavailable.
		if !rr.Parents[1].Accepted.Status || s.Lookup(bedrockPort, "play.example.com") != b {
			t.Errorf("%s: parent = %+v", c.name, rr.Parents[1])
		}
	}

	// An endpoint needs a target port for both protocols.
	in := bedrockInput(r)
	in.EndpointSlices[k][0].Ports = in.EndpointSlices[k][0].Ports[:2]
	in.EndpointSlices[k] = append(in.EndpointSlices[k], bedrockSlice("10.0.0.2"))
	s := Build(bedrockOpts, in)
	b := s.Bindings[k]
	if !b.Bedrock.Resolved ||
		!slices.Equal(b.Bedrock.Endpoints, []netip.AddrPort{netip.MustParseAddrPort("10.0.0.2:19132")}) ||
		!slices.Equal(b.Bedrock.Media, []netip.AddrPort{netip.MustParseAddrPort("10.0.0.2:19133")}) {
		t.Errorf("bedrock backend = %+v", b.Bedrock)
	}
	// The Java backend does not need the Bedrock ports.
	if !slices.Equal(b.Backend.Endpoints, []netip.AddrPort{
		netip.MustParseAddrPort("10.0.0.1:25565"), netip.MustParseAddrPort("10.0.0.2:25565")}) {
		t.Errorf("java backend = %+v", b.Backend)
	}
	// A Java failure is reported first.
	in.Services[k].Spec.Ports = in.Services[k].Spec.Ports[1:]
	s = Build(bedrockOpts, in)
	if rr := s.Routes[k]; rr.ResolvedRefs.Message != "Service srv has no port 25565" {
		t.Errorf("resolvedRefs = %+v", rr.ResolvedRefs)
	}
}

func TestNativeBedrockNeverBindsJava(t *testing.T) {
	r := bedrockRoute("native", []gwapiv1.ParentReference{parent("gw", "java"), parent("gw", "bedrock")})
	r.Spec.BackendRef.Port = bedrockPort
	in := bedrockInput(r)
	s := Build(bedrockOpts, in)
	if s.Lookup(javaPort, "play.example.com") != nil || s.Lookup(bedrockPort, "play.example.com") == nil {
		t.Fatal("a Bedrock-only backend must never receive Java traffic")
	}
}

func TestMixedParentBackendAvailability(t *testing.T) {
	r := bedrockRoute("srv", []gwapiv1.ParentReference{parent("gw", "")})
	in := bedrockInput(r)
	k := key("t1", "srv")
	// Java stays usable when the Bedrock UDP target or Service port disappears.
	in.EndpointSlices[k][0].Ports = in.EndpointSlices[k][0].Ports[:2]
	for _, reason := range []string{"NoReadyEndpoints", "Unresolved"} {
		s := Build(bedrockOpts, in)
		got := s.Routes[k].Parents[0].Backends
		if len(got) != 2 || !got["JavaBackendAvailable"].Status || got["BedrockBackendAvailable"].Status || got["BedrockBackendAvailable"].Reason != reason {
			t.Fatalf("want ready Java and Bedrock %s, got %+v", reason, got)
		}
		in.Services[k].Spec.Ports = in.Services[k].Spec.Ports[:2]
	}
}
