// Package mctest provides a fake Minecraft backend and client helpers for
// tests.
package mctest

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/qumine/gateway/minecraft"
)

// BackendMOTD is the description the fake backend reports.
const BackendMOTD = "fake backend"

// Received is what the fake backend read on one connection.
type Received struct {
	Proxy *Proxy
	// Bytes is everything after the PROXY header, handshake included.
	Bytes []byte
}

// Backend is a fake server. It reads an optional PROXY v2 header and the
// handshake; it answers status pings like a server, and echoes everything
// a login sends. The zero value serves the connections of Dial; NewBackend
// also listens on a loopback port.
type Backend struct {
	ln net.Listener

	mu       sync.Mutex
	received []*Received
	conns    []net.Conn
	// changed is closed when a connection arrives or reads.
	changed chan struct{}
}

// NewBackend starts a fake backend on a loopback port.
func NewBackend(t testing.TB) *Backend {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &Backend{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b.serve(c)
		}
	}()
	t.Cleanup(b.Close)
	return b
}

// Dial serves a new in-memory connection and returns the gateway's end. It
// fits dataplane.JavaOptions.Dial; the address is ignored.
func (b *Backend) Dial(context.Context, string) (net.Conn, error) {
	gateway, server := Pipe()
	b.serve(server)
	return gateway, nil
}

// Addr exposes the loopback listener for tests that need real TCP rather than Dial.
func (b *Backend) Addr() netip.AddrPort { return b.ln.Addr().(*net.TCPAddr).AddrPort() }

// Port is the target port for a test EndpointSlice.
func (b *Backend) Port() int32 { return int32(b.Addr().Port()) }

// Close stops the backend and closes its connections.
func (b *Backend) Close() {
	if b.ln != nil {
		_ = b.ln.Close()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.conns {
		_ = c.Close()
	}
}

// Received returns copies of what each connection read so far.
func (b *Backend) Received() []Received {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Received, 0, len(b.received))
	for _, r := range b.received {
		c := *r
		c.Bytes = bytes.Clone(r.Bytes)
		out = append(out, c)
	}
	return out
}

// WaitReceived waits up to 10 seconds until the n-th connection (1-based)
// has read at least size bytes.
func (b *Backend) WaitReceived(t testing.TB, n, size int) Received {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		b.mu.Lock()
		if len(b.received) >= n && len(b.received[n-1].Bytes) >= size {
			r := *b.received[n-1]
			r.Bytes = bytes.Clone(r.Bytes)
			b.mu.Unlock()
			return r
		}
		if b.changed == nil {
			b.changed = make(chan struct{})
		}
		changed := b.changed
		b.mu.Unlock()
		select {
		case <-changed:
		case <-timeout:
			t.Fatalf("backend connection %d did not receive %d bytes: %+v", n, size, b.Received())
		}
	}
}

func (b *Backend) notifyLocked() {
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

func (b *Backend) serve(c net.Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.conns = append(b.conns, c)
	rec := &Received{}
	b.received = append(b.received, rec)
	b.notifyLocked()
	go b.handle(c, rec)
}

type recorder struct {
	r   io.Reader
	b   *Backend
	rec *Received
}

func (r *recorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.b.mu.Lock()
	r.rec.Bytes = append(r.rec.Bytes, p[:n]...)
	r.b.notifyLocked()
	r.b.mu.Unlock()
	return n, err
}

func (b *Backend) handle(c net.Conn, rec *Received) {
	defer c.Close()
	br := bufio.NewReader(c)
	if head, err := br.Peek(16); err == nil && string(head[:12]) == proxySignature {
		full, err := br.Peek(16 + (int(head[14])<<8 | int(head[15])))
		if err != nil {
			return
		}
		p, ok := parseProxy(full)
		if !ok {
			return
		}
		_, _ = br.Discard(len(full))
		b.mu.Lock()
		rec.Proxy = &p
		b.mu.Unlock()
	}
	r := bufio.NewReader(&recorder{r: br, b: b, rec: rec})
	if head, _ := r.Peek(3); len(head) > 0 && head[0] == minecraft.LegacyPingByte && !minecraft.StartsHandshake(head) {
		// Answer legacy pings like a 1.6+ server.
		buf := make([]byte, minecraft.MaxLegacyPing)
		n, _ := r.Read(buf)
		p, _ := minecraft.ParseLegacyPing(buf[:n])
		_, _ = c.Write(minecraft.LegacyKickPacket(p, BackendMOTD))
		return
	}
	if head, _ := r.Peek(1); len(head) > 0 && head[0] == minecraft.LegacyLoginByte {
		echo(c, r, nil)
		return
	}
	raw, payload, err := minecraft.ReadFrame(r, minecraft.MaxHandshake)
	if err != nil {
		return
	}
	hs, err := minecraft.ParseHandshake(payload)
	if err != nil {
		return
	}
	if hs.Intent == minecraft.IntentStatus {
		for {
			_, payload, err := minecraft.ReadFrame(r, 64)
			if err != nil {
				return
			}
			switch kind, ping := minecraft.ParseStatusRequest(payload); kind {
			case minecraft.StatusRequestStatus:
				st := minecraft.Status{
					Version:     minecraft.StatusVersion{Name: "1.21", Protocol: hs.ProtocolVersion},
					Players:     minecraft.StatusPlayers{Max: 20, Online: 1},
					Description: minecraft.TextComponent{Text: BackendMOTD},
				}
				_, _ = c.Write(minecraft.StatusResponsePacket(st))
			case minecraft.StatusRequestPing:
				_, _ = c.Write(minecraft.PongPacket(ping))
				return
			default:
				return
			}
		}
	}
	echo(c, r, raw)
}

// echo answers a login with everything the client sends, from read on.
func echo(c net.Conn, r io.Reader, read []byte) {
	_, _ = c.Write(read)
	_, _ = io.Copy(c, r)
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// Pipe returns the two ends of an in-memory connection that can half-close
// (CloseWrite) like TCP. It is made of one net.Pipe per direction.
func Pipe() (net.Conn, net.Conn) {
	aw, br := net.Pipe()
	bw, ar := net.Pipe()
	return duplex{r: ar, w: aw}, duplex{r: br, w: bw}
}

type duplex struct{ r, w net.Conn }

func (d duplex) Read(b []byte) (int, error)         { return d.r.Read(b) }
func (d duplex) Write(b []byte) (int, error)        { return d.w.Write(b) }
func (d duplex) CloseWrite() error                  { return d.w.Close() }
func (d duplex) Close() error                       { _ = d.w.Close(); return d.r.Close() }
func (d duplex) LocalAddr() net.Addr                { return d.r.LocalAddr() }
func (d duplex) RemoteAddr() net.Addr               { return d.r.RemoteAddr() }
func (d duplex) SetReadDeadline(t time.Time) error  { return d.r.SetReadDeadline(t) }
func (d duplex) SetWriteDeadline(t time.Time) error { return d.w.SetWriteDeadline(t) }
func (d duplex) SetDeadline(t time.Time) error {
	_ = d.r.SetDeadline(t)
	return d.w.SetDeadline(t)
}
