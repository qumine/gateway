package routing

import (
	"cmp"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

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
	if len(allowed) == 0 {
		return Condition{false, string(gwapiv1.RouteReasonNotAllowedByListeners),
			cmp.Or(missingPort, "no listener allows MinecraftRoutes from this namespace")}, nil, nil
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
