// Package replica keeps this replica's Lease: it publishes the watermark of
// the snapshot the data plane applied and gates serving.
package replica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/routing"
)

// Labels and annotations on replica Leases.
const (
	LabelReplicaScope   = "gateway.qumine.io/replica-scope"
	AnnotationScope     = "gateway.qumine.io/scope"
	AnnotationActivity  = "gateway.qumine.io/unreported-activity"
	AnnotationOpenPorts = "gateway.qumine.io/open-listener-ports"
	AnnotationWatermark = "gateway.qumine.io/applied-route-resource-version"
)

// Scope identifies the replicas that serve the same Gateways and elect one
// status writer among themselves.
type Scope struct {
	Name string // "<namespace>/<name>" of the one Gateway served, or "*"
	Hash string // label-safe digest of Name
}

// ScopeFor returns the scope of a process serving gw (nil: all Gateways).
func ScopeFor(gw *types.NamespacedName) Scope {
	name := "*"
	if gw != nil {
		name = gw.String()
	}
	sum := sha256.Sum256([]byte(name))
	return Scope{Name: name, Hash: hex.EncodeToString(sum[:])[:16]}
}

// ElectionLeaseName is shared by replicas that compete to write the same status.
func (s Scope) ElectionLeaseName() string { return "qumine-gateway-" + s.Hash }

// LeaseName identifies one serving replica independently of the elected writer.
func LeaseName(identity string) string { return "qumine-gateway-replica-" + identity }

// releaseTimeout bounds the Lease delete when the replica stops.
const releaseTimeout = 5 * time.Second

// StopMargin is the margin on each side of a replica Lease's duration: the
// replica stops serving that long before it, and the status writer ignores
// the Lease only that long after it.
const StopMargin = time.Second

// Replica renews this replica's Lease with the watermark of the applied
// snapshot. The data plane serves only while the Lease is live and resumes
// only after a barrier, so the status writer never misses a replica that
// serves stale routes.
type Replica struct {
	opts   Options
	notify chan struct{}
}

// Options binds a replica identity and renewal schedule to a single routing scope.
type Options struct {
	Client        client.Client
	APIReader     client.Reader
	Cache         client.Reader
	Namespace     string
	Identity      string
	PodUID        types.UID
	Scope         Scope
	LeaseDuration time.Duration
	RenewInterval time.Duration
	Dataplane     Dataplane
	// Binds returns the latest listener results for route status.
	Binds func() map[int32]error
	// UnreportedActivity supplies a bounded hint for peer counter writers.
	UnreportedActivity func() string
	// Builds is the watcher; the barrier waits for its next snapshot.
	Builds interface {
		WaitForBuild(ctx context.Context) error
	}
	Log *slog.Logger
}

// Dataplane is the data plane whose snapshot the Lease publishes and whose
// serving it gates.
type Dataplane interface {
	Snapshot() *routing.Snapshot
	// SetServing serves until the given deadline; zero stops serving. The
	// data plane stops at the deadline on its own.
	SetServing(until time.Time)
}

// state is the Lease state Run owns.
type state struct {
	lease *coordinationv1.Lease // as last written; nil to read it again
	// deadline is when the data plane stops serving unless a renewal moves
	// it; zero while it does not serve.
	deadline  time.Time
	renewedAt time.Time // start of the last successful write
	published uint64
	lastWrite time.Time
}

// New starts with no serving lease. Run must renew and clear the cache barrier first.
func New(opts Options) *Replica { return &Replica{opts: opts, notify: make(chan struct{}, 1)} }

// SnapshotApplied publishes a snapshot with a pending Programmed
// acknowledgement at once instead of with the next renewal.
func (r *Replica) SnapshotApplied(_, next *routing.Snapshot) {
	if next != nil && next.ProgrammedPending {
		select {
		case r.notify <- struct{}{}:
		default:
		}
	}
}

// stopAfter is when, after a renewal started, the replica stops serving
// unless it renewed again: before the status writer ignores its Lease.
func (r *Replica) stopAfter() time.Duration { return r.opts.LeaseDuration - StopMargin }

// Run keeps renewing through transient API failures and withdraws the replica on cancellation.
func (r *Replica) Run(ctx context.Context) error {
	var st state
	for {
		if err := r.renew(ctx, &st, time.Now()); err != nil {
			if ctx.Err() != nil {
				break
			}
			r.opts.Log.Error("renewing replica lease", "err", err)
		} else if st.deadline.IsZero() {
			if err := r.barrier(ctx); err != nil {
				if ctx.Err() != nil {
					break
				}
				r.opts.Log.Error("waiting for the cache to catch up", "err", err)
			} else {
				r.serve(&st)
			}
		}
		if !r.wait(ctx, &st) {
			break
		}
	}
	r.stop(ctx, &st)
	return nil
}

// wait returns at the next renewal, or sooner when a pending
// acknowledgement needs the watermark published, and false when ctx ends.
func (r *Replica) wait(ctx context.Context, st *state) bool {
	timer := time.NewTimer(r.opts.RenewInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case <-r.notify:
			s := r.opts.Dataplane.Snapshot()
			if s == nil || s.RouteWatermark <= st.published {
				continue
			}
			// Coalesce bursts of route changes.
			if delay := 100*time.Millisecond - time.Since(st.lastWrite); delay > 0 {
				select {
				case <-ctx.Done():
					return false
				case <-time.After(delay):
				}
			}
			return true
		}
	}
}

// serve starts serving while the Lease is live. Lookups stop at the
// deadline, also when it passes during the switch.
func (r *Replica) serve(st *state) {
	if deadline := st.renewedAt.Add(r.stopAfter()); time.Now().Before(deadline) {
		st.deadline = deadline
		r.opts.Dataplane.SetServing(deadline)
	}
}

func (r *Replica) renew(ctx context.Context, st *state, start time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, r.opts.RenewInterval)
	defer cancel()
	var watermark uint64
	if s := r.opts.Dataplane.Snapshot(); s != nil {
		watermark = s.RouteWatermark
	}
	cur := st.lease
	if cur == nil {
		cur = &coordinationv1.Lease{}
		key := types.NamespacedName{Namespace: r.opts.Namespace, Name: LeaseName(r.opts.Identity)}
		err := r.opts.APIReader.Get(ctx, key, cur)
		if apierrors.IsNotFound(err) {
			cur = nil
		} else if err != nil {
			return fmt.Errorf("reading Lease %s: %w", key, err)
		}
	}
	lease := r.desiredLease(cur, watermark, start)
	var err error
	if cur == nil {
		err = r.opts.Client.Create(ctx, lease)
	} else {
		err = r.opts.Client.Update(ctx, lease)
	}
	if err != nil {
		if apierrors.IsConflict(err) || apierrors.IsNotFound(err) || apierrors.IsAlreadyExists(err) {
			st.lease = nil // read it again next time
		}
		return fmt.Errorf("writing Lease %s/%s: %w", lease.Namespace, lease.Name, err)
	}
	// A write that landed after the deadline, and a new Lease that replaces
	// one the status writer may have stopped waiting for, resume serving
	// only after a barrier.
	switch {
	case st.deadline.IsZero():
	case cur == nil:
		r.opts.Log.Warn("replica lease was recreated; no longer serving new connections until the cache caught up")
		st.deadline = time.Time{}
		r.opts.Dataplane.SetServing(time.Time{})
	case !time.Now().Before(st.deadline):
		r.opts.Log.Warn("replica lease renewed after it expired; serving new connections again once the cache caught up")
		st.deadline = time.Time{}
		r.opts.Dataplane.SetServing(time.Time{})
	default:
		st.deadline = start.Add(r.stopAfter())
		r.opts.Dataplane.SetServing(st.deadline)
	}
	st.lease = lease
	st.published = watermark
	st.lastWrite = time.Now()
	st.renewedAt = start
	return nil
}

func openPorts(binds map[int32]error) string {
	var ports []int32
	for port, err := range binds {
		if err == nil {
			ports = append(ports, port)
		}
	}
	slices.Sort(ports)
	var b strings.Builder
	for i, port := range ports {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(int(port)))
	}
	return b.String()
}

func (r *Replica) desiredLease(cur *coordinationv1.Lease, watermark uint64, now time.Time) *coordinationv1.Lease {
	lease := &coordinationv1.Lease{}
	if cur != nil {
		lease = cur.DeepCopy()
	}
	lease.Namespace, lease.Name = r.opts.Namespace, LeaseName(r.opts.Identity)
	if lease.Labels == nil {
		lease.Labels = map[string]string{}
	}
	lease.Labels[LabelReplicaScope] = r.opts.Scope.Hash
	lease.Labels["app.kubernetes.io/name"] = "qumine-gateway"
	if lease.Annotations == nil {
		lease.Annotations = map[string]string{}
	}
	lease.Annotations[AnnotationScope] = r.opts.Scope.Name
	lease.Annotations[AnnotationWatermark] = strconv.FormatUint(watermark, 10)
	delete(lease.Annotations, AnnotationActivity)
	delete(lease.Annotations, AnnotationOpenPorts)
	if r.opts.Binds != nil {
		lease.Annotations[AnnotationOpenPorts] = openPorts(r.opts.Binds())
		// A very large listener set must never prevent renewal. An empty
		// report confirms no sockets, unlike an absent legacy annotation.
		if validation.ValidateAnnotationsSize(lease.Annotations) != nil {
			lease.Annotations[AnnotationOpenPorts] = ""
			if validation.ValidateAnnotationsSize(lease.Annotations) != nil {
				delete(lease.Annotations, AnnotationOpenPorts)
			}
		}
	}
	if r.opts.UnreportedActivity != nil {
		if hint := r.opts.UnreportedActivity(); hint != "" {
			lease.Annotations[AnnotationActivity] = hint
			// Never let the optional hint make a serving Lease too large.
			if validation.ValidateAnnotationsSize(lease.Annotations) != nil {
				lease.Annotations[AnnotationActivity] = "*"
				if validation.ValidateAnnotationsSize(lease.Annotations) != nil {
					delete(lease.Annotations, AnnotationActivity)
				}
			}
		}
	}
	if r.opts.PodUID != "" && len(lease.OwnerReferences) == 0 {
		// The Pod owns its Lease, so a deleted Pod leaves none behind.
		lease.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: "v1", Kind: "Pod", Name: r.opts.Identity, UID: r.opts.PodUID,
		}}
	}
	t := metav1.NewMicroTime(now)
	lease.Spec.HolderIdentity = new(r.opts.Identity)
	lease.Spec.LeaseDurationSeconds = new(int32(r.opts.LeaseDuration / time.Second))
	lease.Spec.RenewTime = &t
	if lease.Spec.AcquireTime == nil {
		lease.Spec.AcquireTime = &t
	}
	return lease
}

// barrier waits until the cache holds every route change made before the
// Lease write that preceded it, then for a snapshot built after that:
// serving requires a snapshot of a cache that caught up.
func (r *Replica) barrier(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*r.opts.RenewInterval)
	defer cancel()
	want, listRV, err := r.listRoutes(ctx)
	if err != nil {
		return err
	}
	for relists := 0; ; {
		var cached gatewayv1alpha1.MinecraftRouteList
		if err := r.opts.Cache.List(ctx, &cached, client.UnsafeDisableDeepCopy); err != nil {
			return fmt.Errorf("listing cached MinecraftRoutes: %w", err)
		}
		ok, missing, err := covers(cached.Items, want, listRV)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cache did not catch up with resourceVersion %d: %w", listRV, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
		// The cache cannot tell a listed route deleted since from one not
		// delivered yet; a new list no longer has a deleted one.
		if missing && relists < maxRelists {
			relists++
			if want, listRV, err = r.listRoutes(ctx); err != nil {
				return err
			}
		}
	}
	return r.opts.Builds.WaitForBuild(ctx)
}

// maxRelists bounds the API lists a barrier adds while its cache lags.
const maxRelists = 3

func (r *Replica) listRoutes(ctx context.Context) (want map[types.UID]uint64, listRV uint64, err error) {
	var fresh gatewayv1alpha1.MinecraftRouteList
	if err = r.opts.APIReader.List(ctx, &fresh); err != nil {
		return nil, 0, fmt.Errorf("listing MinecraftRoutes: %w", err)
	}
	if listRV, err = strconv.ParseUint(fresh.ResourceVersion, 10, 64); err != nil {
		return nil, 0, fmt.Errorf("list resourceVersion %q is not a number: %w", fresh.ResourceVersion, err)
	}
	want = make(map[types.UID]uint64, len(fresh.Items))
	for _, it := range fresh.Items {
		rv, err := strconv.ParseUint(it.ResourceVersion, 10, 64)
		if err != nil {
			return nil, 0, fmt.Errorf("resourceVersion %q of MinecraftRoute %s/%s is not a number: %w",
				it.ResourceVersion, it.Namespace, it.Name, err)
		}
		want[it.UID] = rv
	}
	return want, listRV, nil
}

// covers reports whether a cached route list reflects at least a fresh list
// (every listed route at the same or a newer version, no unlisted route
// unless created after it), and if not, whether listed routes it lacks are
// all that is behind.
func covers(cached []gatewayv1alpha1.MinecraftRoute, want map[types.UID]uint64, listRV uint64) (ok, missing bool, err error) {
	seen := 0
	for _, it := range cached {
		rv, err := strconv.ParseUint(it.ResourceVersion, 10, 64)
		if err != nil {
			return false, false, fmt.Errorf("cached resourceVersion %q of MinecraftRoute %s/%s is not a number: %w",
				it.ResourceVersion, it.Namespace, it.Name, err)
		}
		if w, listed := want[it.UID]; listed {
			if rv < w {
				return false, false, nil
			}
			seen++
		} else if rv <= listRV {
			return false, false, nil
		}
	}
	return seen == len(want), seen < len(want), nil
}

// stop ends serving and deletes the Lease, within releaseTimeout of ctx
// ending. The status writer still waits for this replica, if it lagged,
// until its last renewal ran out.
func (r *Replica) stop(ctx context.Context, st *state) {
	r.opts.Dataplane.SetServing(time.Time{})
	if st.lease == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := r.opts.Client.Delete(ctx, st.lease, client.Preconditions{UID: new(st.lease.UID)}); client.IgnoreNotFound(err) != nil {
		r.opts.Log.Error("deleting replica lease", "err", err)
	}
}
