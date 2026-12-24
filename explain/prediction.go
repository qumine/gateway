package explain

import (
	"fmt"
	"io"

	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
)

const voiceCaveat = "Hostname predicts listener attachment only. Voice UDP uses registrations. Live subscriptions, registrations and audio delivery are unknown. Voice never wakes or holds."

// Keep endpoint addresses and raw Kubernetes objects out of both formats.
type prediction struct {
	Host             string               `json:"host"`
	Protocol         gwapiv1.ProtocolType `json:"protocol"`
	Port             int32                `json:"port"`
	Scope            string               `json:"scope"`
	Bedrock          bool                 `json:"bedrockEnabled"`
	Result           string               `json:"result"`
	Diagnostics      []string             `json:"diagnostics,omitempty"`
	Gateway          string               `json:"gateway,omitempty"`
	OwnerProtocol    gwapiv1.ProtocolType `json:"ownerProtocol,omitempty"`
	Listener         gwapiv1.SectionName  `json:"listener,omitempty"`
	ListenerHostname string               `json:"listenerHostname,omitempty"`
	Route            string               `json:"route,omitempty"`
	Generation       int64                `json:"generation,omitempty"`
	Pattern          string               `json:"pattern,omitempty"`
	Backend          *backendPrediction   `json:"backend,omitempty"`
	Parents          []parentPrediction   `json:"parents,omitempty"`
	Replicas         *replicaEvidence     `json:"replicas,omitempty"`
	rv               string
}

type joinWaitPrediction struct {
	Requested string `json:"requested"`
	AdminCap  string `json:"adminCap"`
	Enabled   bool   `json:"enabled"`
	Effective string `json:"effective"`
}

type backendPrediction struct {
	JoinWait        *joinWaitPrediction          `json:"joinWait,omitempty"`
	Voice           *voicePrediction             `json:"voice,omitempty"`
	Service         string                       `json:"service"`
	Port            int32                        `json:"port"`
	Resolved        bool                         `json:"resolved"`
	Ready           int                          `json:"readyEndpoints"`
	Drain           bool                         `json:"drain"`
	Reason          gwapiv1.RouteConditionReason `json:"reason,omitempty"`
	Message         string                       `json:"message,omitempty"`
	WakeOnJoin      bool                         `json:"wakeOnJoin"`
	WakeOnDiscovery bool                         `json:"wakeOnDiscovery"`
	WakePolicy      string                       `json:"wakePolicy,omitempty"`
	Hold            string                       `json:"hold"`
}

type voicePrediction struct {
	BridgePairs  int    `json:"readyBridgePairs"`
	JavaPort     int32  `json:"javaPort"`
	JavaResolved bool   `json:"javaResolved"`
	JavaMessage  string `json:"javaMessage,omitempty"`
	JavaReady    int    `json:"javaReadyEndpoints"`
}

type parentPrediction struct {
	Ref                gwapiv1.ParentReference `json:"parentRef"`
	Programmed         string                  `json:"programmed,omitempty"`
	ObservedGeneration *int64                  `json:"observedGeneration"`
	Acknowledged       *bool                   `json:"acknowledged"`
}

func (d prediction) writeText(out io.Writer) {
	fmt.Fprintf(out, "Prediction for %s on %s port %d (scope %s)\n", d.Host, d.Protocol, d.Port, d.Scope)
	fmt.Fprintf(out, "Assumed Bedrock support=%t\n", d.Bedrock)
	if d.Gateway != "" {
		fmt.Fprintf(out, "Gateway %s owns port %d (%s)\n", d.Gateway, d.Port, d.OwnerProtocol)
	}
	if d.Listener != "" {
		fmt.Fprintf(out, "Most specific listener %s (hostname %s)\n", d.Listener, d.ListenerHostname)
	}
	for _, line := range d.Diagnostics {
		fmt.Fprintln(out, line)
	}
	switch d.Result {
	case "noServingListener":
		fmt.Fprintln(out, "No serving listener on this port in scope.")
	case "protocolMismatch":
		fmt.Fprintln(out, "Protocol mismatch")
	case "noMatchingListener":
		fmt.Fprintln(out, "No listener hostname matches")
	case "noMatchingRoute":
		fmt.Fprintln(out, "No matching route on this listener. No fallback to other listeners.")
	default:
		fmt.Fprintf(out, "MinecraftRoute %s generation %d matches %s\n", d.Route, d.Generation, d.Pattern)
		fmt.Fprintln(out, "Route precedence: exact hostname, then longest wildcard suffix. Older routes win ties.")
		d.Backend.writeText(out, d.Result)
		for _, p := range d.Parents {
			ref := p.Ref
			fmt.Fprintf(out, "Observed parent %s", ref.Name)
			if ref.SectionName != nil {
				fmt.Fprintf(out, " section=%s", *ref.SectionName)
			}
			if ref.Port != nil {
				fmt.Fprintf(out, " port=%d", *ref.Port)
			}
			if p.Acknowledged == nil {
				fmt.Fprintln(out, " Programmed missing, acknowledgement unknown")
			} else {
				fmt.Fprintf(out, " Programmed=%s observedGeneration=%d acknowledged=%t\n", p.Programmed, *p.ObservedGeneration, *p.Acknowledged)
			}
		}
	}
	if r := d.Replicas; r != nil {
		fmt.Fprintf(out, "Replica Leases in %s (%d): %s\n", r.Namespace, len(r.Items), r.Caveat)
		for _, l := range r.Items {
			fmt.Fprintf(out, "%s watermark=%s port=%s\n", l.Lease, l.Watermark, l.Port)
		}
	}
}

func (b backendPrediction) writeText(out io.Writer, result string) {
	if v := b.Voice; v != nil {
		fmt.Fprintf(out, "Voice bridge Service %s:%d resolved=%t ready TCP/UDP pairs=%d drain=%t\n", b.Service, b.Port, b.Resolved, v.BridgePairs, b.Drain)
		if !b.Resolved {
			fmt.Fprintln(out, b.Reason, b.Message)
		}
		fmt.Fprintf(out, "Java port %d resolved=%t ready endpoints=%d\n", v.JavaPort, v.JavaResolved, v.JavaReady)
		if !v.JavaResolved {
			fmt.Fprintln(out, v.JavaMessage)
		}
		fmt.Fprintf(out, "Bridge pairs sharing a ready Java address=%d\n", b.Ready)
		if result == "unavailable" {
			fmt.Fprintln(out, "Unavailable for voice subscriptions")
		} else {
			fmt.Fprintln(out, "Eligible for voice subscriptions (reachability untested)")
		}
		return
	}
	fmt.Fprintf(out, "Service %s:%d resolved=%t ready endpoints=%d drain=%t\n", b.Service, b.Port, b.Resolved, b.Ready, b.Drain)
	if !b.Resolved {
		fmt.Fprintln(out, b.Reason, b.Message)
	}
	if result == "unavailable" {
		fmt.Fprintln(out, "Unavailable for new connections")
	} else {
		fmt.Fprintln(out, "Eligible for forwarding (reachability untested)")
	}
	if w := b.JoinWait; w != nil {
		fmt.Fprintf(out, "If unavailable (%s): wake on join=%t discovery=%t\n", b.WakePolicy, b.WakeOnJoin, b.WakeOnDiscovery)
		fmt.Fprintf(out, "Join POST wait requested=%s admin cap=%s enabled=%t effective=%s (subject to capacity)\n", w.Requested, w.AdminCap, w.Enabled, w.Effective)
	} else {
		fmt.Fprintf(out, "If unavailable: wake on login/transfer=%t, status ping never wakes, hold=%s (subject to client support and capacity)\n", b.WakeOnJoin, b.Hold)
	}
}
