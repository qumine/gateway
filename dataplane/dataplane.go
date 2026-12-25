// Package dataplane serves Java TCP connections, Bedrock signaling and
// media, and Simple Voice Chat UDP on the current routing snapshot.
package dataplane

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/routing"
)

// retryInterval is how often failed binds are retried.
const retryInterval = 5 * time.Second

// Options applies to a whole replica, including listeners added on reload.
type Options struct {
	// BindAddress is the IP listener sockets bind to; empty binds all.
	BindAddress string
	// ShutdownTimeout is how long open connections may continue after the
	// sockets closed on shutdown.
	ShutdownTimeout time.Duration
	Java            JavaOptions
	Bedrock         BedrockOptions
	Log             *slog.Logger
}

// Dataplane serves the current snapshot. Its sockets are Run's alone.
type Dataplane struct {
	opts    Options
	java    *Java
	bedrock *Bedrock

	snapshot atomic.Pointer[routing.Snapshot]
	// servingUntil is when lookups stop routing, the replica's Lease
	// deadline; nil while not serving.
	servingUntil atomic.Pointer[time.Time]
	// draining is set for a shutdown: voice then outlives serving.
	draining atomic.Bool
	// binds is what Run published last (Binds).
	binds atomic.Pointer[map[int32]error]

	// wake holds a signal for Run after Apply or SetServing; changed holds
	// one after Run's sockets or bind results changed.
	wake, changed chan struct{}
}

type socket struct {
	protocol gwapiv1.ProtocolType
	ln       net.Listener // nil for UDP-only voice listeners
	voice    *voiceRelay
	// Bedrock signaling and media drain independently on the same port.
	shutdownHTTP func()
	relay        *relay
}

// New returns a data plane that serves nothing until Run, a snapshot and
// SetServing.
func New(opts Options) *Dataplane {
	opts.ShutdownTimeout = cmp.Or(opts.ShutdownTimeout, DefaultShutdownTimeout)
	d := &Dataplane{opts: opts, wake: make(chan struct{}, 1), changed: make(chan struct{}, 1)}
	d.java = NewJava(protocolRouter{d, gatewayv1alpha1.ListenerProtocol}, opts.Java)
	d.bedrock = NewBedrock(protocolRouter{d, gatewayv1alpha1.ListenerProtocolBedrock}, opts.Bedrock)
	return d
}

// Changed receives after sockets were opened or closed or a bind result
// changed; changes until the next receive are one.
func (d *Dataplane) Changed() <-chan struct{} { return d.changed }

// Snapshot returns the snapshot new connections use.
func (d *Dataplane) Snapshot() *routing.Snapshot { return d.snapshot.Load() }

// Serving reports whether lookups route: from SetServing until its
// deadline, also while Run is still opening the sockets.
func (d *Dataplane) Serving() bool {
	until := d.servingUntil.Load()
	return until != nil && time.Now().Before(*until)
}

// A socket can outlive its listener. Check the protocol and hostname
// against the same snapshot even while sockets are being reconciled.
type protocolRouter struct {
	d        *Dataplane
	protocol gwapiv1.ProtocolType
}

func (r protocolRouter) Route(port int32, host string) (*routing.Binding, bool) {
	if !r.d.Serving() {
		return nil, false
	}
	s := r.d.Snapshot()
	if s == nil || s.Ports[port] == nil || s.Ports[port].Protocol != r.protocol {
		return nil, true
	}
	return s.Lookup(port, host), true
}

// Binds reports, per port of the snapshot with a known result, nil while its
// socket is open and else why its bind failed. While this replica does not
// serve, ports keep their last result: a lapse says nothing about the other
// replicas. The map must not be changed.
func (d *Dataplane) Binds() map[int32]error {
	if b := d.binds.Load(); b != nil {
		return *b
	}
	return nil
}

// Apply makes a snapshot take effect and returns the one it replaced:
// connections accepted from now on use it, and Run opens and closes sockets
// to match it. Connections already open are left alone.
func (d *Dataplane) Apply(s *routing.Snapshot) (prev *routing.Snapshot) {
	prev = d.snapshot.Swap(s)
	signal(d.wake)
	return prev
}

// SetServing accepts and routes new connections until until, or stops when
// it is zero; a later call moves the deadline. While not serving, every
// listener is closed; a Bedrock relay keeps its UDP socket until its
// sessions end.
func (d *Dataplane) SetServing(until time.Time) {
	var next *time.Time
	if !until.IsZero() {
		next = &until
	}
	d.servingUntil.Store(next)
	signal(d.wake)
}

// KeepVoice announces a shutdown. Call it before serving ends for good: voice
// then keeps its sockets until Run returns, where a lapse would close them.
func (d *Dataplane) KeepVoice() { d.draining.Store(true) }

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// run is what Run's sockets share.
type run struct {
	// ctx ends on shutdown, hard when the connections still open must
	// end.
	ctx, hard context.Context
	// accepts counts the accept loops and signaling servers, conns the
	// connections, signaling server shutdowns and relay sessions, relays
	// the relays' readers.
	accepts, conns, relays sync.WaitGroup
	// cut counts the connections and sessions hard ended.
	cut     atomic.Int64
	sockets map[int32]*socket
	// stopped holds the relays of Bedrock ports closed while sessions
	// remain: they keep their UDP socket until the last one ends, and
	// serve the port again if it comes back.
	stopped map[int32]*relay
}

// Run keeps the sockets matching the snapshot while serving until ctx is
// cancelled, closing them at the serving deadline and retrying failed
// binds. Then it closes the sockets and waits up to ShutdownTimeout for open
// connections and relay sessions, and closes those still open. Voice keeps
// its socket and follows new snapshots until that wait ends.
func (d *Dataplane) Run(ctx context.Context) error {
	hard, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	rs := &run{ctx: ctx, hard: hard, sockets: map[int32]*socket{}, stopped: map[int32]*relay{}}

	serving := false
	retry := time.NewTicker(retryInterval)
	defer retry.Stop()
	deadline := time.NewTimer(retryInterval)
	defer deadline.Stop()
	for {
		now := time.Now()
		until := d.servingUntil.Load()
		was := serving
		serving = until != nil && now.Before(*until)
		if serving {
			deadline.Reset(until.Sub(now))
		} else {
			deadline.Stop()
		}
		if serving != was {
			d.opts.Log.Info("serving changed", "serving", serving)
		}
		if d.reconcile(rs, serving) || serving != was {
			signal(d.changed)
		}
		select {
		case <-ctx.Done():
			d.drain(rs, abort)
			return nil
		case <-d.wake:
		case <-retry.C:
		case <-deadline.C:
		}
	}
}

// drain ends serving, waits up to ShutdownTimeout for the open connections
// and calls abort to end those left. A load balancer keeps sending the voice
// packets of known clients here until the Pod is gone, so voice stops last.
func (d *Dataplane) drain(rs *run, abort context.CancelFunc) {
	d.draining.Store(true)
	d.servingUntil.Store(nil)
	for k, sock := range rs.sockets {
		if sock.voice == nil {
			d.closeSocket(rs, k, sock)
		}
	}
	rs.accepts.Wait() // no connection or session starts after this
	grace := time.AfterFunc(d.opts.ShutdownTimeout, abort)
	ended := make(chan struct{})
	go func() {
		rs.conns.Wait()
		close(ended)
	}()
	for open := true; open; {
		select {
		case <-ended:
			open = false
		case <-d.wake:
			updateVoice(rs, d.Snapshot())
		}
	}
	grace.Stop()
	for k, sock := range rs.sockets {
		if sock.voice != nil {
			d.closeSocket(rs, k, sock)
		}
	}
	rs.relays.Wait()
	if n := rs.cut.Load(); n > 0 {
		d.opts.Log.Warn("forced connections closed at shutdown", "connections", n)
	}
}

// reconcile opens and closes sockets to match the snapshot while serving,
// serves each socket it opened, and publishes the bind results. It reports
// whether a socket opened or closed or a result changed.
func (d *Dataplane) reconcile(rs *run, serving bool) (changed bool) {
	s := d.snapshot.Load()
	want := map[int32]gwapiv1.ProtocolType{}
	if s != nil && serving {
		for k, p := range s.Ports {
			want[k] = p.Protocol
		}
	}
	draining := !serving && d.draining.Load()
	if draining {
		updateVoice(rs, s)
	}
	for k, sock := range rs.sockets {
		if want[k] != sock.protocol && (sock.voice == nil || !draining) {
			d.closeSocket(rs, k, sock)
			delete(rs.sockets, k)
			changed = true
			d.opts.Log.Info("closed listener", "port", k)
		}
	}
	for k, r := range rs.stopped {
		if r.isClosed() {
			delete(rs.stopped, k)
		}
	}
	prev := d.Binds()
	binds := map[int32]error{}
	for k, proto := range want {
		sock := rs.sockets[k]
		if sock == nil {
			var err error
			sock, err = d.openSocket(rs, k, proto)
			if err != nil {
				if was := prev[k]; was != nil && was.Error() == err.Error() {
					err = was
				} else {
					d.opts.Log.Error("opening listener", "port", k, "protocol", proto, "err", err)
				}
				binds[k] = err
				continue
			}
			rs.sockets[k] = sock
			changed = true
			d.opts.Log.Info("opened listener", "port", k, "protocol", proto)
		}
		if sock.voice != nil {
			sock.voice.update(s)
		}
		binds[k] = nil
	}
	if !serving && s != nil {
		for k := range s.Ports {
			if err, ok := prev[k]; ok {
				binds[k] = err
			}
		}
	}
	if !maps.Equal(binds, prev) {
		d.binds.Store(&binds)
		changed = true
	}
	return changed
}

// updateVoice applies a snapshot to the voice sockets that outlive serving.
func updateVoice(rs *run, s *routing.Snapshot) {
	for _, sock := range rs.sockets {
		if sock.voice != nil && s != nil {
			sock.voice.update(s)
		}
	}
}

func (d *Dataplane) openSocket(rs *run, k int32, proto gwapiv1.ProtocolType) (*socket, error) {
	addr := net.JoinHostPort(d.opts.BindAddress, strconv.Itoa(int(k)))
	switch proto {
	case gatewayv1alpha1.ListenerProtocolBedrock:
		return d.openBedrock(rs, k, addr)
	case gatewayv1alpha1.ListenerProtocolVoice:
		conn, err := listenUDP(addr)
		if err != nil {
			return nil, err
		}
		v := newVoiceRelay(rs.hard, conn, d, k)
		rs.relays.Go(v.run)
		return &socket{protocol: proto, voice: v}, nil
	default:
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		rs.accepts.Go(func() { d.accept(rs, ln, k) })
		return &socket{protocol: proto, ln: ln}, nil
	}
}

func listenUDP(addr string) (*net.UDPConn, error) {
	udp, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	return net.ListenUDP("udp", udp)
}

// Existing Bedrock sessions keep their UDP socket during a listener reload.
// Reuse it before binding TCP, and return it to draining if TCP fails.
func (d *Dataplane) openBedrock(rs *run, k int32, addr string) (*socket, error) {
	r := rs.stopped[k]
	delete(rs.stopped, k)
	if r == nil || !r.revive() {
		pc, err := listenUDP(addr)
		if err != nil {
			return nil, err
		}
		r = d.bedrock.newRelay(rs.hard, pc, k, &rs.conns, &rs.cut)
		rs.relays.Go(r.serve)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		r.stop()
		rs.stopped[k] = r
		return nil, err
	}
	if config := d.bedrock.opts.TLSConfig; config != nil {
		ln = tls.NewListener(ln, config)
	}
	srv := d.bedrock.server(k, r)
	requests, cancel := context.WithCancel(context.WithoutCancel(rs.ctx))
	srv.BaseContext = func(net.Listener) context.Context { return requests }
	rs.accepts.Go(func() {
		if err := srv.Serve(ln); !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
			d.opts.Log.Error("bedrock signaling listener stopped", "port", k, "err", err)
		}
	})
	shutdown := func() {
		// Close client sockets first so a canceled handler cannot send an
		// empty 200. An unread request body can delay disconnect detection,
		// so explicitly cancel any backend exchanges still in flight.
		if srv.Shutdown(rs.hard) != nil {
			_ = srv.Close()
		}
		cancel()
	}
	return &socket{protocol: gatewayv1alpha1.ListenerProtocolBedrock, ln: ln, shutdownHTTP: shutdown, relay: r}, nil
}

// Voice stops at once, which is why drain closes it last. Java streams and
// Bedrock sessions can drain until the hard deadline.
func (d *Dataplane) closeSocket(rs *run, k int32, sock *socket) {
	if sock.voice != nil {
		sock.voice.stop()
		return
	}
	// Release the TCP port before starting asynchronous HTTP shutdown.
	_ = sock.ln.Close()
	if sock.shutdownHTTP == nil {
		return
	}
	rs.conns.Go(sock.shutdownHTTP)
	sock.relay.stop()
	rs.stopped[k] = sock.relay
}

// A persistent socket error must not spin or emit one log per read.
// The next successful read starts a new failure window.
func retryRead(log *slog.Logger, protocol string, port int32, delay time.Duration, err error, done <-chan struct{}) time.Duration {
	if delay == 0 {
		log.Warn("listener read failed, retrying", "protocol", protocol, "port", port, "err", err)
		delay = 5 * time.Millisecond
	}
	select {
	case <-done:
	case <-time.After(delay):
	}
	return min(2*delay, time.Second)
}

// accept serves the connections ln accepts until it is closed. Each ends
// when serveConn returns, or when hard ends.
func (d *Dataplane) accept(rs *run, ln net.Listener, port int32) {
	var backoff time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			if rs.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			backoff = retryRead(d.opts.Log, "java", port, backoff, err, rs.ctx.Done())
			continue
		}
		backoff = 0
		if rs.ctx.Err() != nil {
			_ = c.Close()
			continue
		}
		p := d.java.admit()
		if p == nil {
			_ = c.Close()
			continue
		}
		rs.conns.Go(func() {
			defer c.Close()
			stop := context.AfterFunc(rs.hard, func() {
				rs.cut.Add(1)
				_ = c.Close()
			})
			defer stop()
			p.serveConn(rs.ctx, rs.hard, c, port)
		})
	}
}
