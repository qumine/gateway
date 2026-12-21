package activity

import (
	"slices"

	"k8s.io/apimachinery/pkg/types"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
	"github.com/qumine/gateway/routing"
)

// Pending reports belong to the applied generation and served listeners.
// Replacing this state leaves in-flight writes with their original scope.
type heartbeat struct {
	generation             int64
	served                 []types.NamespacedName
	report, reportBaseline int64
}

func (rc *routeCounter) syncHeartbeat(result *routing.RouteResult, baseline int64) {
	var h heartbeat
	if result != nil {
		h.generation = result.Generation
		for _, p := range result.Parents {
			key, ok := routing.ParentGateway(p.Ref, rc.ref.Namespace)
			if ok && len(p.Ports) > 0 && !slices.Contains(h.served, key) {
				h.served = append(h.served, key)
			}
		}
	}
	if h.generation != rc.generation || !slices.Equal(h.served, rc.served) {
		h.reportBaseline = baseline
		rc.heartbeat = &h
	}
}

func parents(r *gatewayv1alpha1.MinecraftRoute) []types.NamespacedName {
	var keys []types.NamespacedName
	for _, p := range r.Spec.ParentRefs {
		if k, ok := routing.ParentGateway(p, r.Namespace); ok && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func sequence(a *gatewayv1alpha1.RouteActivity, key types.NamespacedName) int64 {
	for _, g := range a.GatewayReports {
		if g.Namespace == key.Namespace && g.Name == key.Name {
			return g.ReportSequence
		}
	}
	return 0
}

// A report in another scope cannot discharge this replica's obligation.
func (h *heartbeat) covered(r *gatewayv1alpha1.MinecraftRoute) bool {
	if r == nil || r.Status.Activity == nil || r.Status.Activity.ReportSequence <= h.reportBaseline {
		return false
	}
	if len(parents(r)) > 1 {
		for _, k := range h.served {
			if sequence(r.Status.Activity, k) <= h.reportBaseline {
				return false
			}
		}
	}
	return true
}

// Rebuild in spec order on every attempt, preserving other Gateways' last
// reports from the optimistic read and dropping removed parents.
func (h *heartbeat) advance(r *gatewayv1alpha1.MinecraftRoute, report int64) {
	a := r.Status.Activity
	a.ReportSequence += report
	keys := parents(r)
	var reports []gatewayv1alpha1.GatewayReport
	if len(keys) > 1 {
		for _, k := range keys {
			seq := sequence(a, k)
			if report > 0 && slices.Contains(h.served, k) {
				seq = a.ReportSequence
			}
			if seq > 0 {
				reports = append(reports, gatewayv1alpha1.GatewayReport{Namespace: k.Namespace, Name: k.Name, ReportSequence: seq})
			}
		}
	}
	a.GatewayReports = reports
}
