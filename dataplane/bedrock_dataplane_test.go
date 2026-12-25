package dataplane

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/types"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/routing"
)

// freeBedrockPort returns a loopback port free over both TCP and UDP.
func freeBedrockPort(t *testing.T) int32 {
	for range 20 {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := pc.LocalAddr().(*net.UDPAddr).Port
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		_ = pc.Close()
		if err == nil {
			_ = ln.Close()
			return int32(port)
		}
	}
	t.Fatal("no port free over TCP and UDP")
	return 0
}

// bedrockInput serves play.example.com on a Bedrock listener on port,
// with the backend's signaling and media on loopback.
func bedrockInput(port int32, signaling, media int) routing.Input {
	controller := gwapiv1.GatewayController(gatewayv1alpha1.ControllerName)
	all := gwapiv1.NamespacesFromAll
	section := gwapiv1.SectionName("bedrock")
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	sig, med := int32(signaling), int32(media)
	name, rtc := "bedrock", "bedrock-rtc"
	return routing.Input{
		Classes: []gwapiv1.GatewayClass{{Name: "c", Spec: gwapiv1.GatewayClassSpec{ControllerName: controller}}},
		Gateways: []gwapiv1.Gateway{{Namespace: "infra", Name: "gw",
			Spec: gwapiv1.GatewaySpec{GatewayClassName: "c", Listeners: []gwapiv1.Listener{{
				Name: section, Port: port, Protocol: gatewayv1alpha1.ListenerProtocolBedrock,
				AllowedRoutes: &gwapiv1.AllowedRoutes{Namespaces: &gwapiv1.RouteNamespaces{From: &all}},
			}}}}},
		Routes: []gatewayv1alpha1.MinecraftRoute{{
			Namespace: "t", Name: "srv", UID: "uid-srv", ResourceVersion: "1",
			Spec: gatewayv1alpha1.MinecraftRouteSpec{
				ParentRefs:  []gwapiv1.ParentReference{{Namespace: new(gwapiv1.Namespace("infra")), Name: "gw", SectionName: &section}},
				Hostnames:   []gwapiv1.Hostname{"play.example.com"},
				BackendRef:  gatewayv1alpha1.BackendRef{Name: "srv", Port: 19132},
				BedrockPort: new(int32(19132)),
				Unavailable: &gatewayv1alpha1.UnavailableResponse{MOTD: "Sleeping", WakeOnJoin: true},
			},
		}},
		Services: map[types.NamespacedName]*corev1.Service{{Namespace: "t", Name: "srv"}: {
			Namespace: "t", Name: "srv",
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
				{Name: name, Port: 19132, Protocol: tcp}, {Name: rtc, Port: 19132, Protocol: udp},
			}},
		}},
		EndpointSlices: map[types.NamespacedName][]discoveryv1.EndpointSlice{{Namespace: "t", Name: "srv"}: {{
			AddressType: discoveryv1.AddressTypeIPv4,
			Ports:       []discoveryv1.EndpointPort{{Name: &name, Port: &sig, Protocol: &tcp}, {Name: &rtc, Port: &med, Protocol: &udp}},
			Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"127.0.0.1"}}},
		}}},
	}
}

// waitChanged waits until cond holds, checking after each change of the
// data plane's sockets.
func waitChanged(t *testing.T, d *Dataplane, what string, cond func() bool) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for !cond() {
		select {
		case <-d.Changed():
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func twoBedrockWorlds(t *testing.T, in, second routing.Input) *routing.Snapshot {
	t.Helper()
	port := in.Gateways[0].Spec.Listeners[0].Port
	src := types.NamespacedName{Namespace: "t", Name: "srv"}
	dst := types.NamespacedName{Namespace: "t", Name: "other"}
	r := second.Routes[0]
	r.Name, r.UID, r.Spec.Hostnames[0], r.Spec.BackendRef.Name = "other", "uid-other", "other.example.com", "other"
	in.Routes = append(in.Routes, r)
	in.Services[dst] = second.Services[src]
	in.Services[dst].Name = dst.Name
	in.EndpointSlices[dst] = second.EndpointSlices[src]
	snap := routing.Build(routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Bedrock: true}, in)
	if snap.Ports[port] == nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	return snap
}

// The whole Bedrock path over loopback sockets: signaling through the
// listener's TCP socket, media through its UDP socket, a listener removed
// and added again while a session continues, and the shutdown.
func TestBedrockDataplane(t *testing.T) {
	sdp := newSDPBackend(t)
	media, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer media.Close()
	port := freeBedrockPort(t)
	// Two Bedrock-only Services on one listener. Neither has a Java port.
	in := bedrockInput(port, sdp.srv.Listener.Addr().(*net.TCPAddr).Port, media.LocalAddr().(*net.UDPAddr).Port)
	other := newSDPBackend(t)
	other.answer = strings.Replace(other.answer, "SrvUfragXyZ1", "OtherUfrag", 1)
	otherMedia, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer otherMedia.Close()
	second := bedrockInput(port, other.srv.Listener.Addr().(*net.TCPAddr).Port, otherMedia.LocalAddr().(*net.UDPAddr).Port)
	snap := twoBedrockWorlds(t, in, second)
	hooks := &fakeHooks{}
	log := slog.New(slog.DiscardHandler)
	d := New(Options{BindAddress: "127.0.0.1", ShutdownTimeout: time.Second, Log: log,
		Java:    JavaOptions{Hooks: hooks, Log: log},
		Bedrock: BedrockOptions{AdvertiseAddresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, Hooks: hooks, Log: log}})
	d.Apply(snap)
	d.SetServing(time.Now().Add(time.Hour))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- d.Run(ctx) }()
	bound := func() bool { err, ok := d.Binds()[port]; return ok && err == nil }
	waitChanged(t, d, "the listener", bound)

	base := "http://127.0.0.1:" + strconv.Itoa(int(port))
	do := func(host, method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		req.Host = host + ":" + strconv.Itoa(int(port))
		if body != "" {
			req.Header.Set("Content-Type", "application/sdp")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, body := do("play.example.com", http.MethodGet, "/v1/join", ""); code != 200 || !strings.Contains(body, `"A Server"`) {
		t.Fatalf("status = %d %q", code, body)
	}
	code, answer := do("play.example.com", http.MethodPost, "/v1/join/7", offer)
	if want := "a=candidate:1 1 udp 2130706431 127.0.0.1 " + strconv.Itoa(int(port)) + " typ host\r\n"; code != 200 || !strings.Contains(answer, want) {
		t.Fatalf("answer = %d %q", code, answer)
	}

	if code, body := do("Other.Example.Com", "POST", "/v1/join/session-123", offer); code != 200 || !strings.Contains(body, "OtherUfrag") {
		t.Fatalf("second offer: %d %s", code, body)
	}
	client, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:"+strconv.Itoa(int(port)))))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	buf := make([]byte, 2048)
	roundTrip := func(what string) {
		t.Helper()
		out := []byte(what)
		if what == "stun" {
			out = bindingRequest("SrvUfragXyZ1:Cl1E")
		}
		if _, err := client.Write(out); err != nil {
			t.Fatal(err)
		}
		_ = media.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, from, err := media.ReadFrom(buf)
		if err != nil || string(buf[:n]) != string(out) {
			t.Fatalf("%s: backend read %q, %v", what, buf[:n], err)
		}
		if _, err := media.WriteTo([]byte("re:"+what), from); err != nil {
			t.Fatal(err)
		}
		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, err = client.Read(buf)
		if err != nil || string(buf[:n]) != "re:"+what {
			t.Fatalf("%s: client read %q, %v", what, buf[:n], err)
		}
	}
	roundTrip("stun")
	// Same client IP, separate ICE sessions. Traffic must stay on its
	// own backend even when the two joins are interleaved.
	otherClient, err := net.DialUDP("udp", nil, client.RemoteAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer otherClient.Close()
	first := bindingRequest("OtherUfrag:Cl1E")
	if _, err := otherClient.Write(first); err != nil {
		t.Fatal(err)
	}
	if err := otherMedia.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, _, err := otherMedia.ReadFrom(buf); err != nil || string(buf[:n]) != string(first) {
		t.Fatalf("second backend: %v", err)
	}
	roundTrip("dtls")

	// Removing the listener closes its signaling socket, but the session
	// continues; when the listener comes back, the relay serves it again.
	d.Apply(&routing.Snapshot{})
	waitChanged(t, d, "the listener to close", func() bool { _, ok := d.Binds()[port]; return !ok })
	if c, err := net.Dial("tcp", base[len("http://"):]); err == nil {
		c.Close()
		t.Error("the signaling socket is still open")
	}
	roundTrip("while removed")
	d.Apply(snap)
	waitChanged(t, d, "the listener to open again", bound)
	if code, _ := do("play.example.com", http.MethodGet, "/v1/join", ""); code != 200 {
		t.Errorf("status after reopening = %d", code)
	}
	roundTrip("reopened")

	// On shutdown the session continues until the shutdown timeout.
	cancel()
	roundTrip("shutting down")
	select {
	case err := <-ran:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return")
	}
	if c, err := net.Dial("tcp", base[len("http://"):]); err == nil {
		c.Close()
		t.Error("the signaling socket is open after shutdown")
	}
	if pc, err := net.ListenPacket("udp", "127.0.0.1:"+strconv.Itoa(int(port))); err != nil {
		t.Errorf("the relay socket is still bound after shutdown: %v", err)
	} else {
		pc.Close()
	}
}

func TestBedrockHTTPS(t *testing.T) {
	// Use Go's trusted example.com test certificate on the real listener.
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	client := fixture.Client()
	tr := client.Transport.(*http.Transport)
	tr.TLSClientConfig.ServerName = "example.com"
	client.Timeout = 3 * time.Second
	port := freeBedrockPort(t)
	backend := newSDPBackend(t)
	in := bedrockInput(port, backend.srv.Listener.Addr().(*net.TCPAddr).Port, 19132)
	in.Routes[0].Spec.Hostnames[0] = "example.com"
	hooks := &fakeHooks{}
	log := slog.New(slog.DiscardHandler)
	d := New(Options{BindAddress: "127.0.0.1", ShutdownTimeout: time.Second, Log: log,
		Java:    JavaOptions{Hooks: hooks, Log: log},
		Bedrock: BedrockOptions{TLSConfig: fixture.TLS.Clone(), AdvertiseAddresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, Hooks: hooks, Log: log}})
	d.Apply(routing.Build(routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Bedrock: true}, in))
	d.SetServing(time.Now().Add(time.Hour))
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- d.Run(ctx) }()
	defer func() {
		client.CloseIdleConnections()
		cancel()
		if err := <-ran; err != nil {
			t.Error(err)
		}
	}()
	waitChanged(t, d, "TLS listener", func() bool { err, ok := d.Binds()[port]; return ok && err == nil })
	for host, want := range map[string]int{"example.com": http.StatusOK, "different.example.com": http.StatusMisdirectedRequest} {
		req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+strconv.Itoa(int(port))+"/v1/join", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s: got %d, want %d", host, res.StatusCode, want)
		}
	}
}

func TestListenerProtocolChange(t *testing.T) {
	const port = 19132
	const host = "play.example.com"
	d := New(Options{})
	d.SetServing(time.Now().Add(time.Hour))
	in := bedrockInput(port, 19132, 19133)
	for _, protocol := range []gwapiv1.ProtocolType{gatewayv1alpha1.ListenerProtocolBedrock, gatewayv1alpha1.ListenerProtocol} {
		if protocol == gatewayv1alpha1.ListenerProtocol {
			in.Routes[0].Spec.BedrockPort = nil
		}
		in.Gateways[0].Spec.Listeners[0].Protocol = protocol
		d.Apply(routing.Build(routing.Options{ControllerName: gatewayv1alpha1.ControllerName, Bedrock: true}, in))
		java, _ := d.java.router.Route(port, host)
		bedrock, _ := d.bedrock.router.Route(port, host)
		if (java != nil) != (protocol == gatewayv1alpha1.ListenerProtocol) || (bedrock != nil) != (protocol == gatewayv1alpha1.ListenerProtocolBedrock) {
			t.Errorf("%s listener matched Java=%t Bedrock=%t", protocol, java != nil, bedrock != nil)
		}
	}
	// Past the Lease deadline neither router looks up a route.
	d.SetServing(time.Now())
	_, java := d.java.router.Route(port, host)
	if _, bedrock := d.bedrock.router.Route(port, host); java || bedrock {
		t.Errorf("serving after the deadline: Java=%t Bedrock=%t", java, bedrock)
	}
}
