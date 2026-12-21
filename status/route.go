package status

import (
	"context"
	"slices"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/routing"
)

// Condition reasons of the Programmed route condition.
const (
	ReasonProgrammed    = "Programmed"
	ReasonNotProgrammed = "NotProgrammed"
)

func (w *Writer) syncRoute(ctx context.Context, key types.NamespacedName) (time.Duration, error) {
	var r gatewayv1alpha1.MinecraftRoute
	if err := w.Cache.Get(ctx, key, &r); err != nil || r.DeletionTimestamp != nil {
		w.mu.Lock()
		delete(w.pending, key)
		w.mu.Unlock()
		return 0, client.IgnoreNotFound(err)
	}
	snap := w.Dataplane.Snapshot()
	if snap == nil {
		return time.Second, nil
	}
	res := snap.Routes[key]
	if res != nil && (res.Route.UID != r.UID || res.Generation != r.Generation) {
		// The snapshot has not caught up with this route; its apply
		// queues the route again.
		return time.Second, nil
	}

	ack := false
	if res != nil {
		var err error
		if ack, err = w.acknowledged(ctx, &r); err != nil {
			return 0, err
		}
	}
	w.mu.Lock()
	if res != nil && !ack {
		w.pending[key] = true
	} else {
		delete(w.pending, key)
	}
	w.mu.Unlock()
	parents := w.desiredParents(&r, res, ack, w.Dataplane.Binds())

	if !apiequality.Semantic.DeepEqual(parents, r.Status.Parents) {
		base := r.DeepCopy()
		r.Status.Parents = parents
		if err := w.patchStatus(ctx, &r, base); err != nil {
			return 0, err
		}
	}
	if res != nil && !ack {
		return time.Second, nil
	}
	return 0, nil
}

// desiredParents merges this gateway's entries into a route's parents,
// replacing its own in place and keeping other controllers' and
// deployments' entries, so deployments sharing a route do not reorder each
// other. A parent is Programmed only while one of its ports is open.
func (w *Writer) desiredParents(r *gatewayv1alpha1.MinecraftRoute, res *routing.RouteResult, ack bool,
	binds map[int32]error) []gatewayv1alpha1.RouteParentStatus {
	ours := string(w.Options.ControllerName)
	var want []routing.ParentResult
	if res != nil {
		want = slices.Clone(res.Parents)
	}
	var out []gatewayv1alpha1.RouteParentStatus
	for _, p := range r.Status.Parents {
		gw, ok := routing.ParentGateway(p.ParentRef, r.Namespace)
		if string(p.ControllerName) != ours || !ok || !w.Options.Manages(gw) {
			out = append(out, *p.DeepCopy())
			continue
		}
		i := slices.IndexFunc(want, func(pr routing.ParentResult) bool {
			return routing.SameParent(p.ParentRef, pr.Ref, r.Namespace)
		})
		if i < 0 {
			continue // no longer a parent here
		}
		out = append(out, w.parentEntry(r, res, want[i], p.Conditions, ack, binds))
		want = slices.Delete(want, i, i+1)
	}
	for _, pr := range want {
		out = append(out, w.parentEntry(r, res, pr, nil, ack, binds))
	}
	return out
}

func (w *Writer) parentEntry(r *gatewayv1alpha1.MinecraftRoute, res *routing.RouteResult, pr routing.ParentResult,
	had []metav1.Condition, ack bool, binds map[int32]error) gatewayv1alpha1.RouteParentStatus {
	var conds []metav1.Condition
	for _, c := range had {
		if slices.Contains(routeConditionOrder, c.Type) {
			conds = append(conds, c)
		}
	}
	set := func(t string, ok bool, reason, msg string) { setCondition(&conds, t, ok, reason, msg, r.Generation) }
	set(string(gwapiv1.RouteConditionAccepted), pr.Accepted.Status, pr.Accepted.Reason, pr.Accepted.Message)
	set(string(gwapiv1.RouteConditionResolvedRefs), res.ResolvedRefs.Status, res.ResolvedRefs.Reason, res.ResolvedRefs.Message)
	if pr.Accepted.Status && len(pr.Conflicted) > 0 {
		hs := make([]string, len(pr.Conflicted))
		for i, h := range pr.Conflicted {
			hs[i] = string(h)
		}
		set(string(gwapiv1.RouteConditionPartiallyInvalid), true, gatewayv1alpha1.RouteReasonHostnameConflict,
			"an older route already serves "+strings.Join(hs, ", "))
	} else {
		meta.RemoveStatusCondition(&conds, string(gwapiv1.RouteConditionPartiallyInvalid))
	}
	for _, typ := range backendConditionTypes {
		if c, ok := pr.Backends[typ]; ok {
			set(typ, c.Status, c.Reason, c.Message)
		} else {
			meta.RemoveStatusCondition(&conds, typ)
		}
	}
	if ack {
		served := slices.ContainsFunc(pr.Ports, func(k int32) bool {
			err, bound := binds[k]
			return bound && err == nil
		})
		reason, msg := ReasonProgrammed, "every gateway replica serves this generation"
		switch {
		case len(pr.Ports) == 0:
			reason, msg = ReasonNotProgrammed, "every gateway replica applied this generation; it is not served on this parent"
		case !served:
			reason, msg = ReasonNotProgrammed, "every gateway replica applied this generation; no listener socket that serves it on this parent is open"
		}
		set(gatewayv1alpha1.RouteConditionProgrammed, served, reason, msg)
	}
	// Without an acknowledgement, a Programmed condition of an earlier
	// generation stays as it is.
	sortConditions(conds, routeConditionOrder)
	return gatewayv1alpha1.RouteParentStatus{
		ParentRef: pr.Ref, ControllerName: w.Options.ControllerName, Conditions: conds,
		ConflictedHostnames: slices.Clone(pr.Conflicted),
	}
}

var backendConditionTypes = []string{
	gatewayv1alpha1.RouteConditionJavaBackendAvailable,
	gatewayv1alpha1.RouteConditionBedrockBackendAvailable,
	gatewayv1alpha1.RouteConditionVoiceBackendAvailable,
}

var routeConditionOrder = append([]string{
	string(gwapiv1.RouteConditionAccepted), string(gwapiv1.RouteConditionResolvedRefs),
	string(gwapiv1.RouteConditionPartiallyInvalid), gatewayv1alpha1.RouteConditionProgrammed,
}, backendConditionTypes...)
