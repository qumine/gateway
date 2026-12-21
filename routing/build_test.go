package routing

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

const (
	controller = gwapiv1.GatewayController(gatewayv1alpha1.ControllerName)
	java       = gwapiv1.ProtocolType(gatewayv1alpha1.ListenerProtocol)
)

var (
	base     = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	opts     = Options{ControllerName: controller}
	javaPort = int32(25565)
)

func class(name string, ctrl gwapiv1.GatewayController) gwapiv1.GatewayClass {
	return gwapiv1.GatewayClass{Name: name, Generation: 1,
		Spec: gwapiv1.GatewayClassSpec{ControllerName: ctrl}}
}

func listener(name string, port int32, mods ...func(*gwapiv1.Listener)) gwapiv1.Listener {
	all := gwapiv1.NamespacesFromAll
	l := gwapiv1.Listener{Name: gwapiv1.SectionName(name), Port: port, Protocol: java,
		AllowedRoutes: &gwapiv1.AllowedRoutes{Namespaces: &gwapiv1.RouteNamespaces{From: &all}}}
	for _, m := range mods {
		m(&l)
	}
	return l
}

func withHostname(h string) func(*gwapiv1.Listener) {
	return func(l *gwapiv1.Listener) { hh := gwapiv1.Hostname(h); l.Hostname = &hh }
}

func gateway(name, className string, age int, ls ...gwapiv1.Listener) gwapiv1.Gateway {
	return gwapiv1.Gateway{
		Namespace: "infra", Name: name, Generation: 1,
		CreationTimestamp: metav1.NewTime(base.Add(time.Duration(age) * time.Second)),
		Spec:              gwapiv1.GatewaySpec{GatewayClassName: gwapiv1.ObjectName(className), Listeners: ls},
	}
}

func parent(name, section string) gwapiv1.ParentReference {
	g, k, n := gwapiv1.Group(gwapiv1.GroupName), gwapiv1.Kind("Gateway"), gwapiv1.Namespace("infra")
	ref := gwapiv1.ParentReference{Group: &g, Kind: &k, Namespace: &n, Name: gwapiv1.ObjectName(name)}
	if section != "" {
		s := gwapiv1.SectionName(section)
		ref.SectionName = &s
	}
	return ref
}

func route(ns, name string, age int, parents []gwapiv1.ParentReference, hostnames ...string) gatewayv1alpha1.MinecraftRoute {
	hs := make([]gwapiv1.Hostname, 0, len(hostnames))
	for _, h := range hostnames {
		hs = append(hs, gwapiv1.Hostname(h))
	}
	return gatewayv1alpha1.MinecraftRoute{
		Namespace: ns, Name: name, UID: types.UID(ns + "/" + name), Generation: 1,
		ResourceVersion: "1", CreationTimestamp: metav1.NewTime(base.Add(time.Duration(age) * time.Second)),
		Spec: gatewayv1alpha1.MinecraftRouteSpec{
			ParentRefs: parents, Hostnames: hs,
			BackendRef:    gatewayv1alpha1.BackendRef{Name: name, Port: 25565},
			ProxyProtocol: gatewayv1alpha1.ProxyProtocolNone,
		},
	}
}

func baseInput(routes ...gatewayv1alpha1.MinecraftRoute) Input {
	return Input{
		Classes:         []gwapiv1.GatewayClass{class("minecraft", controller), class("other", "example.com/other")},
		Gateways:        []gwapiv1.Gateway{gateway("gw", "minecraft", 0, listener("java", 25565))},
		Routes:          routes,
		NamespaceLabels: map[string]map[string]string{"infra": {}, "t1": {"minecraft": "true"}, "t2": {}},
	}
}

func key(ns, name string) types.NamespacedName {
	return types.NamespacedName{Namespace: ns, Name: name}
}

func lookupName(s *Snapshot, pk int32, host string) string {
	if b := s.Lookup(pk, host); b != nil {
		return b.Route.Name
	}
	return ""
}

func TestLookupExactBeatsWildcard(t *testing.T) {
	p := []gwapiv1.ParentReference{parent("gw", "java")}
	s := Build(opts, baseInput(
		route("t1", "wild", 0, p, "*.example.com"),
		route("t1", "exact", 5, p, "a.example.com"),
		route("t1", "deep", 6, p, "*.b.example.com"),
	))
	cases := map[string]string{
		"a.example.com":     "exact",
		"b.example.com":     "wild",
		"x.y.example.com":   "wild",
		"x.y.b.example.com": "deep",
		"example.com":       "",
		".example.com":      "",
		"":                  "",
	}
	for host, want := range cases {
		if got := lookupName(s, javaPort, host); got != want {
			t.Errorf("Lookup(%q) = %q, want %q", host, got, want)
		}
	}
	if lookupName(s, 25566, "a.example.com") != "" {
		t.Error("lookup on a port without listener")
	}
}

// Equal creation times are resolved by namespace then name on each
// listener. An older route winning by age is covered by the status writer.
func TestConflictsArePerListener(t *testing.T) {
	const host = "play.example.com"
	both := []gwapiv1.ParentReference{parent("gw", "")}
	in := baseInput(
		route("t2", "b", 0, both, host),
		route("t2", "a", 0, both, host),
		route("t1", "z", 0, []gwapiv1.ParentReference{parent("gw", "java")}, host),
	)
	in.Gateways[0].Spec.Listeners = append(in.Gateways[0].Spec.Listeners, listener("java2", 25566))
	s := Build(opts, in)
	if first, second := lookupName(s, javaPort, host), lookupName(s, 25566, host); first != "z" || second != "a" {
		t.Errorf("listener winners = %q and %q, want z and a", first, second)
	}
	p := s.Routes[key("t2", "a")].Parents[0]
	if !p.Accepted.Status || !slices.Equal(p.Ports, []int32{25566}) || !slices.Equal(p.Conflicted, []gwapiv1.Hostname{host}) {
		t.Errorf("partially conflicted parent = %+v", p)
	}
	if _, ok := s.Bindings[key("t2", "b")]; ok {
		t.Error("a route without hostnames left has a binding")
	}
	if n := s.Gateways[key("infra", "gw")].Listeners[0].AttachedRoutes; n != 3 {
		t.Errorf("attachedRoutes = %d, want 3 including conflicted routes", n)
	}
}

func TestAttachment(t *testing.T) {
	sameNS := gwapiv1.NamespacesFromSame
	sel := gwapiv1.NamespacesFromSelector
	in := baseInput(
		route("t1", "whole", 0, []gwapiv1.ParentReference{parent("gw", "")}, "whole.example.com"),
		route("t1", "missing-section", 1, []gwapiv1.ParentReference{parent("gw", "nope")}, "x.example.com"),
		route("t1", "same-ns", 2, []gwapiv1.ParentReference{parent("gw", "same")}, "same.example.com"),
		route("infra", "same-ns-ok", 3, []gwapiv1.ParentReference{parent("gw", "same")}, "same.example.com"),
		route("t1", "selected", 4, []gwapiv1.ParentReference{parent("gw", "selected")}, "sel.example.com"),
		route("t2", "not-selected", 5, []gwapiv1.ParentReference{parent("gw", "selected")}, "sel2.example.com"),
		route("t1", "wrong-host", 6, []gwapiv1.ParentReference{parent("gw", "hosted")}, "a.example.org"),
		route("t1", "host-ok", 7, []gwapiv1.ParentReference{parent("gw", "hosted")}, "*.example.net"),
		route("t1", "kinds", 8, []gwapiv1.ParentReference{parent("gw", "kinds")}, "k.example.com"),
		route("t1", "foreign", 9, []gwapiv1.ParentReference{parent("elsewhere", ""), parent("gw", "java")}, "f.example.com"),
		route("t1", "covered", 10, []gwapiv1.ParentReference{parent("gw", "catch-all")}, "covered.example.com"),
		route("t1", "partly-covered", 11, []gwapiv1.ParentReference{parent("gw", "catch-all")}, "*.example.com"),
	)
	in.Gateways[0].Spec.Listeners = append(in.Gateways[0].Spec.Listeners,
		listener("same", 25570, func(l *gwapiv1.Listener) { l.AllowedRoutes.Namespaces.From = &sameNS }),
		listener("selected", 25571, func(l *gwapiv1.Listener) {
			l.AllowedRoutes.Namespaces = &gwapiv1.RouteNamespaces{From: &sel,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"minecraft": "true"}}}
		}),
		listener("hosted", 25572, withHostname("play.example.net")),
		listener("kinds", 25573, func(l *gwapiv1.Listener) {
			l.AllowedRoutes.Kinds = []gwapiv1.RouteGroupKind{{Kind: "HTTPRoute"}}
		}),
		listener("bedrock", 19132, func(l *gwapiv1.Listener) { l.Protocol = "example.com/Unknown" }),
		listener("catch-all", 25575),
		listener("covered", 25575, withHostname("covered.example.com")),
		listener("tls", 25574, func(l *gwapiv1.Listener) {
			l.TLS = &gwapiv1.ListenerTLSConfig{Mode: new(gwapiv1.TLSModeTerminate),
				CertificateRefs: []gwapiv1.SecretObjectReference{{Name: "cert"}}}
		}),
	)
	s := Build(opts, in)

	want := map[string]string{
		"whole":           string(gwapiv1.RouteReasonAccepted),
		"missing-section": string(gwapiv1.RouteReasonNoMatchingParent),
		"same-ns":         string(gwapiv1.RouteReasonNotAllowedByListeners),
		"same-ns-ok":      string(gwapiv1.RouteReasonAccepted),
		"selected":        string(gwapiv1.RouteReasonAccepted),
		"not-selected":    string(gwapiv1.RouteReasonNotAllowedByListeners),
		"wrong-host":      string(gwapiv1.RouteReasonNoMatchingListenerHostname),
		"host-ok":         string(gwapiv1.RouteReasonAccepted),
		"kinds":           string(gwapiv1.RouteReasonNotAllowedByListeners),
		"foreign":         string(gwapiv1.RouteReasonAccepted),
		"covered":         string(gwapiv1.RouteReasonAccepted),
		"partly-covered":  string(gwapiv1.RouteReasonAccepted),
	}
	for name, reason := range want {
		ns := "t1"
		switch name {
		case "not-selected":
			ns = "t2"
		case "same-ns-ok":
			ns = "infra"
		}
		rr := s.Routes[key(ns, name)]
		if rr == nil || len(rr.Parents) != 1 {
			t.Errorf("%s: result %+v", name, rr)
			continue
		}
		if got := rr.Parents[0].Accepted.Reason; got != reason {
			t.Errorf("%s: reason %s, want %s", name, got, reason)
		}
	}
	// The whole-Gateway parent attaches to every compatible listener that
	// allows it.
	for _, pk := range []int32{25565, 25571} {
		if lookupName(s, pk, "whole.example.com") != "whole" {
			t.Errorf("whole not served on %v", pk)
		}
	}
	if lookupName(s, 25570, "whole.example.com") != "" {
		t.Error("whole served on a Same-namespace listener")
	}
	// The intersection with the listener hostname is what is served.
	if lookupName(s, 25572, "play.example.net") != "host-ok" || lookupName(s, 25572, "x.example.net") != "" {
		t.Error("listener hostname intersection")
	}

	// Lookup gives a host to the most specific listener that matches it,
	// so a claim on the catch-all that a listener for the hostname takes
	// whole is not served.
	catchAll := int32(25575)
	if p := s.Routes[key("t1", "covered")].Parents[0]; len(p.Ports) > 0 || lookupName(s, catchAll, "covered.example.com") != "" {
		t.Errorf("covered: ports = %v, lookup = %q; want neither", p.Ports, lookupName(s, catchAll, "covered.example.com"))
	}
	if p := s.Routes[key("t1", "partly-covered")].Parents[0]; len(p.Ports) == 0 || lookupName(s, catchAll, "x.example.com") != "partly-covered" {
		t.Errorf("partly-covered: ports = %v, lookup = %q; want both", p.Ports, lookupName(s, catchAll, "x.example.com"))
	}

	ls := map[gwapiv1.SectionName]*ListenerResult{}
	for _, l := range s.Gateways[key("infra", "gw")].Listeners {
		ls[l.Name] = l
	}
	if l := ls["kinds"]; l.ResolvedRefs.Status || l.ResolvedRefs.Reason != string(gwapiv1.ListenerReasonInvalidRouteKinds) || len(l.SupportedKinds) != 0 {
		t.Errorf("kinds listener = %+v", l)
	}
	if l := ls["bedrock"]; l.Accepted.Status || l.Accepted.Reason != string(gwapiv1.ListenerReasonUnsupportedProtocol) || l.Serving {
		t.Errorf("unknown protocol listener = %+v", l)
	}
	if l := ls["tls"]; l.Accepted.Status || l.Accepted.Reason != string(gwapiv1.ListenerReasonUnsupportedValue) || l.Serving {
		t.Errorf("TLS listener = %+v", l)
	}
	if l := ls["java"]; !slices.EqualFunc(l.SupportedKinds, []gwapiv1.RouteGroupKind{RouteKind}, sameKind) || l.AttachedRoutes != 2 || !l.Serving {
		t.Errorf("java listener = %+v", l)
	}
	if l := ls["selected"]; l.AttachedRoutes != 2 {
		t.Errorf("selected attachedRoutes = %d, want 2", l.AttachedRoutes)
	}
	if gw := s.Gateways[key("infra", "gw")]; !gw.Accepted.Status || gw.Accepted.Reason != string(gwapiv1.GatewayReasonListenersNotValid) {
		t.Errorf("gateway accepted = %+v", gw.Accepted)
	}
	if _, ok := s.Ports[19132]; ok {
		t.Error("socket for an unsupported protocol")
	}
	if _, ok := s.Ports[25574]; ok {
		t.Error("socket for a TLS listener")
	}
}

func TestListenerConflicts(t *testing.T) {
	in := baseInput(
		route("t1", "specific", 0, []gwapiv1.ParentReference{parent("gw", "hosted")}, "*.example.com"),
		route("t1", "fallback", 0, []gwapiv1.ParentReference{parent("gw", "java")}, "*.com"),
	)
	in.Gateways[0].Spec.Listeners = []gwapiv1.Listener{
		listener("java", 25565),
		listener("dup", 25565),
		listener("hosted", 25565, withHostname("*.example.com")),
	}
	in.Gateways = append(in.Gateways,
		gateway("younger", "minecraft", 10, listener("java", 25565), listener("free", 25601)),
		gateway("foreign", "other", 0, listener("java", 25602)),
	)
	s := Build(opts, in)
	ls := map[gwapiv1.SectionName]*ListenerResult{}
	for _, l := range s.Gateways[key("infra", "gw")].Listeners {
		ls[l.Name] = l
	}
	if l := ls["dup"]; !l.Conflicted.Status || l.Conflicted.Reason != string(gwapiv1.ListenerReasonHostnameConflict) || l.Serving {
		t.Errorf("dup = %+v", l)
	}
	if !ls["java"].Serving || !ls["hosted"].Serving {
		t.Error("distinct hostnames on one port must both serve")
	}
	// Verify precedence through the selected backend, independent of table layout.
	for host, want := range map[string]string{
		"a.b.example.com": "specific",
		"example.com":     "fallback",
		"aexample.com":    "fallback",
	} {
		if got := lookupName(s, javaPort, host); got != want {
			t.Errorf("Lookup(%q) = %q, want %q", host, got, want)
		}
	}

	young := s.Gateways[key("infra", "younger")].Listeners
	if young[0].Accepted.Status || young[0].Accepted.Reason != string(gwapiv1.ListenerReasonPortUnavailable) {
		t.Errorf("younger gateway listener on a taken port = %+v", young[0])
	}
	if !young[1].Serving {
		t.Error("younger gateway listener on a free port")
	}
	if _, ok := s.Gateways[key("infra", "foreign")]; ok {
		t.Error("Gateway of another controller in the snapshot")
	}
}

func TestGatewayRestriction(t *testing.T) {
	in := baseInput(route("t1", "r", 0, []gwapiv1.ParentReference{parent("gw", ""), parent("gw2", "")}, "a.example.com"))
	in.Gateways = append(in.Gateways, gateway("gw2", "minecraft", 1, listener("java", 25566)))
	o := opts
	gw := key("infra", "gw2")
	o.Gateway = &gw
	s := Build(o, in)
	if len(s.Gateways) != 1 || s.Gateways[gw] == nil {
		t.Fatalf("gateways = %v", s.Gateways)
	}
	rr := s.Routes[key("t1", "r")]
	if len(rr.Parents) != 1 || rr.Parents[0].Ref.Name != "gw2" {
		t.Errorf("parents = %+v", rr.Parents)
	}
	if !o.Manages(gw) || o.Manages(key("infra", "gw")) || !opts.Manages(key("x", "y")) {
		t.Error("Manages")
	}
}

func TestUnsupportedAddress(t *testing.T) {
	in := baseInput(route("t1", "r", 0, []gwapiv1.ParentReference{parent("gw", "")}, "a.example.com"))
	in.Gateways[0].Spec.Addresses = []gwapiv1.GatewaySpecAddress{{Value: "192.0.2.1"}}
	s := Build(opts, in)
	if g := s.Gateways[key("infra", "gw")]; g.Accepted.Status || g.Accepted.Reason != string(gwapiv1.GatewayReasonUnsupportedAddress) {
		t.Errorf("gateway = %+v", g.Accepted)
	}
	if len(s.Ports) != 0 {
		t.Error("an unaccepted Gateway opens sockets")
	}
	if p := s.Routes[key("t1", "r")].Parents[0]; p.Accepted.Status || p.Accepted.Reason != string(gwapiv1.RouteReasonNoMatchingParent) {
		t.Errorf("route parent = %+v", p)
	}
}

func TestBackendResolution(t *testing.T) {
	p := []gwapiv1.ParentReference{parent("gw", "")}
	r := route("t1", "srv", 0, p, "a.example.com")
	tcp := corev1.ProtocolTCP
	name := "minecraft"
	other := "other"
	port, otherPort := int32(25565), int32(9000)
	yes, no := true, false
	in := baseInput(r)
	// Query on the same number over UDP, listed first.
	query := corev1.ServicePort{Name: "query", Port: 25565, Protocol: corev1.ProtocolUDP}
	in.Services = map[types.NamespacedName]*corev1.Service{
		key("t1", "srv"): {Namespace: "t1", Name: "srv", UID: "srv-2",
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{query, {Name: "minecraft", Port: 25565, Protocol: tcp}}}},
	}
	ownedBy := func(uid types.UID) metav1.ObjectMeta {
		return metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: "srv", UID: uid}}}
	}
	in.EndpointSlices = map[types.NamespacedName][]discoveryv1.EndpointSlice{
		key("t1", "srv"): {
			{ObjectMeta: ownedBy("srv-2"), AddressType: discoveryv1.AddressTypeIPv4,
				Ports: []discoveryv1.EndpointPort{{Name: &other, Port: &otherPort}, {Name: &name, Port: &port, Protocol: &tcp}},
				Endpoints: []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: &yes}},
					{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{Ready: &no}},
					{Addresses: []string{"10.0.0.3"}}, // nil means ready
				}},
			// A slice of the Service's predecessor, which garbage
			// collection has not removed yet.
			{ObjectMeta: ownedBy("srv-1"), AddressType: discoveryv1.AddressTypeIPv4,
				Ports:     []discoveryv1.EndpointPort{{Name: &name, Port: &port, Protocol: &tcp}},
				Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.0.0.9"}}}},
			// Managed by hand, without an owner.
			{AddressType: discoveryv1.AddressTypeIPv6, Ports: []discoveryv1.EndpointPort{{Name: &name, Port: &port}},
				Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"2001:db8::1"}}}},
			{AddressType: discoveryv1.AddressTypeFQDN, Ports: []discoveryv1.EndpointPort{{Name: &name, Port: &port}},
				Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"srv.example.com"}}}},
		},
	}
	s := Build(opts, in)
	b := s.Bindings[key("t1", "srv")].Backend
	want := []netip.AddrPort{
		netip.MustParseAddrPort("10.0.0.1:25565"), netip.MustParseAddrPort("10.0.0.3:25565"),
		netip.MustParseAddrPort("[2001:db8::1]:25565"),
	}
	if !b.Resolved || !slices.Equal(b.Endpoints, want) {
		t.Errorf("backend = %+v", b)
	}
	if rr := s.Routes[key("t1", "srv")]; !rr.ResolvedRefs.Status {
		t.Errorf("resolvedRefs = %+v", rr.ResolvedRefs)
	}

	in.Services[key("t1", "srv")].Spec.Ports = []corev1.ServicePort{query}
	s = Build(opts, in)
	if rr := s.Routes[key("t1", "srv")]; rr.ResolvedRefs.Status || rr.ResolvedRefs.Reason != string(gwapiv1.RouteReasonUnsupportedProtocol) {
		t.Errorf("UDP port only: %+v", rr.ResolvedRefs)
	}
	in.Services[key("t1", "srv")].Spec.Ports = []corev1.ServicePort{{Name: "minecraft", Port: 1234, Protocol: tcp}}
	s = Build(opts, in)
	if rr := s.Routes[key("t1", "srv")]; rr.ResolvedRefs.Status || rr.ResolvedRefs.Reason != string(gwapiv1.RouteReasonBackendNotFound) {
		t.Errorf("missing port: %+v", rr.ResolvedRefs)
	}
	// A route with an unresolved backend still serves its hostnames, with
	// the unavailable response.
	if b := s.Bindings[key("t1", "srv")]; b == nil || b.Backend.Resolved || len(b.Backend.Endpoints) != 0 {
		t.Errorf("unresolved binding = %+v", b)
	}
	delete(in.Services, key("t1", "srv"))
	s = Build(opts, in)
	if rr := s.Routes[key("t1", "srv")]; rr.ResolvedRefs.Reason != string(gwapiv1.RouteReasonBackendNotFound) || !rr.Parents[0].Accepted.Status {
		t.Errorf("missing service: %+v", rr)
	}
}

func TestProgrammedPendingAndWatermark(t *testing.T) {
	p := []gwapiv1.ParentReference{parent("gw", "java")}
	r := route("t1", "r", 0, p, "a.example.com")
	r.ResourceVersion = "42"
	r.Generation = 3
	other := route("t1", "other", 1, []gwapiv1.ParentReference{parent("nobody", "")}, "b.example.com")
	other.ResourceVersion = "77"
	s := Build(opts, baseInput(r, other))
	if !s.ProgrammedPending || s.RouteWatermark != 77 {
		t.Errorf("pending=%v watermark=%d", s.ProgrammedPending, s.RouteWatermark)
	}
	r.Status.Parents = []gatewayv1alpha1.RouteParentStatus{{
		ParentRef: p[0], ControllerName: controller,
		Conditions: []metav1.Condition{{Type: gatewayv1alpha1.RouteConditionProgrammed, Status: metav1.ConditionTrue, ObservedGeneration: 2}}}}
	if s := Build(opts, baseInput(r, other)); !s.ProgrammedPending {
		t.Error("an older observedGeneration is pending")
	}
	r.Status.Parents[0].Conditions[0].ObservedGeneration = 3
	if s := Build(opts, baseInput(r, other)); s.ProgrammedPending {
		t.Error("an acknowledged generation is not pending")
	}
	if _, ok := s.Routes[key("t1", "other")]; ok {
		t.Error("a route without served parents has a result")
	}
}

func TestBindingCarriesSpec(t *testing.T) {
	r := route("t1", "r", 0, []gwapiv1.ParentReference{parent("gw", "")}, "a.example.com")
	r.Spec.Drain = true
	r.Spec.ProxyProtocol = gatewayv1alpha1.ProxyProtocolV2
	r.Spec.Unavailable = &gatewayv1alpha1.UnavailableResponse{MOTD: "zzz", WakeOnJoin: true}
	r.Spec.ActivityReportInterval = &metav1.Duration{Duration: time.Minute}
	r.Status.Activity = &gatewayv1alpha1.RouteActivity{ReportSequence: 7}
	in := baseInput(r)
	b := Build(opts, in).Lookup(javaPort, "a.example.com")
	if b == nil || !b.Drain || b.ProxyProtocol != gatewayv1alpha1.ProxyProtocolV2 || b.Unavailable.MOTD != "zzz" ||
		!b.Unavailable.WakeOnJoin || b.ActivityInterval != time.Minute || b.ReportSequence != 7 || b.Route.UID != "t1/r" {
		t.Errorf("binding = %+v", b)
	}
	// A truncated PNG can match the CRD header check. Drop only the icon.
	in.Routes[0].Spec.Unavailable.JavaIcon = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAEAAAABACAAAAACPAi4C"
	if u := Build(opts, in).Lookup(javaPort, "a.example.com").Unavailable; u.JavaIcon != "" || u.MOTD != "zzz" {
		t.Errorf("invalid icon changed status: %+v", u)
	}
	// The snapshot does not alias the input.
	in.Routes[0].Spec.Unavailable.MOTD = "changed"
	if b.Unavailable.MOTD != "zzz" {
		t.Error("binding aliases the route spec")
	}
}
