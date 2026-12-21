// Package status writes the status of the routes, Gateways and
// GatewayClasses a deployment serves, from its elected replica, including
// the Programmed acknowledgement of route generations.
package status

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/dataplane"
	"github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
)

type statusKind int

const (
	kindRoute statusKind = iota
	kindGateway
	kindClass
)

type statusKey struct {
	kind statusKind
	types.NamespacedName
}

// Writer writes route, Gateway and GatewayClass status on the elected
// replica (Run). Programmed at generation N waits until every live replica
// Lease, listed after the writer first saw N, has a watermark at or above
// that resourceVersion.
type Writer struct {
	Client    client.Client
	Cache     cache.Cache
	APIReader client.Reader
	Options   routing.Options
	Dataplane *dataplane.Dataplane
	// LeaseNamespace and Scope select the replica Leases.
	LeaseNamespace string
	LeaseName      string
	Scope          replica.Scope
	// ReplicaLeaseDuration is how long a replica may serve after its last
	// renewal, also when its Lease is deleted before the writer starts.
	ReplicaLeaseDuration time.Duration
	// WriteFailures counts failed writes including retries, WatchFailures the
	// failures to start watching for them; nil counts none.
	WriteFailures, WatchFailures prometheus.Counter
	Log                          *slog.Logger

	acks ackState
	// Only the status worker accesses this map. A conflict consumes a
	// retry without logging, so the queue's retry count cannot replace it.
	logged map[statusKey]metav1.StatusReason

	mu      sync.Mutex
	queue   workqueue.TypedRateLimitingInterface[statusKey]
	pending map[types.NamespacedName]bool
	binds   map[int32]error // last route socket state, including peers
}

// Most rebuilds only advance activity counters. Compare the fields used
// for route status directly instead of walking each parent via reflection.
func sameRouteStatus(a, b *routing.RouteResult) bool {
	return a != nil && a.Route == b.Route && a.Generation == b.Generation &&
		a.ResolvedRefs == b.ResolvedRefs && slices.EqualFunc(a.Parents, b.Parents, func(x, y routing.ParentResult) bool {
		return maps.Equal(x.Backends, y.Backends) && x.Accepted == y.Accepted && slices.Equal(x.Ports, y.Ports) &&
			slices.Equal(x.Conflicted, y.Conflicted) && routing.SameParent(x.Ref, y.Ref, a.Route.Namespace)
	})
}

// SnapshotApplied takes each applied snapshot: it queues objects whose
// desired status changed, and routes waiting for an acknowledgement.
func (w *Writer) SnapshotApplied(prev, next *routing.Snapshot) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.queue == nil || next == nil {
		return
	}
	if prev == nil {
		prev = &routing.Snapshot{}
	}
	for k, r := range next.Routes {
		if !sameRouteStatus(prev.Routes[k], r) {
			w.queue.Add(statusKey{kindRoute, k})
		}
	}
	for k := range prev.Routes {
		if next.Routes[k] == nil {
			w.queue.Add(statusKey{kindRoute, k})
		}
	}
	for k, g := range next.Gateways {
		pg := prev.Gateways[k]
		if !reflect.DeepEqual(pg, g) {
			w.queue.Add(statusKey{kindGateway, k})
		}
		if pg == nil || pg.Class != g.Class {
			// Serving one Gateway, the writer accepts only its class.
			w.queue.Add(statusKey{kindClass, types.NamespacedName{Name: g.Class}})
		}
	}
	for k, c := range next.Classes {
		if !reflect.DeepEqual(prev.Classes[k], c) {
			w.queue.Add(statusKey{kindClass, types.NamespacedName{Name: k}})
		}
	}
	for k := range w.pending {
		w.queue.Add(statusKey{kindRoute, k})
	}
}

// socketsChanged queues routes served on a port whose
// socket opened or closed, or whose first bind result it sees.
func (w *Writer) socketsChanged(q workqueue.TypedRateLimitingInterface[statusKey], prev, next map[int32]error) {
	s := w.Dataplane.Snapshot()
	if s == nil {
		return
	}
	changed := func(pk int32) bool {
		was, seen := prev[pk]
		is, sees := next[pk]
		return seen != sees || (was == nil) != (is == nil)
	}
	for k, r := range s.Routes {
		if slices.ContainsFunc(r.Parents, func(p routing.ParentResult) bool { return slices.ContainsFunc(p.Ports, changed) }) {
			q.Add(statusKey{kindRoute, k})
		}
	}
}

// Run writes status until ctx ends (leadership is lost).
func (w *Writer) Run(ctx context.Context) {
	q := workqueue.NewTypedRateLimitingQueueWithConfig(
		workqueue.NewTypedItemExponentialFailureRateLimiter[statusKey](50*time.Millisecond, 10*time.Second),
		workqueue.TypedRateLimitingQueueConfig[statusKey]{Name: "status"})
	w.acks.reset()
	w.logged = nil

	w.mu.Lock()
	w.queue = q
	w.binds = w.Dataplane.Binds()
	w.pending = map[types.NamespacedName]bool{}
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.queue = nil
		w.mu.Unlock()
		q.ShutDown()
	}()

	regs, err := w.watch(ctx, q)
	defer func() {
		for _, r := range regs {
			_ = r.inf.RemoveEventHandler(r.reg)
		}
	}()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		w.Log.Error("watching for status", "err", err)
		if w.WatchFailures != nil {
			w.WatchFailures.Inc()
		}
		return
	}
	w.acks.watching(w.ReplicaLeaseDuration)
	go func() {
		// Socket state changes without informer events.
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				q.ShutDown()
				return
			case <-w.Dataplane.Changed():
			case <-t.C:
			}
			w.routeBinds()
			// Gateway listener conditions use local binds, even if a peer masks a change.
			if s := w.Dataplane.Snapshot(); s != nil {
				for k := range s.Gateways {
					q.Add(statusKey{kindGateway, k})
				}
			}
		}
	}()
	for w.next(ctx, q) {
	}
}

type registration struct {
	inf cache.Informer
	reg toolscache.ResourceEventHandlerRegistration
}

func (w *Writer) watch(ctx context.Context, q workqueue.TypedRateLimitingInterface[statusKey]) ([]registration, error) {
	var regs []registration
	add := func(obj client.Object, h toolscache.ResourceEventHandler) error {
		inf, err := w.Cache.GetInformer(ctx, obj)
		if err != nil {
			return fmt.Errorf("watching %T: %w", obj, err)
		}
		reg, err := inf.AddEventHandler(h)
		if err != nil {
			return fmt.Errorf("watching %T: %w", obj, err)
		}
		regs = append(regs, registration{inf, reg})
		return nil
	}
	enqueue := func(kind statusKind, observe func(o client.Object, deleted bool)) toolscache.ResourceEventHandler {
		handle := func(o any, deleted bool) {
			if d, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
				o = d.Obj
			}
			obj, ok := o.(client.Object)
			if !ok {
				return
			}
			if observe != nil {
				observe(obj, deleted)
			}
			q.Add(statusKey{kind, types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()}})
		}
		return toolscache.ResourceEventHandlerFuncs{
			AddFunc:    func(o any) { handle(o, false) },
			UpdateFunc: func(_, n any) { handle(n, false) },
			DeleteFunc: func(o any) { handle(o, true) },
		}
	}
	observeRoute := func(o client.Object, deleted bool) {
		if deleted {
			w.acks.forgetRoute(o.GetUID())
			return
		}
		if r, ok := o.(*gatewayv1alpha1.MinecraftRoute); ok {
			w.acks.observeRoute(r)
		}
	}
	if err := add(&gatewayv1alpha1.MinecraftRoute{}, enqueue(kindRoute, observeRoute)); err != nil {
		return regs, err
	}
	if err := add(&gwapiv1.Gateway{}, enqueue(kindGateway, nil)); err != nil {
		return regs, err
	}
	if err := add(&gwapiv1.GatewayClass{}, enqueue(kindClass, nil)); err != nil {
		return regs, err
	}
	leaseChanged := func(o any, deleted bool) {
		if d, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
			o = d.Obj
		}
		l, _ := o.(*coordinationv1.Lease)
		w.acks.leaseChanged(l, deleted)
		w.routeBinds()
		w.mu.Lock()
		for k := range w.pending {
			q.Add(statusKey{kindRoute, k})
		}
		w.mu.Unlock()
	}
	err := add(&coordinationv1.Lease{}, toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { leaseChanged(o, false) },
		UpdateFunc: func(_, n any) { leaseChanged(n, false) },
		DeleteFunc: func(o any) { leaseChanged(o, true) },
	})
	return regs, err
}

func (w *Writer) next(ctx context.Context, q workqueue.TypedRateLimitingInterface[statusKey]) bool {
	k, shutdown := q.Get()
	if shutdown {
		return false
	}
	defer q.Done(k)
	var requeue time.Duration
	var err error
	switch k.kind {
	case kindRoute:
		requeue, err = w.syncRoute(ctx, k.NamespacedName)
	case kindGateway:
		requeue, err = w.syncGateway(ctx, k.NamespacedName)
	case kindClass:
		err = w.syncClass(ctx, k.Name)
	}
	if err != nil {
		if !apierrors.IsConflict(err) && ctx.Err() == nil {
			reason := apierrors.ReasonForError(err)
			if prev, ok := w.logged[k]; !ok || prev != reason {
				if w.logged == nil {
					w.logged = make(map[statusKey]metav1.StatusReason)
				}
				w.logged[k] = reason
				w.Log.Error("writing status", "kind", [...]string{"route", "gateway", "class"}[k.kind], "object", k.String(), "err", err)
			}
			if w.WriteFailures != nil {
				w.WriteFailures.Inc()
			}
		}
		q.AddRateLimited(k)
	} else {
		delete(w.logged, k)
		q.Forget(k)
		if requeue > 0 {
			q.AddAfter(k, requeue)
		}
	}
	return true
}

func truncate(s string) string {
	const maxMessage = 1024
	if len(s) <= maxMessage {
		return s
	}
	return strings.ToValidUTF8(s[:maxMessage], "")
}

func setCondition(conds *[]metav1.Condition, t string, ok bool, reason, msg string, gen int64) {
	s := metav1.ConditionFalse
	if ok {
		s = metav1.ConditionTrue
	}
	meta.SetStatusCondition(conds, metav1.Condition{Type: t, Status: s, Reason: reason, Message: truncate(msg), ObservedGeneration: gen})
}

// sortConditions puts conditions in a stable order, so an unchanged status
// compares equal.
func sortConditions(cs []metav1.Condition, order []string) {
	idx := func(t string) int {
		if i := slices.Index(order, t); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(cs, func(a, b metav1.Condition) int { return idx(a.Type) - idx(b.Type) })
}

// patchStatus writes obj's status over base with optimistic concurrency. It
// patches a copy: the client decodes the answer into the object it is given,
// and the desired status shares memory with the snapshot.
func (w *Writer) patchStatus(ctx context.Context, obj, base client.Object) error {
	return w.Client.Status().Patch(ctx, obj.DeepCopyObject().(client.Object),
		client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}
