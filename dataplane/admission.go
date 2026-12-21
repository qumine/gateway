package dataplane

import (
	"net"
	"net/netip"
	"sync"

	"k8s.io/apimachinery/pkg/types"
)

// A pending slot covers one client through handshake replay or admission
// to a hold. Only the serving goroutine releases it, including on errors.
type pendingJava struct {
	*Java
	released            bool
	source, destination net.Addr
}

func (j *Java) admit() *pendingJava {
	select {
	case j.slots <- struct{}{}:
		return &pendingJava{Java: j}
	default:
		connections["refused"].Inc()
		refusals["pending"].Inc()
		return nil
	}
}

func (j *pendingJava) release() {
	if !j.released {
		<-j.slots
		j.released = true
	}
}

type holdLimits struct {
	mu      sync.Mutex
	total   int
	byIP    map[netip.Addr]int
	byRoute map[types.UID]int
}

func (j *Java) reserveHold(peer net.Addr, route types.UID) func() {
	var ip netip.Addr
	if addr, ok := peer.(*net.TCPAddr); ok {
		ip = addr.AddrPort().Addr().Unmap()
	}
	h := &j.held
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.total >= j.opts.MaxHeld:
		refusals["held"].Inc()
	case j.opts.MaxHeldPerRoute > 0 && h.byRoute[route] >= j.opts.MaxHeldPerRoute:
		refusals["held_route"].Inc()
	case j.opts.MaxHeldPerIP > 0 && h.byIP[ip] >= j.opts.MaxHeldPerIP:
		refusals["held_ip"].Inc()
	default:
		h.total++
		h.byIP[ip]++
		h.byRoute[route]++
		return func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.total--
			decrement(h.byIP, ip)
			decrement(h.byRoute, route)
		}
	}
	return nil
}

func decrement[K comparable](counts map[K]int, key K) {
	counts[key]--
	if counts[key] == 0 {
		delete(counts, key)
	}
}
