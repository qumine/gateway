package dataplane

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/proxyproto"
	"github.com/qumine/gateway/routing"
)

// halfCloseTimeout bounds how long one direction may stay open after the
// other ended cleanly. Minecraft peers close both directions.
const halfCloseTimeout = 30 * time.Second

// proxy sends the backend the PROXY header if the route asks for it and the
// bytes already read, then copies both directions. For logins it follows
// the client's frames until the Encryption Response, to count the session.
func (j *pendingJava) proxy(hard context.Context, log *slog.Logger, client net.Conn, br *bufio.Reader, backend net.Conn, head []byte,
	login bool, b *routing.Binding) {
	defer backend.Close()
	abort := func() {
		_ = client.Close()
		_ = backend.Close()
	}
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
		log.DebugContext(hard, "backend handshake write failed", "route", b.Route.String())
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
		if head[0] == minecraft.LegacyLoginByte {
			encrypted, err = minecraft.FollowLegacyLogin(br)
		} else {
			encrypted, err = minecraft.FollowLogin(backend, br)
		}
		if encrypted {
			count.start()
		}
	}
	if err == nil {
		_, err = io.Copy(backend, br)
	}
	endDirection(backend, client, err, abort)
	wg.Wait()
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
