package status

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/replica"
)

var ackDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
	Name:    "qumine_gateway_route_ack_duration_seconds",
	Help:    "Time from first observing a route generation to confirming all live replicas applied it.",
	Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 15, 30, 60, 120, 300},
})

func init() { metrics.Registry.MustRegister(ackDuration) }

// genObservation is when the writer first saw a route generation, and at
// which resourceVersion: the change that produced it, or a later one.
type genObservation struct {
	recorded   bool
	generation int64
	rv         uint64
	at         time.Time
}

// leaseObservation is the last change of a replica Lease the writer saw,
// and when. It outlives the Lease: its replica may serve until the deadline
// of that renewal, or of one the writer missed before the Lease was gone.
type leaseObservation struct {
	resourceVersion string
	at              time.Time
	duration        time.Duration // zero: none
	watermark       string
	open            map[int32]bool // nil for a legacy Lease with no socket report
	gone            bool           // deleted or absent when the list was read
}

func (o leaseObservation) liveAt(t time.Time) bool {
	return o.duration > 0 && t.Sub(o.at) <= o.duration+replica.StopMargin
}

type leaseSnapshot struct {
	fetchedAt time.Time
	items     []coordinationv1.Lease
}

// ackState is what the Programmed acknowledgement compares: when each route
// generation was first seen, when each replica Lease last changed, and the
// last Lease list read from the API server.
type ackState struct {
	mu       sync.Mutex
	gens     map[types.UID]genObservation
	leaseObs map[string]leaseObservation
	leases   *leaseSnapshot
	// unseenUntil ends the time in which a replica whose Lease was deleted
	// before the writer watched may still serve.
	unseenUntil time.Time
	// leaseEvents counts Lease events: a list read across one may be older
	// than it.
	leaseEvents uint64
}

func (a *ackState) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gens = map[types.UID]genObservation{}
	a.leaseObs = map[string]leaseObservation{}
	a.leases = nil
	a.unseenUntil = time.Time{}
}

// watching is called once the Lease watch is set up: Leases deleted before
// it were never seen, so nothing is acknowledged until their replicas'
// last renewals ran out.
func (a *ackState) watching(leaseDuration time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.unseenUntil = time.Now().Add(leaseDuration + replica.StopMargin)
}

// observeRoute records the first resourceVersion seen for each route
// generation. A route's events arrive in order, so this is the change that
// produced the generation, or a later change when the writer started after
// it, which only makes the comparison stricter.
func (a *ackState) observeRoute(r *gatewayv1alpha1.MinecraftRoute) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.observeRouteLocked(r)
}

func (a *ackState) observeRouteLocked(r *gatewayv1alpha1.MinecraftRoute) {
	if r.DeletionTimestamp != nil {
		return
	}
	if g, ok := a.gens[r.UID]; ok && g.generation >= r.Generation {
		return
	}
	rv, err := strconv.ParseUint(r.ResourceVersion, 10, 64)
	if err != nil {
		return
	}
	a.gens[r.UID] = genObservation{generation: r.Generation, rv: rv, at: time.Now()}
}

func (a *ackState) forgetRoute(uid types.UID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.gens, uid)
}

// generation returns the observation of the route's generation, observing
// it now if the informer has not delivered it yet.
func (a *ackState) generation(r *gatewayv1alpha1.MinecraftRoute) (genObservation, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if obs, ok := a.gens[r.UID]; ok && obs.generation == r.Generation {
		return obs, true
	}
	a.observeRouteLocked(r)
	obs, ok := a.gens[r.UID]
	return obs, ok && obs.generation == r.Generation
}

// leaseChanged records a Lease event (l is nil when the object is not a
// Lease); the last Lease list no longer counts.
func (a *ackState) leaseChanged(l *coordinationv1.Lease, deleted bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l != nil {
		a.observeLeaseLocked(l)
		if deleted {
			a.goneLocked(l.Name, time.Now())
		}
	}
	a.leaseEvents++
	a.leases = nil
}

// observeLeaseLocked records when this writer saw a Lease change, by its own
// clock: liveness never compares clocks across replicas.
func (a *ackState) observeLeaseLocked(l *coordinationv1.Lease) {
	if o, ok := a.leaseObs[l.Name]; ok && !newer(l.ResourceVersion, o.resourceVersion) {
		return
	}
	o := leaseObservation{resourceVersion: l.ResourceVersion, at: time.Now(), watermark: l.Annotations[replica.AnnotationWatermark]}
	if d := l.Spec.LeaseDurationSeconds; d != nil {
		o.duration = time.Duration(*d) * time.Second
	}
	if ports, reported := l.Annotations[replica.AnnotationOpenPorts]; reported {
		o.open = make(map[int32]bool)
		for s := range strings.SplitSeq(ports, ",") {
			if port, err := strconv.ParseUint(s, 10, 16); err == nil && port != 0 {
				o.open[int32(port)] = true
			}
		}
	}
	a.leaseObs[l.Name] = o
}

// routeBinds keeps only sockets confirmed by the writer and each live
// peer that reports binds. Use the local result directly on the writer,
// whose own Lease can lag a successful retry.
func (w *Writer) routeBinds() map[int32]error {
	// Remember every state used for a status write. A list can see a
	// transient failure and its recovery before the watch catches up.
	w.mu.Lock()
	defer w.mu.Unlock()
	binds := maps.Clone(w.Dataplane.Binds())
	w.acks.mu.Lock()

	now := time.Now()
	for name, o := range w.acks.leaseObs {
		if name == w.LeaseName || o.open == nil || !o.liveAt(now) {
			continue
		}
		for port := range binds {
			if !o.open[port] {
				delete(binds, port)
			}
		}
	}
	w.acks.mu.Unlock()
	if w.queue != nil && !maps.Equal(w.binds, binds) {
		w.socketsChanged(w.queue, w.binds, binds)
		w.binds = binds
	}
	return binds
}

// listedAfter returns the last Lease list if its read started after t.
func (a *ackState) listedAfter(t time.Time) ([]coordinationv1.Lease, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.leases != nil && a.leases.fetchedAt.After(t) {
		return a.leases.items, true
	}
	return nil, false
}

func (a *ackState) eventCount() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.leaseEvents
}

// goneLocked records that a Lease was deleted or missing from a list at t.
// Its replica may have renewed unseen just before, so it counts for a full
// duration from the first time the writer found it gone.
func (a *ackState) goneLocked(name string, t time.Time) {
	if o, ok := a.leaseObs[name]; ok && !o.gone {
		o.gone, o.at = true, t
		a.leaseObs[name] = o
	}
}

// listed records a Lease list read after events Lease events. A Lease seen
// before the read started and missing from it is gone.
func (a *ackState) listed(start time.Time, events uint64, items []coordinationv1.Lease) {
	a.mu.Lock()
	defer a.mu.Unlock()
	present := make(map[string]bool, len(items))
	for i := range items {
		a.observeLeaseLocked(&items[i])
		present[items[i].Name] = true
	}
	now := time.Now()
	for name, o := range a.leaseObs {
		if !present[name] && !o.at.After(start) {
			a.goneLocked(name, now)
		}
	}
	if a.leaseEvents == events {
		a.leases = &leaseSnapshot{fetchedAt: start, items: items}
	}
}

// newer reports whether Lease resourceVersion a is newer than b. They are
// etcd revisions; ones that do not parse count as newer when they differ.
func newer(a, b string) bool {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	if errA != nil || errB != nil {
		return a != b
	}
	return x > y
}

// acknowledged reports whether every live replica applied the route's
// current generation.
func (w *Writer) acknowledged(ctx context.Context, r *gatewayv1alpha1.MinecraftRoute) (bool, error) {
	obs, ok := w.acks.generation(r)
	if !ok {
		return false, nil
	}
	leases, cached := w.acks.listedAfter(obs.at)
	at := time.Now()
	for {
		if !cached {
			var err error
			if leases, at, err = w.listLeases(ctx); err != nil {
				return false, err
			}
		}
		ack, skipped := w.acks.applied(leases, obs.rv, at, !cached)
		if !ack || !skipped || !cached {
			if ack && !obs.recorded {
				w.acks.recordAck(r)
			}
			return ack, nil
		}
		// A stalled Lease watch makes a renewing replica look expired, or
		// a recreated Lease look absent, so only a fresh read, judged at its
		// start, may leave one out.
		cached = false
	}
}

// Status retries and later Lease events can confirm the same generation again.
func (a *ackState) recordAck(r *gatewayv1alpha1.MinecraftRoute) {
	a.mu.Lock()
	defer a.mu.Unlock()
	obs, ok := a.gens[r.UID]
	if !ok || obs.generation != r.Generation || obs.recorded {
		return
	}
	obs.recorded = true
	a.gens[r.UID] = obs
	ackDuration.Observe(time.Since(obs.at).Seconds())
}

// applied reports whether every replica live at t applied rv, and whether
// it left out a Lease that was not live. A Lease is live while the writer
// saw it change within its duration; a gone one counts for a duration from
// when the writer saw it gone, and is forgotten only on a fresh list.
func (a *ackState) applied(leases []coordinationv1.Lease, rv uint64, t time.Time, fresh bool) (ok, skipped bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !t.After(a.unseenUntil) {
		return false, false
	}
	listed := make(map[string]bool, len(leases))
	for i := range leases {
		l := &leases[i]
		listed[l.Name] = true
		if o, ok := a.leaseObs[l.Name]; ok && o.duration > 0 && !o.liveAt(t) {
			skipped = true
			continue
		}
		if !reached(l.Annotations[replica.AnnotationWatermark], rv) {
			return false, skipped
		}
	}
	for name, o := range a.leaseObs {
		switch {
		case listed[name]:
		case !o.liveAt(t):
			skipped = true
			if fresh {
				delete(a.leaseObs, name)
			}
		case !reached(o.watermark, rv):
			return false, skipped
		}
	}
	return true, skipped
}

func reached(watermark string, rv uint64) bool {
	wm, err := strconv.ParseUint(watermark, 10, 64)
	return err == nil && wm >= rv
}

// listLeases reads the scope's replica Leases from the API server and
// returns them with the time the read started.
func (w *Writer) listLeases(ctx context.Context) ([]coordinationv1.Lease, time.Time, error) {
	start := time.Now()
	events := w.acks.eventCount()
	var list coordinationv1.LeaseList
	if err := w.APIReader.List(ctx, &list, client.InNamespace(w.LeaseNamespace),
		client.MatchingLabels{replica.LabelReplicaScope: w.Scope.Hash}); err != nil {
		return nil, start, fmt.Errorf("listing replica Leases: %w", err)
	}
	w.acks.listed(start, events, list.Items)
	return list.Items, start, nil
}
