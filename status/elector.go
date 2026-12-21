package status

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	coordinationclient "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// Elector runs a function while this replica holds the scope's leader
// Lease. Unlike controller-runtime manager leader election, losing the Lease does not
// exit the process: the data plane keeps serving its players and the
// replica campaigns again.
type Elector struct {
	// Leases lets the gateway link only the typed election client.
	Leases coordinationclient.LeasesGetter
	// Clientset is used when Leases is nil.
	Clientset     kubernetes.Interface
	Namespace     string
	Name          string
	Identity      string
	LeaseDuration time.Duration
	RenewDeadline time.Duration
	RetryPeriod   time.Duration
	// Disabled runs Lead without an election.
	Disabled bool
	Lead     func(ctx context.Context)
	Log      *slog.Logger
}

// Start campaigns until ctx ends. A term ends when Lead returns, so a status
// writer that failed to start releases the Lease and campaigns again.
func (e *Elector) Start(ctx context.Context) error {
	for {
		if e.Disabled {
			e.Lead(ctx)
		} else if err := e.term(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(e.RetryPeriod):
		}
	}
}

func (e *Elector) term(ctx context.Context) error {
	ctx, end := context.WithCancel(ctx)
	defer end()
	l := &leadership{end: end, done: make(chan struct{}), lead: func(lctx context.Context) {
		e.Log.Info("became the status writer")
		e.Lead(lctx)
	}}
	leases := e.Leases
	if leases == nil {
		leases = e.Clientset.CoordinationV1()
	}
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: e.Namespace, Name: e.Name},
		Client:     leases,
		LockConfig: resourcelock.ResourceLockConfig{Identity: e.Identity},
	}
	// Not ReleaseOnCancel: client-go releases inside Run, before it cancels
	// the writer's context, so a peer could write beside the writer.
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock:          lock,
		LeaseDuration: e.LeaseDuration,
		RenewDeadline: e.RenewDeadline,
		RetryPeriod:   e.RetryPeriod,
		Name:          e.Name,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: l.run,
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return fmt.Errorf("creating the leader elector: %w", err)
	}
	le.Run(ctx)
	if l.close() {
		e.Log.Info("no longer the status writer")
	}
	e.release(ctx, lock)
	return nil
}

// release hands the Lease to a peer at once, as ReleaseOnCancel would, if
// this replica still holds it.
func (e *Elector) release(ctx context.Context, lock resourcelock.Interface) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.RenewDeadline)
	defer cancel()
	rec, _, err := lock.Get(ctx)
	if err != nil || rec.HolderIdentity != e.Identity {
		return
	}
	now := metav1.Now()
	err = lock.Update(ctx, resourcelock.LeaderElectionRecord{
		LeaderTransitions: rec.LeaderTransitions, LeaseDurationSeconds: 1, RenewTime: now, AcquireTime: now,
	})
	if err != nil {
		e.Log.Error("releasing the leader Lease", "err", err)
	}
}

// leadership runs Lead for one term. client-go starts OnStartedLeading in a
// goroutine that may run after Run returned, so a closed term starts no
// Lead, and closing waits for one that started.
type leadership struct {
	lead func(context.Context)
	end  context.CancelFunc
	done chan struct{}

	mu      sync.Mutex
	started bool
	closed  bool
}

func (l *leadership) run(ctx context.Context) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.started = true
	l.mu.Unlock()
	defer close(l.done)
	defer l.end()
	l.lead(ctx)
}

// close reports whether Lead ran, once it returned.
func (l *leadership) close() bool {
	l.mu.Lock()
	l.closed = true
	started := l.started
	l.mu.Unlock()
	if started {
		<-l.done
	}
	return started
}
