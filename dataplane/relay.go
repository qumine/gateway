package dataplane

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"time"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/proxyproto"
	"github.com/qumine/gateway/routing"
)

// A random start spreads connections across ready endpoints. Each attempt
// gets its own timeout. The index also identifies the paired Bedrock media
// endpoint. Callers check route ownership again after dialing.
func dialEndpoint(ctx context.Context, protocol string, endpoints []netip.AddrPort, timeout time.Duration, dial func(context.Context, string) (net.Conn, error)) (net.Conn, int, error) {
	const maxDialTries = 2
	start := rand.IntN(len(endpoints))
	var err error
	for i := range min(len(endpoints), maxDialTries) {
		idx := (start + i) % len(endpoints)
		dctx, cancel := context.WithTimeout(ctx, timeout)
		var conn net.Conn
		began := time.Now()
		conn, err = dial(dctx, endpoints[idx].String())
		cancel()
		recordDial(protocol, began, err)
		if err == nil {
			return conn, idx, nil
		}
	}
	return nil, 0, err
}

func dialTCP(ctx context.Context, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", address)
}

func unavailableMOTD(u *gatewayv1alpha1.UnavailableResponse, wakeAllowed bool) string {
	if wakeAllowed && u.WakeOnJoin && u.SleepingMOTD != "" {
		return string(u.SleepingMOTD)
	}
	return string(u.MOTD)
}

func disconnectMessage(b *routing.Binding, wakeAllowed bool) string {
	if b == nil || b.Unavailable == nil {
		return defaultDisconnectMessage
	}
	if u := b.Unavailable; wakeAllowed && u.WakeOnJoin && u.StartupMessage != "" {
		return string(u.StartupMessage)
	}
	return cmp.Or(string(b.Unavailable.DisconnectMessage), defaultDisconnectMessage)
}

// halfCloseTimeout bounds how long one direction may stay open after the
// other ended cleanly. Minecraft peers close both directions.
const halfCloseTimeout = 30 * time.Second

// proxy sends the backend the PROXY header if the route asks for it and the
// bytes already read, then copies both directions. For logins it follows
// the client's frames until the Encryption Response, to count the session.
func (j *pendingJava) proxy(hard context.Context, log *slog.Logger, client net.Conn, br *bufio.Reader, backend net.Conn, head []byte,
	login bool, b *routing.Binding) {
	defer backend.Close()
	abort := sync.OnceFunc(func() {
		_ = client.Close()
		_ = backend.Close()
	})
	// When hard ends, both directions end whether or not the peers still
	// read, from the replay of the handshake on.
	stop := context.AfterFunc(hard, abort)
	defer stop()

	_ = client.SetReadDeadline(time.Time{})
	first := head
	if b.ProxyProtocol == gatewayv1alpha1.ProxyProtocolV2 {
		first = append(proxyproto.HeaderV2(j.source, j.destination), head...)
	}
	_ = backend.SetWriteDeadline(time.Now().Add(j.opts.DialTimeout))
	if _, err := backend.Write(first); err != nil {
		if log.Enabled(hard, slog.LevelDebug) {
			log.DebugContext(hard, "backend handshake write failed", "route", b.Route.String())
		}
		return
	}
	_ = backend.SetWriteDeadline(time.Time{})

	j.release()
	openConnections.Inc()
	defer openConnections.Dec()
	count := &countedSession{hooks: j.opts.Hooks, route: b.Route, delay: j.opts.CountDelay}
	defer count.close()

	// Run one direction here. The other must be able to reply while the
	// login reader is still waiting for an Encryption Response.
	var wg sync.WaitGroup
	wg.Go(func() {
		_, err := io.Copy(client, backend)
		endDirection(client, backend, err, abort)
	})
	var err error
	if login {
		var encrypted bool
		encrypted, err = minecraft.FollowLogin(backend, br)
		if encrypted {
			count.start()
		}
	}
	if err == nil {
		_, err = io.Copy(backend, br)
	}
	endDirection(backend, client, err, abort)
	wg.Wait()
	abort()
}

// endDirection ends the direction from src to dst. After a clean end of
// stream it half-closes dst, and the other direction, which reads dst and
// writes src, has halfCloseTimeout to finish; after an error it tears down
// both.
func endDirection(dst, src net.Conn, err error, abort func()) {
	if err != nil && !errors.Is(err, io.EOF) {
		abort()
		return
	}
	if cw, ok := dst.(closeWriter); ok && cw.CloseWrite() == nil {
		deadline := time.Now().Add(halfCloseTimeout)
		_ = dst.SetDeadline(deadline)
		_ = src.SetDeadline(deadline)
		return
	}
	abort()
}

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
