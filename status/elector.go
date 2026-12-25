package status

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	Leases        coordinationclient.LeasesGetter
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
	// client-go starts OnStartedLeading in a goroutine that may run after Run
	// returned: once lets no Lead start then, and lead waits for one that did.
	var once sync.Once
	var lead sync.WaitGroup
	led := false
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Namespace: e.Namespace, Name: e.Name},
		Client:     e.Leases,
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
			OnStartedLeading: func(ctx context.Context) {
				once.Do(func() {
					led = true
					lead.Go(func() {
						defer end()
						e.Log.Info("became the status writer")
						e.Lead(ctx)
					})
				})
			},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return fmt.Errorf("creating the leader elector: %w", err)
	}
	le.Run(ctx)
	once.Do(func() {})
	lead.Wait()
	if led {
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
