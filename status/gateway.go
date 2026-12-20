package status

import (
	"context"
	"fmt"
	"slices"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/qumine/gateway/routing"
)

func (w *Writer) syncGateway(ctx context.Context, key types.NamespacedName) (time.Duration, error) {
	var g gwapiv1.Gateway
	if err := w.Cache.Get(ctx, key, &g); err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	snap := w.Dataplane.Snapshot()
	if snap == nil {
		return time.Second, nil
	}
	res := snap.Gateways[key]
	if res == nil {
		return 0, nil
	}
	if res.UID != g.UID || res.Generation != g.Generation {
		return time.Second, nil
	}
	// The snapshot can still show a class that now names another controller.
	if ours, err := w.ownsClass(ctx, res.Class); !ours || err != nil {
		return time.Second, err
	}
	if !w.Dataplane.Serving() {
		// Socket state means nothing until this replica serves.
		return time.Second, nil
	}
	binds := w.Dataplane.Binds()
	cond := func(conds *[]metav1.Condition, t string, ok bool, reason, msg string) {
		setCondition(conds, t, ok, reason, msg, g.Generation)
	}

	programmedListeners := 0
	var listeners []gwapiv1.ListenerStatus
	for _, lr := range res.Listeners {
		var conds []metav1.Condition
		for _, old := range g.Status.Listeners {
			if old.Name == lr.Name {
				conds = slices.Clone(old.Conditions)
			}
		}
		accepted := lr.Accepted
		bindErr, bound := binds[lr.Port]
		if lr.Serving && bound && bindErr != nil {
			accepted = routing.Condition{Status: false, Reason: string(gwapiv1.ListenerReasonPortUnavailable),
				Message: fmt.Sprintf("binding port %d: %v", lr.Port, bindErr)}
		}
		programmed := lr.Serving && bound && bindErr == nil
		if programmed {
			programmedListeners++
		}
		cond(&conds, string(gwapiv1.ListenerConditionAccepted), accepted.Status, accepted.Reason, accepted.Message)
		cond(&conds, string(gwapiv1.ListenerConditionResolvedRefs), lr.ResolvedRefs.Status, lr.ResolvedRefs.Reason, lr.ResolvedRefs.Message)
		cond(&conds, string(gwapiv1.ListenerConditionConflicted), lr.Conflicted.Status, lr.Conflicted.Reason, lr.Conflicted.Message)
		switch {
		case programmed:
			cond(&conds, string(gwapiv1.ListenerConditionProgrammed), true, string(gwapiv1.ListenerReasonProgrammed), "")
		case !accepted.Status || lr.Conflicted.Status:
			cond(&conds, string(gwapiv1.ListenerConditionProgrammed), false, string(gwapiv1.ListenerReasonInvalid), "the listener is not valid")
		default:
			cond(&conds, string(gwapiv1.ListenerConditionProgrammed), false, string(gwapiv1.ListenerReasonPending), "the listener socket is not open")
		}
		sortConditions(conds, listenerConditionOrder)
		listeners = append(listeners, gwapiv1.ListenerStatus{
			Name: lr.Name, SupportedKinds: lr.SupportedKinds, AttachedRoutes: lr.AttachedRoutes, Conditions: conds,
		})
	}

	conds := slices.Clone(g.Status.Conditions)
	cond(&conds, string(gwapiv1.GatewayConditionAccepted), res.Accepted.Status, res.Accepted.Reason, res.Accepted.Message)
	switch {
	case !res.Accepted.Status:
		cond(&conds, string(gwapiv1.GatewayConditionProgrammed), false, string(gwapiv1.GatewayReasonInvalid), "the Gateway is not accepted")
	case programmedListeners == 0:
		cond(&conds, string(gwapiv1.GatewayConditionProgrammed), false, string(gwapiv1.GatewayReasonPending), "no listener is programmed")
	default:
		cond(&conds, string(gwapiv1.GatewayConditionProgrammed), true, string(gwapiv1.GatewayReasonProgrammed), "")
	}
	if apiequality.Semantic.DeepEqual(conds, g.Status.Conditions) && apiequality.Semantic.DeepEqual(listeners, g.Status.Listeners) {
		return 0, nil
	}
	base := g.DeepCopy()
	g.Status.Conditions = conds
	g.Status.Listeners = listeners
	return 0, w.patchStatus(ctx, &g, base)
}

func (w *Writer) ownsClass(ctx context.Context, name string) (bool, error) {
	var c gwapiv1.GatewayClass
	if err := w.Cache.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return c.Spec.ControllerName == w.Options.ControllerName, nil
}

var listenerConditionOrder = []string{
	string(gwapiv1.ListenerConditionAccepted), string(gwapiv1.ListenerConditionProgrammed),
	string(gwapiv1.ListenerConditionResolvedRefs), string(gwapiv1.ListenerConditionConflicted),
}

func (w *Writer) syncClass(ctx context.Context, name string) error {
	snap := w.Dataplane.Snapshot()
	if snap == nil || snap.Classes[name] == nil {
		return nil
	}
	if w.Options.Gateway != nil {
		// A deployment for one Gateway only accepts that Gateway's class.
		served := false
		for _, g := range snap.Gateways {
			served = served || g.Class == name
		}
		if !served {
			return nil
		}
	}
	var c gwapiv1.GatewayClass
	if err := w.Cache.Get(ctx, types.NamespacedName{Name: name}, &c); err != nil {
		return client.IgnoreNotFound(err)
	}
	if c.Spec.ControllerName != w.Options.ControllerName {
		return nil
	}
	conds := slices.Clone(c.Status.Conditions)
	meta.SetStatusCondition(&conds, metav1.Condition{
		Type: string(gwapiv1.GatewayClassConditionStatusAccepted), Status: metav1.ConditionTrue,
		Reason: string(gwapiv1.GatewayClassReasonAccepted), Message: "handled by the QuMine gateway",
		ObservedGeneration: c.Generation,
	})
	if apiequality.Semantic.DeepEqual(conds, c.Status.Conditions) {
		return nil
	}
	base := c.DeepCopy()
	c.Status.Conditions = conds
	return w.patchStatus(ctx, &c, base)
}
