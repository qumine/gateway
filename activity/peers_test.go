package activity

import (
	"testing"
	"testing/synctest"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	leases "github.com/qumine/gateway/replica"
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
