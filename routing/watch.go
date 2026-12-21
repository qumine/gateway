package routing

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"maps"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"
)

const (
	backendServiceIndex = "spec.backendRef.name"
	sliceServiceIndex   = "metadata.labels." + discoveryv1.LabelServiceName
)

// IndexRoutes registers the watcher's field indexes. It must run before
// the cache starts.
func IndexRoutes(ctx context.Context, indexer client.FieldIndexer) error {
	if err := indexer.IndexField(ctx, &gatewayv1alpha1.MinecraftRoute{}, backendServiceIndex, func(o client.Object) []string {
		return []string{o.(*gatewayv1alpha1.MinecraftRoute).Spec.BackendRef.Name}
	}); err != nil {
		return err
	}
	// A label selector would scan every slice in the namespace once per Service.
	return indexer.IndexField(ctx, &discoveryv1.EndpointSlice{}, sliceServiceIndex, func(o client.Object) []string {
		return []string{o.GetLabels()[discoveryv1.LabelServiceName]}
	})
}

func namespaceMetadata() *metav1.PartialObjectMetadata {
	m := &metav1.PartialObjectMetadata{}
	m.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Namespace"))
	return m
}

// Watcher rebuilds the snapshot from the informer cache when a relevant
// object changes, and applies it.
type Watcher struct {
	cache cache.Cache
	opts  Options
	apply func(*Snapshot)
	log   *slog.Logger

	icons   map[[sha256.Size]byte]bool
	pending chan struct{}
	// waits takes a WaitForBuild's channel, closed once a snapshot whose
	// build started after the loop received it was applied.
	waits chan chan struct{}
}

// NewWatcher calls apply serially with immutable snapshots built from the supplied cache.
func NewWatcher(c cache.Cache, opts Options, apply func(*Snapshot), log *slog.Logger) *Watcher {
	return &Watcher{cache: c, opts: opts, apply: apply, log: log,
		pending: make(chan struct{}, 1), waits: make(chan chan struct{})}
}

func (t *Watcher) trigger() {
	select {
	case t.pending <- struct{}{}:
	default:
	}
}

// WaitForBuild waits until a snapshot whose build started after the call
// was applied.
func (t *Watcher) WaitForBuild(ctx context.Context) error {
	built := make(chan struct{})
	select {
	case t.waits <- built:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-built:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Start coalesces cache changes and services WaitForBuild barriers until cancellation.
func (t *Watcher) Start(ctx context.Context) error {
	if err := t.watch(ctx); err != nil {
		return err
	}
	if !t.cache.WaitForCacheSync(ctx) {
		return ctx.Err()
	}
	t.trigger()
	var waiting []chan struct{}
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case built := <-t.waits:
			waiting = append(waiting, built)
		case <-t.pending:
		case <-retry:
		}
		snap, err := t.build(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			t.log.Error("building routing snapshot", "err", err)
			retry = time.After(time.Second)
			continue
		}
		t.apply(snap)
		for _, built := range waiting {
			close(built)
		}
		waiting = nil
	}
}

func (t *Watcher) watch(ctx context.Context) error {
	always := func(client.Object) bool { return true }
	specChanged := func(before, after client.Object) bool { return before.GetGeneration() != after.GetGeneration() }
	referenced := func(o client.Object) bool {
		name := o.GetName()
		if _, isSlice := o.(*discoveryv1.EndpointSlice); isSlice {
			name = o.GetLabels()[discoveryv1.LabelServiceName]
		}
		var routes gatewayv1alpha1.MinecraftRouteList
		if err := t.cache.List(ctx, &routes, client.InNamespace(o.GetNamespace()),
			client.MatchingFields{backendServiceIndex: name}, client.Limit(1), client.UnsafeDisableDeepCopy); err != nil {
			return true
		}
		return len(routes.Items) > 0
	}
	labelsChanged := func(before, after client.Object) bool { return !maps.Equal(before.GetLabels(), after.GetLabels()) }
	watches := []struct {
		obj     client.Object
		filter  func(client.Object) bool
		changed func(before, after client.Object) bool
	}{
		// Every route change, status included, moves the watermark.
		{&gatewayv1alpha1.MinecraftRoute{}, always, nil},
		{&gwapiv1.Gateway{}, always, specChanged},
		{&gwapiv1.GatewayClass{}, always, specChanged},
		{&corev1.Service{}, referenced, nil},
		{&discoveryv1.EndpointSlice{}, referenced, nil},
		{namespaceMetadata(), always, labelsChanged},
	}
	for _, w := range watches {
		inf, err := t.cache.GetInformer(ctx, w.obj)
		if err != nil {
			return fmt.Errorf("watching %T: %w", w.obj, err)
		}
		filter, changed := w.filter, w.changed
		_, err = inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc: func(o any) {
				if obj, ok := o.(client.Object); ok && filter(obj) {
					t.trigger()
				}
			},
			UpdateFunc: func(oldObj, newObj any) {
				o, ok1 := oldObj.(client.Object)
				n, ok2 := newObj.(client.Object)
				if !ok1 || !ok2 || (changed != nil && !changed(o, n)) {
					return
				}
				if filter(n) || filter(o) {
					t.trigger()
				}
			},
			DeleteFunc: func(o any) {
				if d, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
					o = d.Obj
				}
				if obj, ok := o.(client.Object); !ok || filter(obj) {
					t.trigger()
				}
			},
		})
		if err != nil {
			return fmt.Errorf("watching %T: %w", w.obj, err)
		}
	}
	return nil
}

func (t *Watcher) build(ctx context.Context) (*Snapshot, error) {
	in, err := readInput(ctx, t.cache, t.opts, func(name string) client.ListOption {
		return client.MatchingFields{sliceServiceIndex: name}
	})
	if err != nil {
		return nil, err
	}
	return t.snapshot(*in), nil
}

// The watcher builds serially. Carry only validation results used in this
// snapshot forward, never route state or image data.
func (t *Watcher) snapshot(in Input) *Snapshot {
	const maxIcons = 4096
	next := make(map[[sha256.Size]byte]bool, len(t.icons))
	s := build(t.opts, in, func(icon string) bool {
		key := sha256.Sum256([]byte(icon))
		if valid, ok := next[key]; ok {
			return valid
		}
		valid, ok := t.icons[key]
		if !ok {
			valid = validJavaIcon(icon)
		}
		if len(next) < maxIcons {
			next[key] = valid
		}
		return valid
	})
	t.icons = next
	return s
}

// ReadInput collects Build inputs directly from the API server. The watcher's
// Service index is local to its cache, so use the equivalent label selector.
func ReadInput(ctx context.Context, reader client.Reader, opts Options) (*Input, error) {
	return readInput(ctx, reader, opts, func(name string) client.ListOption {
		return client.MatchingLabels{discoveryv1.LabelServiceName: name}
	})
}

func readInput(ctx context.Context, reader client.Reader, opts Options, selectSlices func(string) client.ListOption) (*Input, error) {
	var in Input
	var classes gwapiv1.GatewayClassList
	if err := reader.List(ctx, &classes, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("listing GatewayClasses: %w", err)
	}
	var gateways gwapiv1.GatewayList
	if err := reader.List(ctx, &gateways, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("listing Gateways: %w", err)
	}
	var routes gatewayv1alpha1.MinecraftRouteList
	if err := reader.List(ctx, &routes, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("listing MinecraftRoutes: %w", err)
	}
	var namespaces metav1.PartialObjectMetadataList
	namespaces.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("NamespaceList"))
	if err := reader.List(ctx, &namespaces, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("listing Namespaces: %w", err)
	}
	in.Classes, in.Gateways, in.Routes = classes.Items, gateways.Items, routes.Items
	in.NamespaceLabels = make(map[string]map[string]string, len(namespaces.Items))
	for _, ns := range namespaces.Items {
		in.NamespaceLabels[ns.Name] = ns.Labels
	}

	// Only routes with a parent served here need their backend.
	served := map[types.NamespacedName]struct{}{}
	ours := map[string]bool{}
	for _, c := range classes.Items {
		ours[c.Name] = c.Spec.ControllerName == opts.ControllerName
	}
	for _, g := range gateways.Items {
		key := types.NamespacedName{Namespace: g.Namespace, Name: g.Name}
		if ours[string(g.Spec.GatewayClassName)] && opts.Manages(key) {
			served[key] = struct{}{}
		}
	}
	in.Services = map[types.NamespacedName]*corev1.Service{}
	in.EndpointSlices = map[types.NamespacedName][]discoveryv1.EndpointSlice{}
	for i := range routes.Items {
		r := &routes.Items[i]
		if r.DeletionTimestamp != nil || !hasServedParent(r, served) {
			continue
		}
		key := types.NamespacedName{Namespace: r.Namespace, Name: r.Spec.BackendRef.Name}
		if _, done := in.Services[key]; done {
			continue
		}
		var svc corev1.Service
		switch err := reader.Get(ctx, key, &svc, client.UnsafeDisableDeepCopy); {
		case err == nil:
			in.Services[key] = &svc
		case client.IgnoreNotFound(err) != nil:
			return nil, fmt.Errorf("reading Service %s: %w", key, err)
		default:
			in.Services[key] = nil
			continue
		}
		var slices discoveryv1.EndpointSliceList
		if err := reader.List(ctx, &slices, client.InNamespace(key.Namespace),
			selectSlices(key.Name), client.UnsafeDisableDeepCopy); err != nil {
			return nil, fmt.Errorf("listing EndpointSlices of Service %s: %w", key, err)
		}
		in.EndpointSlices[key] = slices.Items
	}
	return &in, nil
}

func hasServedParent[T any](r *gatewayv1alpha1.MinecraftRoute, served map[types.NamespacedName]T) bool {
	for _, p := range r.Spec.ParentRefs {
		if gw, ok := ParentGateway(p, r.Namespace); ok {
			if _, found := served[gw]; found {
				return true
			}
		}
	}
	return false
}
