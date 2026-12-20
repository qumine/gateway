package dataplane

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/qumine/gateway/routing"
)

// Each Gateway replica subscribes to the same ready agents. No identity
// claims from Login Start, Java keys, voice keys or audio codecs are needed.
const (
	maxVoicePacket        = 4096
	maxVoiceIDs           = 1024
	maxVoiceRegistrations = 65536
	maxVoicePeers         = 4096
	maxVoiceFlows         = 32768
	voiceIdle             = time.Minute
	voiceDialTimeout      = 4 * time.Second
	voiceReportTimeout    = 15 * time.Second
	voiceRetryInterval    = 2 * time.Second
	voiceEnvelope         = 32 // subscription token and return tag, 16 bytes each

	// Per-second budgets. Source limits apply even to unknown voice IDs.
	maxVoiceReports    = 32
	maxVoicePerIP      = 1024
	maxVoicePerFlow    = 160
	maxVoiceReplies    = 2048
	maxVoiceReplyBytes = 1 << 20
)

var (
	voicePeers         = prometheus.NewGauge(prometheus.GaugeOpts{Name: "qumine_gateway_voice_subscriptions", Help: "Live private voice registration streams."})
	voiceFlows         = prometheus.NewGauge(prometheus.GaugeOpts{Name: "qumine_gateway_voice_flows", Help: "Recent UDP client bindings."})
	voiceRegistrations = prometheus.NewGauge(prometheus.GaugeOpts{Name: "qumine_gateway_voice_registrations", Help: "Voice IDs advertised by connected backends."})
)

func init() { metrics.Registry.MustRegister(voicePeers, voiceFlows, voiceRegistrations) }

type voiceID = [16]byte
type voiceTarget struct {
	route          routing.RouteRef
	control, media netip.AddrPort
}

type voicePeer struct {
	target voiceTarget
	cancel context.CancelFunc
	udp    *net.UDPConn
	token  voiceID
	ids    map[voiceID]struct{}
}

type voiceFlow struct {
	owner          *voicePeer
	client         netip.AddrPort
	id             voiceID
	last           time.Time
	sent, received int
	receivedBytes  int
}

// Normally an ID has one owner. Allocate a set only while multiple
// backends claim the same ID. No packets can pass until one remains.
type voiceClaim struct {
	sole      *voicePeer
	conflicts map[*voicePeer]struct{}
}

type voiceRelay struct {
	ctx           context.Context
	cancel        context.CancelFunc
	socket        *net.UDPConn
	dp            *Dataplane
	port          int32
	mu            sync.Mutex
	overCapacity  bool // owned by the socket reconciliation loop
	peers         map[voiceTarget]*voicePeer
	owners        map[voiceID]voiceClaim
	registrations int
	flows         map[voiceID]voiceFlow
	budgets       map[netip.Addr]int
	wg            sync.WaitGroup
}

func newVoiceRelay(ctx context.Context, socket *net.UDPConn, dp *Dataplane, port int32) *voiceRelay {
	ctx, cancel := context.WithCancel(ctx)
	return &voiceRelay{
		ctx: ctx, cancel: cancel, socket: socket, dp: dp, port: port,
		peers: make(map[voiceTarget]*voicePeer), owners: make(map[voiceID]voiceClaim),
		flows: make(map[voiceID]voiceFlow), budgets: make(map[netip.Addr]int),
	}
}

func (v *voiceRelay) stop() { v.cancel(); _ = v.socket.Close() }

func availableVoice(b *routing.Binding, port int32) bool {
	return b != nil && available(b) && b.Voice != nil && b.Voice.Resolved && slices.Contains(b.VoiceListeners, port)
}

func paired(b *routing.Binding, i int) bool {
	addr := b.Voice.Endpoints[i].Addr()
	return i < len(b.Voice.Media) && b.Voice.Media[i].Addr() == addr && slices.ContainsFunc(b.Backend.Endpoints, func(a netip.AddrPort) bool { return a.Addr() == addr })
}

// Recheck the active snapshot on both directions, including during a
// lease lapse, a drain, or route deletion and recreation under the same name.
func (v *voiceRelay) current(p *voicePeer) bool {
	if !v.dp.Serving() || v.ctx.Err() != nil {
		return false
	}
	s := v.dp.Snapshot()
	if s == nil {
		return false
	}
	b := s.Bindings[p.target.route.NamespacedName]
	if !availableVoice(b, v.port) || b.Route != p.target.route {
		return false
	}
	i := slices.Index(b.Voice.Endpoints, p.target.control)
	return i >= 0 && paired(b, i) && b.Voice.Media[i] == p.target.media
}

func (v *voiceRelay) update(s *routing.Snapshot) {
	want := map[voiceTarget]struct{}{}
	for _, b := range s.Bindings {
		if !availableVoice(b, v.port) {
			continue
		}
		for i, a := range b.Voice.Endpoints {
			if paired(b, i) {
				want[voiceTarget{b.Route, a, b.Voice.Media[i]}] = struct{}{}
			}
		}
	}
	over := len(want) > maxVoicePeers
	if over && !v.overCapacity {
		v.dp.opts.Log.Warn("voice subscription capacity exceeded", "port", v.port, "wanted", len(want), "limit", maxVoicePeers)
	}
	v.overCapacity = over
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, p := range v.peers {
		if _, ok := want[k]; !ok {
			p.cancel()
			v.replace(p, nil)
			delete(v.peers, k)
		}
	}
	for k := range want {
		if v.peers[k] != nil || len(v.peers) >= maxVoicePeers {
			continue
		}
		ctx, cancel := context.WithCancel(v.ctx)
		p := &voicePeer{target: k, cancel: cancel}
		v.peers[k] = p
		v.wg.Go(func() {
			for ctx.Err() == nil {
				stage := v.subscribe(ctx, p)
				if ctx.Err() != nil {
					return
				}
				voiceFailures[stage].Inc()
				if v.dp.opts.Log.Enabled(ctx, slog.LevelDebug) {
					v.dp.opts.Log.DebugContext(ctx, "voice subscription interrupted", "port", v.port, "route", p.target.route.String(), "stage", stage)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(voiceRetryInterval):
				}
			}
		})
	}
}

// Each report replaces one peer's registrations. Heartbeats can list
// unchanged IDs in a different order.
func (v *voiceRelay) replace(p *voicePeer, ids map[voiceID]struct{}) {
	if maps.Equal(p.ids, ids) {
		return
	}
	delta := len(ids) - len(p.ids)
	v.registrations += delta
	voiceRegistrations.Add(float64(delta))
	for id := range p.ids {
		if _, ok := ids[id]; ok {
			continue
		}
		claim := v.owners[id]
		if claim.sole == p {
			delete(v.owners, id)
			continue
		}
		delete(claim.conflicts, p)
		if len(claim.conflicts) == 1 {
			for remaining := range claim.conflicts {
				v.owners[id] = voiceClaim{sole: remaining}
			}
		}
	}
	for id := range ids {
		if _, ok := p.ids[id]; ok {
			continue
		}
		claim, exists := v.owners[id]
		switch {
		case !exists:
			v.owners[id] = voiceClaim{sole: p}
		case claim.sole != nil:
			v.owners[id] = voiceClaim{conflicts: map[*voicePeer]struct{}{claim.sole: {}, p: {}}}
		default:
			claim.conflicts[p] = struct{}{}
		}
	}
	p.ids = ids
}

func (v *voiceRelay) subscribe(ctx context.Context, p *voicePeer) string {
	d := net.Dialer{Timeout: voiceDialTimeout}
	stream, err := d.DialContext(ctx, "tcp", p.target.control.String())
	if err != nil {
		return "connect"
	}
	defer stream.Close()
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()
	// Bind both legs to the same interface. The bridge checks this
	// address in addition to the subscription capability.
	local := stream.LocalAddr().(*net.TCPAddr)
	udp, err := net.DialUDP("udp", &net.UDPAddr{IP: local.IP, Zone: local.Zone}, net.UDPAddrFromAddrPort(p.target.media))
	if err != nil {
		return "media"
	}
	done := make(chan struct{})
	go func() { defer close(done); v.replies(p, udp) }()
	defer func() {
		v.mu.Lock()
		if p.udp != nil {
			voicePeers.Dec()
		}
		p.udp = nil
		v.replace(p, nil)
		v.mu.Unlock()
		_ = udp.Close()
		<-done
	}()
	// QMV1 | per-stream return capability | uint16 count | count * UUID
	var header [22]byte
	var buf []byte
	var second int64
	var reports int
	for {
		if err := stream.SetReadDeadline(time.Now().Add(voiceReportTimeout)); err != nil {
			return "read"
		}
		if _, err := io.ReadFull(stream, header[:]); err != nil {
			return "read"
		}
		if string(header[:4]) != "QMV1" {
			return "protocol"
		}
		count := int(binary.BigEndian.Uint16(header[20:]))
		if now := time.Now().Unix(); now != second {
			second, reports = now, 0
		}
		reports++
		if count > maxVoiceIDs || reports > maxVoiceReports {
			return "limit"
		}

		buf = slices.Grow(buf[:0], count*16)[:count*16]
		if _, err := io.ReadFull(stream, buf); err != nil {
			return "read"
		}
		ids := make(map[voiceID]struct{}, count)
		for i := range count {
			key := voiceID(buf[i*16:][:16])
			if key == (voiceID{}) {
				return "protocol"
			}
			ids[key] = struct{}{}
		}
		v.mu.Lock()
		if ctx.Err() != nil || v.peers[p.target] != p || v.registrations-len(p.ids)+len(ids) > maxVoiceRegistrations {
			v.mu.Unlock()
			return "limit"
		}
		if p.udp == nil {
			voicePeers.Inc()
		}
		p.udp = udp
		p.token = voiceID(header[4:20])
		v.replace(p, ids)
		v.mu.Unlock()
	}
}

func (v *voiceRelay) readUntil(deadline time.Time) bool {
	if err := v.socket.SetReadDeadline(deadline); err != nil {
		if v.ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
			v.dp.opts.Log.Error("voice listener stopped", "port", v.port, "err", err)
		}
		return false
	}
	return true
}

func (v *voiceRelay) run() {
	defer func() { v.wg.Wait(); voiceFlows.Sub(float64(len(v.flows))) }()
	defer v.stop()
	var buf [voiceEnvelope + maxVoicePacket + 1]byte
	var backoff time.Duration
	next := time.Now().Add(time.Second)
	if !v.readUntil(next) {
		return
	}
	for {
		n, src, err := v.socket.ReadFromUDPAddrPort(buf[voiceEnvelope:])
		if errors.Is(err, net.ErrClosed) {
			return
		}
		now := time.Now()
		if !now.Before(next) {
			v.mu.Lock()
			for k, f := range v.flows {
				if v.owners[f.id].sole != f.owner || now.Sub(f.last) > voiceIdle {
					delete(v.flows, k)
					voiceFlows.Dec()
					continue
				}
				f.sent, f.received, f.receivedBytes = 0, 0, 0
				v.flows[k] = f
			}
			clear(v.budgets)
			v.mu.Unlock()
			next = now.Add(time.Second)
			if !v.readUntil(next) {
				return
			}
		}
		if err != nil {
			if v.ctx.Err() != nil {
				return
			}
			// The normal one-second housekeeping timeout is not a failure.
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				backoff = retryRead(v.dp.opts.Log, "voice", v.port, backoff, err, v.ctx.Done())
			}
			continue
		}
		backoff = 0
		if !voiceFrame(buf[voiceEnvelope : voiceEnvelope+n]) {
			voicePackets["malformed"].Inc()
			continue
		}
		src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
		voicePackets[v.forward(src, buf[:voiceEnvelope+n], now)].Inc()
	}
}

// Both supported client formats prefix their opaque byte array with a
// VarInt length. Reject incomplete datagrams before allocating any flow.
func voiceFrame(data []byte) bool {
	if len(data) < 19 || len(data) > maxVoicePacket || data[0] != 0xff {
		return false
	}
	n, width := binary.Uvarint(data[17:])
	return width > 0 && width <= 2 && n > 0 && n == uint64(len(data)-17-width)
}

func (v *voiceRelay) forward(src netip.AddrPort, data []byte, now time.Time) string {
	udp, result := v.prepareForward(src, data, now)
	if udp == nil {
		return result
	}
	if _, err := udp.Write(data); err != nil {
		return "error"
	}
	return "forwarded"
}

// Reserve the flow and stamp its token under the same lock. UDP writes
// must not block registration changes or replies from other backends.
func (v *voiceRelay) prepareForward(src netip.AddrPort, data []byte, now time.Time) (*net.UDPConn, string) {
	id := voiceID(data[voiceEnvelope+1:]) // skip the client's 0xff prefix
	v.mu.Lock()
	defer v.mu.Unlock()
	b := v.budgets[src.Addr()]
	if b >= maxVoicePerIP || b == 0 && len(v.budgets) >= maxVoiceFlows {
		return nil, "limited"
	}
	v.budgets[src.Addr()]++
	claim, known := v.owners[id]
	if !known {
		return nil, "unknown"
	}
	p := claim.sole
	if p == nil {
		return nil, "ambiguous"
	}
	if !v.current(p) {
		return nil, "unavailable"
	}
	// A stable opaque handle for the same public UDP tuple on any replica.
	// No client address is sent in the envelope. The agent cannot choose a destination.
	var key [34]byte
	copy(key[:], id[:])
	ip := src.Addr().As16()
	copy(key[16:], ip[:])
	binary.BigEndian.PutUint16(key[32:], src.Port())
	sum := sha256.Sum256(key[:])
	tag := voiceID(sum[:16])
	old, ok := v.flows[tag]
	if ok {
		if old.sent >= maxVoicePerFlow {
			return nil, "limited"
		}
		if old.owner != p || old.id != id || old.client != src {
			return nil, "ambiguous"
		}
	} else {
		if len(v.flows) >= maxVoiceFlows {
			return nil, "limited"
		}
		voiceFlows.Inc()
	}
	old.owner, old.client, old.id, old.last = p, src, id, now
	old.sent++
	v.flows[tag] = old
	copy(data, p.token[:])
	copy(data[16:], tag[:])
	return p.udp, ""
}

func (v *voiceRelay) replies(p *voicePeer, udp *net.UDPConn) {
	var buf [voiceEnvelope + maxVoicePacket + 1]byte
	for {
		n, err := udp.Read(buf[:])
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if n < voiceEnvelope+2 || n > voiceEnvelope+maxVoicePacket || buf[voiceEnvelope] != 0xff {
			voicePackets["reply_dropped"].Inc()
			continue
		}
		tag := voiceID(buf[16:voiceEnvelope])
		v.mu.Lock()
		flow, ok := v.flows[tag]
		valid := ok && flow.owner == p && v.owners[flow.id].sole == p && p.udp == udp && p.token == voiceID(buf[:16]) && time.Since(flow.last) < voiceIdle && v.current(p)
		if !valid {
			v.mu.Unlock()
			voicePackets["reply_dropped"].Inc()
			continue
		}
		// Bound a compromised backend's ability to reflect traffic.
		if flow.received >= maxVoiceReplies || flow.receivedBytes+n > maxVoiceReplyBytes {
			v.mu.Unlock()
			voicePackets["reply_limited"].Inc()
			continue
		}
		flow.received++
		flow.receivedBytes += n
		v.flows[tag] = flow
		v.mu.Unlock()
		if _, err := v.socket.WriteToUDPAddrPort(buf[voiceEnvelope:n], flow.client); err != nil {
			voicePackets["reply_error"].Inc()
		} else {
			voicePackets["reply"].Inc()
		}
	}
}
