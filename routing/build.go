package routing

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"image/png"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

// RouteKind is the route kind listeners of Minecraft protocols accept.
var RouteKind = gwapiv1.RouteGroupKind{
	Group: new(gwapiv1.Group(gatewayv1alpha1.GroupName)),
	Kind:  "MinecraftRoute",
}

// Options limits the Gateway API resources and listeners a replica can serve.
type Options struct {
	// ControllerName selects the GatewayClasses served.
	ControllerName gwapiv1.GatewayController
	// Gateway restricts the snapshot to one Gateway; nil serves all
	// Gateways of the classes.
	Gateway *types.NamespacedName
	// Bedrock reports whether the gateway has addresses to advertise to
	// Bedrock clients (--bedrock-advertise-addresses). Without them,
	// gateway.qumine.io/Bedrock listeners are not accepted.
	Bedrock bool
}

// Manages applies the same Gateway scope to route selection and status writes.
func (o Options) Manages(gw types.NamespacedName) bool {
	return o.Gateway == nil || *o.Gateway == gw
}

// Input is everything Build reads.
type Input struct {
	Classes  []gwapiv1.GatewayClass
	Gateways []gwapiv1.Gateway
	Routes   []gatewayv1alpha1.MinecraftRoute
	// Services and EndpointSlices referenced by routes, keyed by Service.
	Services        map[types.NamespacedName]*corev1.Service
	EndpointSlices  map[types.NamespacedName][]discoveryv1.EndpointSlice
	NamespaceLabels map[string]map[string]string
}

type gatewayState struct {
	res       *GatewayResult
	listeners []*listenerState
}

type listenerState struct {
	spec     *gwapiv1.Listener
	res      *ListenerResult
	table    *ListenerTable // nil unless serving
	from     gwapiv1.FromNamespaces
	selector labels.Selector
}

// Build computes a snapshot. It does not modify or keep its input.
func Build(opts Options, in Input) *Snapshot {
	return build(opts, in, validJavaIcon)
}

func build(opts Options, in Input, validIcon func(string) bool) *Snapshot {
	s := &Snapshot{
		Ports:    map[int32]*Port{},
		Classes:  map[string]*ClassResult{},
		Gateways: map[types.NamespacedName]*GatewayResult{},
	}
	for i := range in.Classes {
		c := &in.Classes[i]
		if c.Spec.ControllerName == opts.ControllerName {
			s.Classes[c.Name] = &ClassResult{Name: c.Name, Generation: c.Generation}
		}
	}

	var gateways []*gwapiv1.Gateway
	for i := range in.Gateways {
		g := &in.Gateways[i]
		key := types.NamespacedName{Namespace: g.Namespace, Name: g.Name}
		if s.Classes[string(g.Spec.GatewayClassName)] == nil || !opts.Manages(key) {
			continue
		}
		gateways = append(gateways, g)
	}
	slices.SortFunc(gateways, func(a, b *gwapiv1.Gateway) int { return olderFirst(&a.ObjectMeta, &b.ObjectMeta) })

	states := map[types.NamespacedName]*gatewayState{}
	for _, g := range gateways {
		st := buildGateway(opts, g, s.Ports)
		states[st.res.Key] = st
		s.Gateways[st.res.Key] = st.res
	}
	for _, p := range s.Ports {
		slices.SortStableFunc(p.Listeners, func(a, b *ListenerTable) int {
			return cmp.Compare(hostnameSpecificity(b.Hostname), hostnameSpecificity(a.Hostname))
		})
	}

	// Every route advances the replica barrier, including deletions and
	// routes outside this Gateway's scope. Only contenders need sorting.
	routes := make([]*gatewayv1alpha1.MinecraftRoute, 0, len(in.Routes))
	for i := range in.Routes {
		r := &in.Routes[i]
		if rv, err := strconv.ParseUint(r.ResourceVersion, 10, 64); err == nil && rv > s.RouteWatermark {
			s.RouteWatermark = rv
		}
		if r.DeletionTimestamp == nil && hasServedParent(r, states) {
			routes = append(routes, r)
		}
	}
	slices.SortFunc(routes, func(a, b *gatewayv1alpha1.MinecraftRoute) int {
		return olderFirst(&a.ObjectMeta, &b.ObjectMeta)
	})
	s.Routes = make(map[types.NamespacedName]*RouteResult, len(routes))
	s.Bindings = make(map[types.NamespacedName]*Binding, len(routes))
	for _, r := range routes {
		res, b := buildRoute(r, in, states, validIcon)
		key := types.NamespacedName{Namespace: r.Namespace, Name: r.Name}
		s.Routes[key] = res
		if b != nil {
			s.Bindings[key] = b
			for i := range res.Parents {
				p := &res.Parents[i]
				if len(p.Ports) > 0 {
					p.Backends = backendConditions(p.Ports, s.Ports, b)
				}
			}
		}
		if programmedPending(opts, r, res) {
			s.ProgrammedPending = true
		}
	}
	return s
}

func buildGateway(opts Options, g *gwapiv1.Gateway, ports map[int32]*Port) *gatewayState {
	key := types.NamespacedName{Namespace: g.Namespace, Name: g.Name}
	st := &gatewayState{res: &GatewayResult{Key: key, UID: g.UID, Class: string(g.Spec.GatewayClassName), Generation: g.Generation}}
	gatewayOK := true
	if len(g.Spec.Addresses) > 0 {
		gatewayOK = false
		st.res.Accepted = Condition{false, string(gwapiv1.GatewayReasonUnsupportedAddress),
			"spec.addresses is not supported; expose the gateway with a Service"}
	}
	st.listeners = listenerStates(opts, g)
	assignPorts(key, st.listeners, ports, gatewayOK)

	if gatewayOK {
		invalid := 0
		for _, ls := range st.listeners {
			if !ls.res.Accepted.Status || ls.res.Conflicted.Status {
				invalid++
			}
		}
		switch {
		case len(st.listeners) > 0 && invalid == len(st.listeners):
			st.res.Accepted = Condition{false, string(gwapiv1.GatewayReasonListenersNotValid), "no listener is valid"}
		case invalid > 0:
			st.res.Accepted = Condition{true, string(gwapiv1.GatewayReasonListenersNotValid),
				fmt.Sprintf("%d of %d listeners are not valid", invalid, len(st.listeners))}
		default:
			st.res.Accepted = Condition{true, string(gwapiv1.GatewayReasonAccepted), ""}
		}
	}
	for _, ls := range st.listeners {
		st.res.Listeners = append(st.res.Listeners, ls.res)
	}
	return st
}

func listenerStates(opts Options, g *gwapiv1.Gateway) []*listenerState {
	var out []*listenerState
	for i := range g.Spec.Listeners {
		l := &g.Spec.Listeners[i]
		ls := &listenerState{spec: l, res: &ListenerResult{Name: l.Name, Protocol: l.Protocol}}
		ls.res.ResolvedRefs = Condition{true, string(gwapiv1.ListenerReasonResolvedRefs), ""}
		ls.res.Conflicted = Condition{false, string(gwapiv1.ListenerReasonNoConflicts), ""}
		ls.res.Accepted = Condition{true, string(gwapiv1.ListenerReasonAccepted), ""}
		ls.res.Port = l.Port
		if l.Protocol != gatewayv1alpha1.ListenerProtocol && l.Protocol != gatewayv1alpha1.ListenerProtocolBedrock && l.Protocol != gatewayv1alpha1.ListenerProtocolVoice {
			ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonUnsupportedProtocol),
				fmt.Sprintf("protocol %q is not supported", l.Protocol)}
			ls.res.SupportedKinds = []gwapiv1.RouteGroupKind{}
			out = append(out, ls)
			continue
		}
		ls.res.SupportedKinds, ls.res.ResolvedRefs = supportedKinds(l)
		ls.from = gwapiv1.NamespacesFromSame
		if ar := l.AllowedRoutes; ar != nil && ar.Namespaces != nil {
			if ar.Namespaces.From != nil {
				ls.from = *ar.Namespaces.From
			}
			if ls.from == gwapiv1.NamespacesFromSelector {
				sel, err := metav1.LabelSelectorAsSelector(ar.Namespaces.Selector)
				switch {
				case ar.Namespaces.Selector == nil:
					err = errors.New("from is Selector but no selector is set")
				case err == nil:
					ls.selector = sel
				}
				if err != nil {
					ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonUnsupportedValue),
						fmt.Sprintf("invalid allowedRoutes.namespaces: %v", err)}
				}
			}
		}
		switch {
		case l.TLS != nil && l.Protocol == gatewayv1alpha1.ListenerProtocolBedrock:
			ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonUnsupportedValue),
				"listener certificateRefs are not supported: configure the gateway Bedrock TLS secret"}
		case l.TLS != nil:
			ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonUnsupportedValue),
				"tls is not supported: the gateway forwards Minecraft connections as they are"}
		case l.Protocol == gatewayv1alpha1.ListenerProtocolBedrock && !opts.Bedrock:
			// ICE candidates name IP addresses, which the gateway can't
			// learn from its Service.
			ls.res.Accepted = Condition{false, string(gwapiv1.GatewayReasonUnsupportedAddress),
				"set --bedrock-advertise-addresses to serve Bedrock listeners"}
		}
		out = append(out, ls)
	}
	return out
}

// The first accepted listener in spec order sets the port protocol and
// wins duplicate hostnames. Report conflicts even on a rejected Gateway.
// Ports claimed by an older Gateway cannot be reassigned.
func assignPorts(gw types.NamespacedName, listeners []*listenerState, ports map[int32]*Port, serve bool) {
	byPort := map[int32][]*listenerState{}
	for _, ls := range listeners {
		if ls.res.Accepted.Status {
			byPort[ls.res.Port] = append(byPort[ls.res.Port], ls)
		}
	}
	for pk, group := range byPort {
		proto := group[0].spec.Protocol
		owner := ports[pk]
		seen := map[string]bool{}
		for _, ls := range group {
			if ls.spec.Protocol != proto {
				ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonPortUnavailable),
					fmt.Sprintf("port %d is used by a %s listener of this Gateway", pk, proto)}
				continue
			}
			h := listenerHostname(ls.spec)
			if seen[h] {
				ls.res.Conflicted = Condition{true, string(gwapiv1.ListenerReasonHostnameConflict),
					fmt.Sprintf("another listener on port %d has the same hostname", pk)}
				continue
			}
			seen[h] = true
			if !serve {
				continue
			}
			if owner != nil {
				ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonPortUnavailable),
					fmt.Sprintf("port %d is used by Gateway %s", pk, owner.Gateway)}
				continue
			}
			if ports[pk] == nil {
				ports[pk] = &Port{Key: pk, Protocol: proto, Gateway: gw}
			}
			ls.table = newListenerTable(ls.spec.Name, h)
			ls.res.Serving = true
			ports[pk].Listeners = append(ports[pk].Listeners, ls.table)
		}
	}
}

func listenerHostname(l *gwapiv1.Listener) string {
	if l.Hostname == nil {
		return ""
	}
	return normalizeHostname(string(*l.Hostname))
}

// supportedKinds intersects a listener's allowedRoutes.kinds with RouteKind.
func supportedKinds(l *gwapiv1.Listener) ([]gwapiv1.RouteGroupKind, Condition) {
	ok := Condition{true, string(gwapiv1.ListenerReasonResolvedRefs), ""}
	if l.AllowedRoutes == nil || len(l.AllowedRoutes.Kinds) == 0 {
		return []gwapiv1.RouteGroupKind{RouteKind}, ok
	}
	out := []gwapiv1.RouteGroupKind{}
	var invalid []string
	for _, k := range l.AllowedRoutes.Kinds {
		if sameKind(k, RouteKind) {
			out = append(out, gwapiv1.RouteGroupKind{Group: new(groupOf(k)), Kind: k.Kind})
		} else {
			invalid = append(invalid, string(groupOf(k))+"/"+string(k.Kind))
		}
	}
	if len(invalid) > 0 {
		return out, Condition{false, string(gwapiv1.ListenerReasonInvalidRouteKinds),
			"unsupported route kinds: " + strings.Join(invalid, ", ")}
	}
	return out, ok
}

func groupOf(k gwapiv1.RouteGroupKind) gwapiv1.Group {
	if k.Group == nil {
		return gwapiv1.GroupName
	}
	return *k.Group
}

func sameKind(a, b gwapiv1.RouteGroupKind) bool {
	return groupOf(a) == groupOf(b) && a.Kind == b.Kind
}

func (ls *listenerState) allowsNamespace(gatewayNS, ns string, nsLabels map[string]map[string]string) bool {
	switch ls.from {
	case gwapiv1.NamespacesFromAll:
		return true
	case gwapiv1.NamespacesFromSame:
		return ns == gatewayNS
	case gwapiv1.NamespacesFromSelector:
		l, ok := nsLabels[ns]
		return ok && ls.selector != nil && ls.selector.Matches(labels.Set(l))
	}
	return false
}

// ParentGateway returns the Gateway a parentRef names, or false for other
// kinds.
func ParentGateway(ref gwapiv1.ParentReference, routeNamespace string) (types.NamespacedName, bool) {
	if (ref.Group != nil && *ref.Group != gwapiv1.GroupName) || (ref.Kind != nil && *ref.Kind != "Gateway") {
		return types.NamespacedName{}, false
	}
	ns := routeNamespace
	if ref.Namespace != nil && *ref.Namespace != "" {
		ns = string(*ref.Namespace)
	}
	return types.NamespacedName{Namespace: ns, Name: string(ref.Name)}, true
}

// SameParent reports whether two parentRefs of a route name the same
// attachment, with Gateway API defaults applied.
func SameParent(a, b gwapiv1.ParentReference, routeNamespace string) bool {
	ga, oka := ParentGateway(a, routeNamespace)
	gb, okb := ParentGateway(b, routeNamespace)
	return oka && okb && ga == gb && ptrValue(a.SectionName) == ptrValue(b.SectionName) && ptrValue(a.Port) == ptrValue(b.Port)
}

func validJavaIcon(icon string) bool {
	data, ok := strings.CutPrefix(icon, "data:image/png;base64,")
	if !ok || len(data) > 24576 {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 64 || cfg.Height != 64 {
		return false
	}
	_, err = png.Decode(bytes.NewReader(raw))
	return err == nil
}

func buildRoute(r *gatewayv1alpha1.MinecraftRoute, in Input, states map[types.NamespacedName]*gatewayState, validIcon func(string) bool) (*RouteResult, *Binding) {
	ref := RouteRef{Namespace: r.Namespace, Name: r.Name, UID: r.UID}
	backend := resolveBackend(r, in, r.Spec.BackendRef.Port, false)
	b := &Binding{
		Route: ref, Backend: backend,
		ProxyProtocol: r.Spec.ProxyProtocol, Unavailable: r.Spec.Unavailable.DeepCopy(), Drain: r.Spec.Drain,
	}
	if u := b.Unavailable; u != nil && u.JavaIcon != "" && !validIcon(u.JavaIcon) {
		u.JavaIcon = ""
	}
	if r.Spec.VoiceChatPort != 0 {
		b.Voice = resolveBackend(r, in, r.Spec.VoiceChatPort, true)
	}
	if r.Spec.BedrockPort != nil {
		b.Bedrock = resolveBackend(r, in, *r.Spec.BedrockPort, true)
	}
	if r.Spec.ActivityReportInterval != nil {
		b.ActivityInterval = r.Spec.ActivityReportInterval.Duration
	}
	if r.Status.Activity != nil {
		b.ReportSequence = r.Status.Activity.ReportSequence
	}
	res := &RouteResult{Route: ref, Generation: r.Generation}
	switch {
	case !backend.Resolved:
		res.ResolvedRefs = Condition{false, string(backend.Reason), backend.Message}
	case b.Voice != nil && !b.Voice.Resolved:
		res.ResolvedRefs = Condition{false, string(b.Voice.Reason), "voiceChatPort: " + b.Voice.Message}
	case b.Bedrock != nil && !b.Bedrock.Resolved:
		res.ResolvedRefs = Condition{false, string(b.Bedrock.Reason), "bedrockPort: " + b.Bedrock.Message}
	default:
		res.ResolvedRefs = Condition{true, string(gwapiv1.RouteReasonResolvedRefs), ""}
	}
	hostnames := make([]string, 0, len(r.Spec.Hostnames))
	for _, h := range r.Spec.Hostnames {
		hostnames = append(hostnames, normalizeHostname(string(h)))
	}

	served := false
	for _, pref := range r.Spec.ParentRefs {
		gwKey, ok := ParentGateway(pref, r.Namespace)
		if !ok {
			continue
		}
		st := states[gwKey]
		if st == nil {
			continue
		}
		pr := ParentResult{Ref: *pref.DeepCopy()}
		pr.Accepted, pr.Conflicted, pr.Ports = attach(r, hostnames, pref, st, in, b)
		served = served || len(pr.Ports) > 0
		res.Parents = append(res.Parents, pr)
	}
	if !served {
		b = nil
	}
	return res, b
}

// attach attaches a route to the listeners one parentRef selects, claiming
// its hostnames in their tables. It returns the ports that serve it.
func attach(r *gatewayv1alpha1.MinecraftRoute, hostnames []string, pref gwapiv1.ParentReference,
	st *gatewayState, in Input, b *Binding) (Condition, []gwapiv1.Hostname, []int32) {
	if !st.res.Accepted.Status && st.res.Accepted.Reason == string(gwapiv1.GatewayReasonUnsupportedAddress) {
		return Condition{false, string(gwapiv1.RouteReasonNoMatchingParent), "the Gateway is not accepted"}, nil, nil
	}
	if pref.Port != nil {
		return Condition{false, string(gwapiv1.RouteReasonUnsupportedValue), "parentRefs must select listeners by sectionName"}, nil, nil
	}
	var candidates []*listenerState
	for _, ls := range st.listeners {
		if pref.SectionName == nil || *pref.SectionName == ls.spec.Name {
			candidates = append(candidates, ls)
		}
	}
	if len(candidates) == 0 {
		return Condition{false, string(gwapiv1.RouteReasonNoMatchingParent),
			fmt.Sprintf("the Gateway has no listener named %q", ptrValue(pref.SectionName))}, nil, nil
	}
	var allowed []*listenerState
	missingPort := ""
	// Equal Service ports identify native Bedrock. Even an unscoped
	// parent must not send Java traffic to its HTTP signaling endpoint.
	native := r.Spec.BedrockPort != nil && r.Spec.BackendRef.Port == *r.Spec.BedrockPort
	for _, ls := range candidates {
		if native && ls.spec.Protocol == gatewayv1alpha1.ListenerProtocol {
			missingPort = "a native Bedrock route requires a Bedrock listener"
			continue
		}
		if ls.spec.Protocol == gatewayv1alpha1.ListenerProtocolBedrock && r.Spec.BedrockPort == nil {
			missingPort = gatewayv1alpha1.ListenerProtocolBedrock + " listeners only accept routes with bedrockPort"
			continue
		}
		if ls.spec.Protocol == gatewayv1alpha1.ListenerProtocolVoice && b.Voice == nil {
			missingPort = "SimpleVoiceChat listeners require voiceChatPort"
			continue
		}

		if len(ls.res.SupportedKinds) != 0 && ls.allowsNamespace(st.res.Key.Namespace, r.Namespace, in.NamespaceLabels) {
			allowed = append(allowed, ls)
			ls.res.AttachedRoutes++
		}
	}
	switch {
	case len(allowed) == 0 && missingPort != "":
		return Condition{false, string(gwapiv1.RouteReasonNotAllowedByListeners),
			missingPort}, nil, nil
	case len(allowed) == 0:
		return Condition{false, string(gwapiv1.RouteReasonNotAllowedByListeners),
			"no listener allows MinecraftRoutes from this namespace"}, nil, nil
	}

	matched, claimed := false, false
	var conflicted []gwapiv1.Hostname
	var ports []int32
	for _, ls := range allowed {
		lh := listenerHostname(ls.spec)
		for i, h := range hostnames {
			eff, ok := intersectHostnames(lh, h)
			if !ok {
				continue
			}
			matched = true
			if ls.table == nil {
				continue
			}
			switch owner := ls.table.owner(eff); {
			case owner == nil:
				ls.table.claim(eff, b)
			case owner != b:
				if !slices.Contains(conflicted, r.Spec.Hostnames[i]) {
					conflicted = append(conflicted, r.Spec.Hostnames[i])
				}
				continue
			}
			claimed = true
			if !st.covered(ls, eff) && !slices.Contains(ports, ls.res.Port) {
				ports = append(ports, ls.res.Port)
				if ls.spec.Protocol == gatewayv1alpha1.ListenerProtocolVoice {
					b.VoiceListeners = append(b.VoiceListeners, ls.res.Port)
				}
			}
		}
	}
	switch {
	case !matched:
		return Condition{false, string(gwapiv1.RouteReasonNoMatchingListenerHostname),
			"no hostname matches a listener hostname"}, nil, nil
	case !claimed && len(conflicted) > 0:
		return Condition{false, gatewayv1alpha1.RouteReasonHostnameConflict,
			"an older route already serves every hostname of this route"}, conflicted, nil
	}
	return Condition{true, string(gwapiv1.RouteReasonAccepted), ""}, conflicted, ports
}

// covered reports whether a more specific listener on ls's port matches
// every host h matches, so that lookup never reaches ls for them.
func (st *gatewayState) covered(ls *listenerState, h string) bool {
	for _, o := range st.listeners {
		if o.table == nil || o.res.Port != ls.res.Port ||
			hostnameSpecificity(o.table.Hostname) <= hostnameSpecificity(ls.table.Hostname) {
			continue
		}
		if in, ok := intersectHostnames(o.table.Hostname, h); ok && in == h {
			return true
		}
	}
	return false
}

func backendConditions(ports []int32, listeners map[int32]*Port, b *Binding) map[string]Condition {
	out := make(map[string]Condition)
	for _, k := range ports {
		switch listeners[k].Protocol {
		case gatewayv1alpha1.ListenerProtocol:
			out[gatewayv1alpha1.RouteConditionJavaBackendAvailable] = availability(b.Backend, b.Drain, len(b.Backend.Endpoints))
		case gatewayv1alpha1.ListenerProtocolBedrock:
			out[gatewayv1alpha1.RouteConditionBedrockBackendAvailable] = availability(b.Bedrock, b.Drain, len(b.Bedrock.Endpoints))
		case gatewayv1alpha1.ListenerProtocolVoice:
			out[gatewayv1alpha1.RouteConditionVoiceBackendAvailable] = voiceAvailability(b)
		}
	}
	return out
}

func voiceAvailability(b *Binding) Condition {
	if !b.Backend.Resolved {
		return availability(b.Backend, b.Drain, 0)
	}
	ready := 0
	for i := range b.Voice.Endpoints {
		if b.VoicePaired(i) {
			ready++
		}
	}
	return availability(b.Voice, b.Drain, ready)
}

func availability(backend *Backend, drain bool, ready int) Condition {
	switch {
	case drain:
		return Condition{false, "Drained", "the route is drained locally"}
	case !backend.Resolved:
		return Condition{false, "Unresolved", backend.Message}
	case ready == 0:
		return Condition{false, "NoReadyEndpoints", "no ready endpoints for this port"}
	default:
		return Condition{true, "Ready", fmt.Sprintf("ready endpoints: %d", ready)}
	}
}

// resolveBackend maps a Service port of the route's backend to the ready
// endpoints of the Service's EndpointSlices: over TCP for Java, over TCP
// (signaling) and UDP (in Media) for Bedrock and voice bridge ports.
func resolveBackend(r *gatewayv1alpha1.MinecraftRoute, in Input, port int32, pairedUDP bool) *Backend {
	key := types.NamespacedName{Namespace: r.Namespace, Name: r.Spec.BackendRef.Name}
	b := &Backend{}
	svc := in.Services[key]
	if svc == nil {
		b.Reason, b.Message = gwapiv1.RouteReasonBackendNotFound, fmt.Sprintf("Service %s not found", key.Name)
		return b
	}
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		b.Reason, b.Message = gwapiv1.RouteReasonUnsupportedProtocol, "ExternalName Services are not supported"
		return b
	}
	// Ports are unique by number and protocol: Query may share a Java
	// port's number over UDP.
	var tcp, udp *corev1.ServicePort
	other := false
	for i := range svc.Spec.Ports {
		p := &svc.Spec.Ports[i]
		if p.Port != port {
			continue
		}
		switch p.Protocol {
		case "", corev1.ProtocolTCP:
			tcp = cmp.Or(tcp, p)
		case corev1.ProtocolUDP:
			udp = cmp.Or(udp, p)
		}
		other = true
	}
	switch {
	case tcp == nil && other:
		b.Reason, b.Message = gwapiv1.RouteReasonUnsupportedProtocol, fmt.Sprintf("Service port %d is not TCP", port)
		return b
	case tcp == nil:
		b.Reason, b.Message = gwapiv1.RouteReasonBackendNotFound, fmt.Sprintf("Service %s has no port %d", key.Name, port)
		return b
	case pairedUDP && udp == nil:
		b.Reason, b.Message = gwapiv1.RouteReasonUnsupportedProtocol, fmt.Sprintf("Service port %d has no UDP port of that number", port)
		return b
	}
	b.Resolved = true
	type endpoint struct{ signaling, media netip.AddrPort }
	// Most worlds have a single ready game Pod. Keep that pair on the stack.
	eps := make([]endpoint, 0, 1)
	seen := map[netip.AddrPort]bool{}
	backendSlices := in.EndpointSlices[key]
	for i := range backendSlices {
		slice := &backendSlices[i]
		if slice.AddressType != discoveryv1.AddressTypeIPv4 && slice.AddressType != discoveryv1.AddressTypeIPv6 ||
			!ofService(slice, svc) {
			continue
		}
		target := targetPort(slice, tcp.Name, corev1.ProtocolTCP)
		var media int32
		if pairedUDP {
			media = targetPort(slice, udp.Name, corev1.ProtocolUDP)
		}
		if target == 0 || pairedUDP && media == 0 {
			continue
		}
		for j := range slice.Endpoints {
			ep := &slice.Endpoints[j]
			// A nil ready condition means ready.
			if (ep.Conditions.Ready != nil && !*ep.Conditions.Ready) || len(ep.Addresses) == 0 {
				continue
			}
			addr, err := netip.ParseAddr(ep.Addresses[0])
			if err != nil {
				continue
			}
			addr = addr.Unmap()
			e := endpoint{signaling: netip.AddrPortFrom(addr, uint16(target))}
			if pairedUDP {
				e.media = netip.AddrPortFrom(addr, uint16(media))
			}
			if len(eps) > 0 {
				if e.signaling == eps[0].signaling || seen[e.signaling] {
					continue
				}
				seen[e.signaling] = true
			}
			eps = append(eps, e)
		}
	}
	slices.SortFunc(eps, func(x, y endpoint) int { return x.signaling.Compare(y.signaling) })
	for _, e := range eps {
		b.Endpoints = append(b.Endpoints, e.signaling)
		if pairedUDP {
			b.Media = append(b.Media, e.media)
		}
	}
	return b
}

// targetPort returns the target port of a slice's port with a Service
// port's name and protocol, or 0.
func targetPort(slice *discoveryv1.EndpointSlice, name string, protocol corev1.Protocol) int32 {
	var target int32
	for _, p := range slice.Ports {
		proto := corev1.ProtocolTCP
		if p.Protocol != nil {
			proto = *p.Protocol
		}
		if ptrValue(p.Name) == name && proto == protocol && p.Port != nil {
			target = *p.Port
		}
	}
	if target <= 0 || target > 65535 {
		return 0
	}
	return target
}

// ofService reports whether a slice with the Service's name label belongs to
// svc. A slice that names a Service owner must name svc: after the Service
// was recreated, its predecessor's slices remain until garbage collection
// removes them. A slice without one is managed by hand.
func ofService(slice *discoveryv1.EndpointSlice, svc *corev1.Service) bool {
	owned := false
	for _, o := range slice.OwnerReferences {
		if o.APIVersion == "v1" && o.Kind == "Service" {
			if o.UID == svc.UID {
				return true
			}
			owned = true
		}
	}
	return !owned
}

// programmedPending reports whether a route's Programmed condition on any
// parent served here does not yet acknowledge its generation.
func programmedPending(opts Options, r *gatewayv1alpha1.MinecraftRoute, res *RouteResult) bool {
	for _, want := range res.Parents {
		found := false
		for _, have := range r.Status.Parents {
			if string(have.ControllerName) != string(opts.ControllerName) || !SameParent(have.ParentRef, want.Ref, r.Namespace) {
				continue
			}
			found = true
			c := meta.FindStatusCondition(have.Conditions, gatewayv1alpha1.RouteConditionProgrammed)
			if c == nil || c.ObservedGeneration != r.Generation {
				return true
			}
		}
		if !found {
			return true
		}
	}
	return false
}

func olderFirst(a, b *metav1.ObjectMeta) int {
	return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time),
		cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
}

func ptrValue[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
