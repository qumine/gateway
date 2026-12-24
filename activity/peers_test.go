package activity

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	leases "github.com/qumine/gateway/replica"
	"github.com/qumine/gateway/routing"
)

func TestPeerActivityExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := cluster(&metav1.Duration{Duration: time.Minute})
		peer := &coordinationv1.Lease{Name: "peer", Namespace: "system", Annotations: map[string]string{leases.AnnotationActivity: string(ref.UID)}}
		if err := api.Create(t.Context(), peer); err != nil {
			t.Fatal(err)
		}
		c := New(Options{Cache: api, LeaseName: "self", LeaseDuration: 20 * time.Second})
		rc := c.get(ref)
		rc.bound = true
		tick := func(report, active int64) {
			t.Helper()
			c.refreshPeers(t.Context())
			c.tick(t.Context(), rc)
			if rc.report != report || rc.activeInc != active {
				t.Fatalf("pending reports, activity = %d, %d, want %d, %d", rc.report, rc.activeInc, report, active)
			}
		}
		tick(1, 1)
		synctest.Sleep(21 * time.Second)
		tick(2, 1)
		tick(3, 1) // rereading the stale version cannot revive the hint
		renew := func(hint string) {
			t.Helper()
			peer.Annotations[leases.AnnotationActivity] = hint
			if err := api.Update(t.Context(), peer); err != nil {
				t.Fatal(err)
			}
		}
		renew("old-uid")
		tick(4, 1)
		renew("*")
		tick(4, 1)
		renew(string(ref.UID))
		tick(5, 2)
	})
}

// TestUnreportedActivity: while the writes of a route with a player online
// fail, the replica hints the route to its peers, so their idle reports
// cannot let the server stop. The hint ends with the first write.
func TestUnreportedActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 30 * time.Second
		var failing atomic.Bool
		failing.Store(true)
		c := interceptor.NewClient(cluster(&metav1.Duration{Duration: interval}), interceptor.Funcs{SubResourcePatch: func(ctx context.Context,
			c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if failing.Load() {
				return apierrors.NewServiceUnavailable("try again")
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		}})
		counters := replica(t, c)
		counters.Sync(&routing.Snapshot{Bindings: map[types.NamespacedName]*routing.Binding{
			ref.NamespacedName: {Route: ref, ActivityInterval: interval}}})
		defer counters.SessionCounted(ref)()
		synctest.Wait()
		if hint := counters.UnreportedActivity(); hint != string(ref.UID) {
			t.Fatalf("hint = %q while the writes fail, want the route's UID", hint)
		}
		failing.Store(false)
		synctest.Sleep(interval)
		if hint := counters.UnreportedActivity(); hint != "" {
			t.Errorf("hint = %q after a write succeeded, want none", hint)
		}
		if a := status(t, c).Activity; a == nil || a.ActiveSequence == 0 {
			t.Errorf("activity = %+v, want the player's session reported", a)
		}
	})
}
