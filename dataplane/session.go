package dataplane

import (
	"sync"
	"time"

	"github.com/qumine/gateway/routing"
)

// Count only sessions that survive the initial delay. Java starts the
// timer on Encryption Response, Bedrock when the relay binds a client.
type countedSession struct {
	hooks Hooks
	route routing.RouteRef
	delay time.Duration

	mu      sync.Mutex
	timer   *time.Timer
	release func()
	closed  bool
}

func (c *countedSession) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.timer != nil {
		return
	}
	c.timer = time.AfterFunc(c.delay, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.closed {
			c.release = c.hooks.SessionCounted(c.route)
			countedConnections.Inc()
		}
	})
}

func (c *countedSession) close() {
	c.mu.Lock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	release := c.release
	c.release = nil
	c.mu.Unlock()
	if release != nil {
		countedConnections.Dec()
		release()
	}
}
