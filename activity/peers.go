package activity

import (
	"context"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/types"

	leases "github.com/qumine/gateway/replica"
)

// Leave ample room on the serving Lease for the watermark and other metadata.
const maxActivityBytes = 32 << 10

// UnreportedActivity lists occupied routes whose counter writes are failing.
// Session release and successful retry each clear the hint independently.
func (c *Counters) UnreportedActivity() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for uid, rc := range c.routes {
		if rc.active == 0 || rc.interval == 0 || rc.retryAt.IsZero() {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		if b.Len()+len(uid) > maxActivityBytes {
			return "*"
		}
		b.WriteString(string(uid))
	}
	return b.String()
}

type peerActivity struct {
	version  string
	until    time.Time
	active   map[types.UID]bool
	overflow bool
}

// refreshPeers samples the namespace- and scope-filtered informer once per
// second, independent of route count. Seeing the same cached Lease again must
// never extend a hint's lifetime, even after expiry.
func (c *Counters) refreshPeers(ctx context.Context) {
	var list coordinationv1.LeaseList
	if err := c.opts.Cache.List(ctx, &list); err != nil {
		return
	}
	next := make(map[string]peerActivity)
	for i := range list.Items {
		l := &list.Items[i]
		hint := l.Annotations[leases.AnnotationActivity]
		if l.Name == c.opts.LeaseName || hint == "" {
			continue
		}
		if p, ok := c.peers[l.Name]; ok && p.version == l.ResourceVersion {
			next[l.Name] = p
			continue
		}
		p := peerActivity{version: l.ResourceVersion, until: time.Now().Add(c.opts.LeaseDuration),
			overflow: hint == "*" || len(hint) > maxActivityBytes}
		if !p.overflow {
			p.active = make(map[types.UID]bool)
			for uid := range strings.SplitSeq(hint, ",") {
				p.active[types.UID(uid)] = true
			}
		}
		next[l.Name] = p
	}
	c.mu.Lock()
	c.peers = next
	c.mu.Unlock()
}

// peerActivity is called under c.mu only for a bound route due to report.
func (c *Counters) peerActivity(uid types.UID) (active, overflow bool) {
	now := time.Now()
	for _, p := range c.peers {
		if now.Before(p.until) {
			active = active || p.active[uid]
			overflow = overflow || p.overflow
		}
	}
	return active, overflow
}
