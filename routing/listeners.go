package routing

import (
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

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

func buildGateway(opts Options, g *gwapiv1.Gateway, ports map[int32]*Port) *gatewayState {
	key := client.ObjectKeyFromObject(g)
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
		ls := &listenerState{spec: l, res: &ListenerResult{Name: l.Name}}
		ls.res.ResolvedRefs = Condition{true, string(gwapiv1.ListenerReasonResolvedRefs), ""}
		ls.res.Conflicted = Condition{false, string(gwapiv1.ListenerReasonNoConflicts), ""}
		ls.res.Accepted = Condition{true, string(gwapiv1.ListenerReasonAccepted), ""}
		ls.res.Port = l.Port
		switch l.Protocol {
		case gatewayv1alpha1.ListenerProtocol, gatewayv1alpha1.ListenerProtocolBedrock, gatewayv1alpha1.ListenerProtocolVoice:
		default:
			ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonUnsupportedProtocol),
				fmt.Sprintf("protocol %q is not supported", l.Protocol)}
			ls.res.SupportedKinds = []gwapiv1.RouteGroupKind{}
			out = append(out, ls)
			continue
		}
		ls.res.SupportedKinds, ls.res.ResolvedRefs = supportedKinds(l)
		var err error
		if ls.from, ls.selector, err = allowedNamespaces(l); err != nil {
			ls.res.Accepted = Condition{false, string(gwapiv1.ListenerReasonUnsupportedValue),
				fmt.Sprintf("invalid allowedRoutes.namespaces: %v", err)}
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

// allowedNamespaces reads a listener's allowedRoutes.namespaces. The selector
// is set only for namespaces from Selector.
func allowedNamespaces(l *gwapiv1.Listener) (gwapiv1.FromNamespaces, labels.Selector, error) {
	if l.AllowedRoutes == nil || l.AllowedRoutes.Namespaces == nil || l.AllowedRoutes.Namespaces.From == nil {
		return gwapiv1.NamespacesFromSame, nil, nil
	}
	ns := l.AllowedRoutes.Namespaces
	if *ns.From != gwapiv1.NamespacesFromSelector {
		return *ns.From, nil, nil
	}
	if ns.Selector == nil {
		return *ns.From, nil, errors.New("from is Selector but no selector is set")
	}
	selector, err := metav1.LabelSelectorAsSelector(ns.Selector)
	return *ns.From, selector, err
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
				ports[pk] = &Port{Protocol: proto, Gateway: gw}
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
			out = append(out, RouteKind)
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
