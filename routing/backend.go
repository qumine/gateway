package routing

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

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
	tcp, udp, found := servicePorts(svc, port)
	switch {
	case tcp == nil && found:
		b.Reason, b.Message = gwapiv1.RouteReasonUnsupportedProtocol, fmt.Sprintf("Service port %d is not TCP", port)
		return b
	case tcp == nil:
		b.Reason, b.Message = gwapiv1.RouteReasonBackendNotFound, fmt.Sprintf("Service %s has no port %d", key.Name, port)
		return b
	case pairedUDP && udp == nil:
		b.Reason, b.Message = gwapiv1.RouteReasonUnsupportedProtocol, fmt.Sprintf("Service port %d has no UDP port of that number", port)
		return b
	}
	if !pairedUDP {
		udp = nil
	}
	b.Resolved = true
	b.Endpoints, b.Media = readyEndpoints(svc, in.EndpointSlices[key], tcp, udp)
	return b
}

// servicePorts returns the TCP and UDP ports of a Service with a number, and
// whether it has any port of that number. Ports are unique by number and
// protocol: Query may share a Java port's number over UDP.
func servicePorts(svc *corev1.Service, port int32) (tcp, udp *corev1.ServicePort, found bool) {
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
		found = true
	}
	return tcp, udp, found
}

// readyEndpoints returns the distinct ready targets of a Service's TCP port,
// sorted, and with udp their UDP targets at the same indexes. A slice must
// have every port asked for.
func readyEndpoints(svc *corev1.Service, endpointSlices []discoveryv1.EndpointSlice, tcp, udp *corev1.ServicePort) (endpoints, media []netip.AddrPort) {
	type pair struct{ tcp, udp netip.AddrPort }
	// Most worlds have a single ready game Pod. Keep that pair on the stack.
	pairs := make([]pair, 0, 1)
	seen := map[netip.AddrPort]bool{}
	for i := range endpointSlices {
		slice := &endpointSlices[i]
		if slice.AddressType != discoveryv1.AddressTypeIPv4 && slice.AddressType != discoveryv1.AddressTypeIPv6 ||
			!ofService(slice, svc) {
			continue
		}
		tcpTarget := targetPort(slice, tcp.Name, corev1.ProtocolTCP)
		var udpTarget int32
		if udp != nil {
			udpTarget = targetPort(slice, udp.Name, corev1.ProtocolUDP)
		}
		if tcpTarget == 0 || udp != nil && udpTarget == 0 {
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
			p := pair{tcp: netip.AddrPortFrom(addr, uint16(tcpTarget))}
			if udp != nil {
				p.udp = netip.AddrPortFrom(addr, uint16(udpTarget))
			}
			if len(pairs) > 0 {
				if p.tcp == pairs[0].tcp || seen[p.tcp] {
					continue
				}
				seen[p.tcp] = true
			}
			pairs = append(pairs, p)
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int { return a.tcp.Compare(b.tcp) })
	for _, p := range pairs {
		endpoints = append(endpoints, p.tcp)
		if udp != nil {
			media = append(media, p.udp)
		}
	}
	return endpoints, media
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
