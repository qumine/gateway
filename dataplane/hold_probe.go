package dataplane

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/qumine/gateway/routing"
)

// Each Java replica shares test connections, including fast refusals, for
// one poll interval. Routing snapshots keep endpoint sets sorted and immutable.
type holdProbes struct {
	mu      sync.Mutex
	byRoute map[types.UID][]*holdProbe
}

type holdProbe struct {
	endpoints []netip.AddrPort
	retry     time.Time
	done      chan struct{}
	addr      netip.AddrPort // published by closing done
	waiters   int
	cancel    context.CancelFunc
}

func (j *Java) probe(ctx context.Context, b *routing.Binding) *holdProbe {
	ps := &j.probes
	ps.mu.Lock()
	defer ps.mu.Unlock()
	uid := b.Route.UID
	for _, p := range ps.byRoute[uid] {
		if !slices.Equal(p.endpoints, b.Backend.Endpoints) {
			continue
		}
		select {
		case <-p.done:
			if !time.Now().Before(p.retry) {
				continue
			}
		default:
		}
		p.waiters++
		return p
	}
	// Reusing an in-flight or cached result costs no additional slot.
	// If full, let this waiter retry on its next poll.
	select {
	case j.slots <- struct{}{}:
	default:
		return nil
	}
	// A single player's departure must not cancel another player's dial.
	dialCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &holdProbe{
		endpoints: b.Backend.Endpoints,
		retry:     time.Now().Add(holdPoll),
		done:      make(chan struct{}),
		waiters:   1,
		cancel:    cancel,
	}
	if ps.byRoute == nil {
		ps.byRoute = make(map[types.UID][]*holdProbe)
	}
	ps.byRoute[uid] = append(ps.byRoute[uid], p)
	go func() {
		backend, addr, _ := j.connect(dialCtx, b)
		if backend != nil {
			_ = backend.Close()
		}
		cancel()
		<-j.slots
		p.addr = addr
		close(p.done)
		time.AfterFunc(time.Until(p.retry), func() { ps.expire(uid, p) })
	}()
	return p
}

func (ps *holdProbes) expire(uid types.UID, p *holdProbe) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	remaining := slices.DeleteFunc(ps.byRoute[uid], func(other *holdProbe) bool { return other == p })
	if len(remaining) == 0 {
		delete(ps.byRoute, uid)
	} else {
		ps.byRoute[uid] = remaining
	}
}

func (ps *holdProbes) leave(p *holdProbe) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	p.waiters--
	if p.waiters == 0 {
		p.cancel()
	}
}
