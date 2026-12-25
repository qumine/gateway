package dataplane

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/mctest"
	"github.com/qumine/gateway/minecraft"
	"github.com/qumine/gateway/routing"
)

// voiceSnapshot routes the voice listener on port to one bridge.
func voiceSnapshot(port int32, control, media netip.AddrPort) (*routing.Snapshot, *routing.Binding) {
	b := binding("srv", false)
	b.Backend.Endpoints = []netip.AddrPort{control}
	b.Voice = &routing.Backend{Resolved: true, Endpoints: []netip.AddrPort{control}, Media: []netip.AddrPort{media}}
	b.VoiceListeners = []int32{port}
	return &routing.Snapshot{Bindings: map[types.NamespacedName]*routing.Binding{b.Route.NamespacedName: b}}, b
}

func TestVoiceFraming(t *testing.T) {
	for _, size := range []int{127, 128, maxVoicePacket - 19} {
		data := append([]byte{0xff}, make([]byte, 16)...)
		data = binary.AppendUvarint(data, uint64(size))
		data = append(data, bytes.Repeat([]byte{42}, size)...)
		if !voiceFrame(data) || voiceFrame(data[:len(data)-1]) || voiceFrame(append(data, 0)) {
			t.Fatal(size)
		}
		data[0] = 0
		if voiceFrame(data) {
			t.Fatal("wrong protocol")
		}
	}
}

func TestVoiceClaimCollision(t *testing.T) {
	v := newVoiceRelay(t.Context(), nil, nil, 24454)
	a, b, c := new(voicePeer), new(voicePeer), new(voicePeer)
	id := voiceID{1}
	ids := map[voiceID]struct{}{id: {}}
	v.replace(a, ids)
	v.replace(a, ids) // heartbeat
	v.replace(b, ids)
	v.replace(c, ids)
	v.replace(b, nil)
	if len(v.owners[id]) != 2 || v.registrations != 2 {
		t.Fatal("two remaining claimants must still block forwarding")
	}
	v.replace(a, nil)
	if !v.solelyOwns(c, id) {
		t.Fatal("remaining registration lost after collision")
	}
	v.replace(c, nil)
	if len(v.owners) != 0 || v.registrations != 0 {
		t.Fatal("disconnected peer retained a registration")
	}
}

// TestVoiceForwardRechecksRoute: a registered peer gets no packet once its
// route may no longer be served, even before its subscription is canceled.
func TestVoiceForwardRechecksRoute(t *testing.T) {
	control, media := netip.MustParseAddrPort("10.0.0.1:24455"), netip.MustParseAddrPort("10.0.0.1:24456")
	for _, c := range []struct {
		name   string
		change func(d *Dataplane, b *routing.Binding)
		want   string
	}{
		{"ready", func(*Dataplane, *routing.Binding) {}, ""},
		{"lease lapsed", func(d *Dataplane, _ *routing.Binding) { d.SetServing(time.Now()) }, "unavailable"},
		{"drained", func(_ *Dataplane, b *routing.Binding) { b.Drain = true }, "unavailable"},
		{"recreated", func(_ *Dataplane, b *routing.Binding) { b.Route.UID = "new" }, "unavailable"},
		{"bridge replaced", func(_ *Dataplane, b *routing.Binding) { b.Voice.Media[0] = control }, "unavailable"},
	} {
		d := New(Options{})
		d.SetServing(time.Now().Add(time.Hour))
		s, b := voiceSnapshot(24454, control, media)
		v := newVoiceRelay(t.Context(), nil, d, 24454)
		p := &voicePeer{target: voiceTarget{b.Route, control, media}, udp: new(net.UDPConn)}
		id := voiceID{1}
		v.replace(p, map[voiceID]struct{}{id: {}})
		c.change(d, b)
		d.Apply(s)
		data := append(make([]byte, voiceEnvelope), 0xff)
		udp, got := v.prepareForward(netip.MustParseAddrPort("198.51.100.20:40000"), append(data, id[:]...), time.Now())
		if got != c.want || (udp == nil) != (c.want != "") {
			t.Errorf("%s: forward = %v, %q; want %q", c.name, udp != nil, got, c.want)
		}
		v.replace(p, nil)
	}
}

// TestVoiceDataplane relays a client through a fake bridge that registers
// its voice ID, also while a Java session outlives the shutdown, until the
// route drains.
func TestVoiceDataplane(t *testing.T) {
	loopback := net.IPv4(127, 0, 0, 1)
	control, err := net.ListenTCP("tcp", &net.TCPAddr{IP: loopback})
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	media, err := net.ListenUDP("udp", &net.UDPAddr{IP: loopback})
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	port := freeBedrockPort(t)
	client, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: loopback, Port: int(port)})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.Now().Add(10 * time.Second)
	_, _, _ = control.SetDeadline(deadline), media.SetDeadline(deadline), client.SetDeadline(deadline)

	// One world with a Java and a voice listener. The bridge's TCP port is
	// also the Java endpoint, which only the fake Dial connects to.
	const host = "play.example.com"
	javaPort := freeBedrockPort(t)
	in := bedrockInput(port, control.Addr().(*net.TCPAddr).Port, media.LocalAddr().(*net.UDPAddr).Port)
	voice := in.Gateways[0].Spec.Listeners[0]
	voice.Name, voice.Protocol = "voice", gatewayv1alpha1.ListenerProtocolVoice
	java := voice
	java.Name, java.Port, java.Protocol = "java", javaPort, gatewayv1alpha1.ListenerProtocol
	in.Gateways[0].Spec.Listeners = []gwapiv1.Listener{java, voice}
	spec := &in.Routes[0].Spec
	spec.ParentRefs[0].SectionName = nil
	spec.BedrockPort, spec.VoiceChatPort = nil, spec.BackendRef.Port
	snapshot := func() *routing.Snapshot {
		return routing.Build(routing.Options{ControllerName: gatewayv1alpha1.ControllerName}, in)
	}
	log := slog.New(slog.DiscardHandler)
	d := New(Options{BindAddress: "127.0.0.1", Log: log,
		Java: JavaOptions{Hooks: &fakeHooks{}, Dial: new(mctest.Backend).Dial, Log: log}})
	d.Apply(snapshot())
	d.SetServing(deadline)
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- d.Run(ctx) }()
	stopped := false
	defer func() {
		cancel()
		if stopped {
			return
		}
		if err := <-ran; err != nil {
			t.Error(err)
		}
	}()

	bridge, err := control.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	const token, id = "stream-token-123", "voice-player-id1"
	if _, err := bridge.Write([]byte("QMV1" + token + "\x00\x01" + id)); err != nil {
		t.Fatal(err)
	}
	packet := []byte("\xff" + id + "\x05audio")
	counts := func() map[string]float64 {
		t.Helper()
		got := map[string]float64{}
		for result, c := range voicePackets {
			var m dto.Metric
			if err := c.Write(&m); err != nil {
				t.Fatal(err)
			}
			got[result] = m.GetCounter().GetValue()
		}
		return got
	}
	// send returns how the gateway counted one client packet.
	send := func() string {
		t.Helper()
		before := counts()
		if _, err := client.Write(packet); err != nil {
			t.Fatal(err)
		}
		for ; time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			for result, n := range counts() {
				if n != before[result] && result != "reply" {
					return result
				}
			}
		}
		t.Fatal("the gateway did not handle the packet")
		return ""
	}
	for send() != "forwarded" {
		time.Sleep(time.Millisecond) // until the registration is read
	}
	buf := make([]byte, 128)
	n, gateway, err := media.ReadFromUDPAddrPort(buf)
	if err != nil || n < voiceEnvelope || string(buf[:16]) != token || !bytes.Equal(buf[voiceEnvelope:n], packet) {
		t.Fatalf("bridge got %q, %v; want the token, a tag and the packet", buf[:n], err)
	}
	// The bridge answers with the same token and tag.
	envelope := bytes.Clone(buf[:voiceEnvelope])
	reply := func() {
		t.Helper()
		if _, err := media.WriteToUDPAddrPort(append(bytes.Clone(envelope), "\xffreply"...), gateway); err != nil {
			t.Fatal(err)
		}
		if n, err := client.Read(buf); err != nil || string(buf[:n]) != "\xffreply" {
			t.Fatalf("client got %q, %v; want the reply", buf[:n], err)
		}
	}
	reply()

	javaAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(javaPort)))
	session, err := net.Dial("tcp", javaAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	_ = session.SetDeadline(deadline)
	login := append(mctest.Handshake(host, 767, minecraft.IntentLogin), mctest.LoginStart("x", [16]byte{})...)
	if _, err := session.Write(login); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(session, make([]byte, len(login))); err != nil {
		t.Fatal(err)
	}

	// A replica stops serving with its Lease before it drains.
	d.KeepVoice()
	d.SetServing(time.Time{})
	for {
		c, err := net.Dial("tcp", javaAddr)
		if err != nil {
			break
		}
		_ = c.Close()
		time.Sleep(time.Millisecond)
	}
	for _, when := range []string{"after serving ended", "while a session drains"} {
		if got := send(); got != "forwarded" {
			t.Fatalf("a voice packet %s was %q; want it forwarded", when, got)
		}
		reply()
		cancel()
	}

	// Route changes still reach voice during the drain.
	spec.Drain = true
	d.Apply(snapshot())
	if got := send(); got == "forwarded" {
		t.Error("a packet was forwarded to a drained route")
	}
	if _, err := bridge.Read(buf); err == nil {
		t.Error("the subscription to a drained route stayed open")
	}

	// Voice does not hold up the shutdown once the last session ended.
	_ = session.Close()
	if err := <-ran; err != nil {
		t.Error(err)
	}
	stopped = true
	pc, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	if err != nil {
		t.Fatalf("the voice socket outlived the drain: %v", err)
	}
	_ = pc.Close()
}
