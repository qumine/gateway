package dataplane

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/qumine/gateway/nethernet"
	"github.com/qumine/gateway/routing"
)

var (
	bedrockListenerPort = int32(19132)
	signalingEndpoint   = netip.MustParseAddrPort("10.0.0.1:19132")
	mediaEndpoint       = netip.MustParseAddrPort("10.0.0.1:19133")
	advertise           = []netip.Addr{netip.MustParseAddr("203.0.113.7")}
)

func bedrockBinding(name string, ready bool) *routing.Binding {
	b := binding(name, ready)
	b.Bedrock = &routing.Backend{Resolved: true}
	if ready {
		b.Bedrock.Endpoints = []netip.AddrPort{signalingEndpoint}
		b.Bedrock.Media = []netip.AddrPort{mediaEndpoint}
	}
	return b
}

// sdpBackend is a backend's signaling server: it answers the status, and
// offers with answer, recording what it received.
type sdpBackend struct {
	srv    *httptest.Server
	answer string
	code   int

	mu   sync.Mutex
	reqs []*http.Request
	body []string
}

func newSDPBackend(t *testing.T) *sdpBackend {
	b := &sdpBackend{answer: strings.Join(answerLines, "\r\n") + "\r\n", code: http.StatusOK}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.reqs = append(b.reqs, r)
		b.body = append(b.body, string(body))
		answer, code := b.answer, b.code
		b.mu.Unlock()
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Backend", "geyser")
			_, _ = io.WriteString(w, `{"name":"A Server","level":"world","protocol":944,"version":"26.60","players":3,"maxPlayers":20,"gameType":0}`)
			return
		}
		w.Header().Set("Content-Type", "application/sdp")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *sdpBackend) received() ([]*http.Request, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reqs, b.body
}

// dial connects every signaling address to the backend.
func (b *sdpBackend) dial(ctx context.Context, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", b.srv.Listener.Addr().String())
}

var answerLines = []string{
	"v=0",
	"o=- 8123412341234 2 IN IP4 0.0.0.0",
	"s=-",
	"t=0 0",
	"a=group:BUNDLE 0",
	"m=application 9 UDP/DTLS/SCTP webrtc-datachannel",
	"c=IN IP4 0.0.0.0",
	"a=setup:active",
	"a=mid:0",
	"a=sctp-port:5000",
	"a=ice-ufrag:SrvUfragXyZ1",
	"a=ice-pwd:serverpasswordserverpassw",
	"a=candidate:1 1 udp 2130706431 10.42.0.17 19132 typ host",
	"a=end-of-candidates",
}

var offer = strings.Join([]string{
	"v=0",
	"o=- 4611731400430051336 2 IN IP4 127.0.0.1",
	"s=-",
	"t=0 0",
	"m=application 9 UDP/DTLS/SCTP webrtc-datachannel",
	"c=IN IP4 0.0.0.0",
	"a=candidate:1467250027 1 udp 2122260223 192.168.1.20 54321 typ host generation 0",
	"a=end-of-candidates",
	"a=ice-ufrag:Cl1E",
	"a=ice-pwd:clientpasswordclientpass24",
	"a=mid:0",
}, "\r\n") + "\r\n"

type signalingTest struct {
	router  *fakeRouter
	hooks   *fakeHooks
	backend *sdpBackend
	b       *Bedrock
	relay   *relay
	h       http.Handler
}

func newSignalingTest(t *testing.T, opts BedrockOptions) *signalingTest {
	st := &signalingTest{hooks: &fakeHooks{}, backend: newSDPBackend(t),
		router: &fakeRouter{b: map[string]*routing.Binding{"play.example.com": bedrockBinding("srv", true)}}}
	opts.AdvertiseAddresses = advertise
	opts.Hooks = st.hooks
	opts.Log = slog.New(slog.DiscardHandler)
	if opts.Dial == nil {
		opts.Dial = st.backend.dial
	}
	st.b = NewBedrock(st.router, opts)
	pc := newMemPacketConn()
	var conns sync.WaitGroup
	st.relay = st.b.newRelay(t.Context(), pc, bedrockListenerPort, &conns, new(atomic.Int64))
	t.Cleanup(st.relay.stop)
	st.h = &signaling{b: st.b, port: bedrockListenerPort, relay: st.relay}
	return st
}

func (st *signalingTest) do(method, target, host, contentType, body string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Host = host
	req.RemoteAddr = "198.51.100.20:40000"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	st.h.ServeHTTP(w, req)
	return w
}

func TestBedrockStatusProxied(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{})
	w := st.do(http.MethodGet, "/v1/join?x=1", "Play.Example.com:19132", "", "",
		"X-Forwarded-For", "192.0.2.1", "Forwarded", "for=192.0.2.1", "Connection", "close, X-Hop", "X-Hop", "1", "User-Agent", "bedrock")
	if w.Code != http.StatusOK || w.Header().Get("X-Backend") != "geyser" || !strings.Contains(w.Body.String(), `"A Server"`) {
		t.Fatalf("response = %d %v %q", w.Code, w.Header(), w.Body)
	}
	reqs, _ := st.backend.received()
	if len(reqs) != 1 {
		t.Fatalf("backend requests = %d", len(reqs))
	}
	r := reqs[0]
	if got := r.Header.Values("X-Forwarded-For"); len(got) != 1 || got[0] != "198.51.100.20" {
		t.Errorf("X-Forwarded-For = %q", got)
	}
	if r.Header.Get("Forwarded") != "" || r.Header.Get("X-Hop") != "" {
		t.Errorf("forwarding or hop-by-hop headers reached the backend: %v", r.Header)
	}
	if r.Host != "Play.Example.com:19132" || r.URL.RequestURI() != "/v1/join?x=1" || r.Header.Get("User-Agent") != "bedrock" {
		t.Errorf("backend request = %s %s %v", r.Host, r.URL, r.Header)
	}
	if wakes, _, _ := st.hooks.get(); wakes != 0 {
		t.Errorf("wakes = %d", wakes)
	}
}

func TestBedrockNoRoute(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{})
	for _, host := range []string{"", "other.example.com", "10.0.0.1:19132"} {
		if w := st.do(http.MethodGet, "/v1/join", host, "", ""); w.Code != http.StatusNotFound {
			t.Errorf("host %q: %d", host, w.Code)
		}
	}
	st.router.notServing = true
	if w := st.do(http.MethodGet, "/v1/join", "play.example.com", "", ""); w.Code != http.StatusNotFound {
		t.Errorf("not serving: %d", w.Code)
	}
	if reqs, _ := st.backend.received(); len(reqs) != 0 {
		t.Errorf("backend requests = %d", len(reqs))
	}
}

func TestBedrockMethodsAndPaths(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{})
	for _, c := range []struct {
		method, target, contentType, body string
		code                              int
		allow                             string
	}{
		{http.MethodPost, "/v1/join", "application/sdp", offer, http.StatusMethodNotAllowed, "GET"},
		{http.MethodGet, "/v1/join/1", "", "", http.StatusMethodNotAllowed, "POST"},
		{http.MethodPost, "/v1/join/..", "application/sdp", offer, http.StatusBadRequest, ""},
		{http.MethodPost, "/v1/join/id%2Fnested", "application/sdp", offer, http.StatusBadRequest, ""},
		{http.MethodPost, "/v1/join/1", "", offer, http.StatusUnsupportedMediaType, ""},
		{http.MethodPost, "/v1/join/1", "text/plain", offer, http.StatusUnsupportedMediaType, ""},
		{http.MethodPost, "/v1/join/1", "application/sdp", strings.Repeat("a=x\r\n", 64<<10/5+1), http.StatusRequestEntityTooLarge, ""},
		{http.MethodPost, "/v1/join/1", "application/sdp", "v=0\x00\r\n", http.StatusBadRequest, ""},
	} {
		w := st.do(c.method, c.target, "play.example.com", c.contentType, c.body)
		if w.Code != c.code || w.Header().Get("Allow") != c.allow {
			t.Errorf("%s %s (%s): %d, Allow %q; want %d", c.method, c.target, c.contentType, w.Code, w.Header().Get("Allow"), c.code)
		}
	}
	if reqs, _ := st.backend.received(); len(reqs) != 0 {
		t.Errorf("backend requests = %d", len(reqs))
	}
}

func TestBedrockStatusUnavailable(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{WakePolicy: OnDiscovery})
	// The status the backend gave before is remembered for its version.
	if w := st.do(http.MethodGet, "/v1/join", "play.example.com", "", ""); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	failing := func(context.Context, string) (net.Conn, error) { return nil, errors.New("refused") }
	for i, c := range []struct {
		name string
		b    *routing.Binding
		dial func(context.Context, string) (net.Conn, error)
	}{
		{"no ready endpoint", bedrockBinding("srv", false), nil},
		{"drained", func() *routing.Binding { b := bedrockBinding("srv", true); b.Drain = true; return b }(), nil},
		{"unresolved", func() *routing.Binding {
			b := bedrockBinding("srv", true)
			b.Bedrock = &routing.Backend{Message: "no port"}
			return b
		}(), nil},
		{"dial failed", bedrockBinding("srv", true), failing},
	} {
		c.b.Unavailable.BedrockVersion = "26.50"
		c.b.Unavailable.BedrockProtocol = 924
		st.router.set("play.example.com", c.b)
		if c.dial != nil {
			st.b.opts.Dial = c.dial
		}
		w := st.do(http.MethodGet, "/v1/join", "play.example.com", "", "")
		var got nethernet.Status
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: response = %d %v %q", c.name, w.Code, w.Header(), w.Body)
		}
		want := nethernet.Status{Name: "§7Sleeping\n§8Join to wake me up", Protocol: 944, Version: "26.60"}
		if got != want {
			t.Errorf("%s: status = %+v, want %+v", c.name, got, want)
		}
		if wakes, _, _ := st.hooks.get(); wakes != i+1 {
			t.Errorf("%s: wakes = %d, want %d", c.name, wakes, i+1)
		}
	}

	// A route never seen available has no version; one that does not wake
	// on join requests no wake.
	b := bedrockBinding("other", false)
	b.Unavailable.WakeOnJoin = false
	st.router.set("play.example.com", b)
	w := st.do(http.MethodGet, "/v1/join", "play.example.com", "", "")
	if w.Body.String() != `{"name":"§7Sleeping\n§8Join to wake me up","level":"","protocol":0,"version":"","players":0,"maxPlayers":0,"gameType":0}` {
		t.Errorf("status = %s", w.Body)
	}
	if wakes, _, _ := st.hooks.get(); wakes != 4 {
		t.Errorf("wakes = %d, want 4", wakes)
	}
	// Without an unavailable response there is nothing to show.
	b.Unavailable = nil
	if w := st.do(http.MethodGet, "/v1/join", "play.example.com", "", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("without unavailable: %d", w.Code)
	}
}

func TestBedrockJoin(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{AdvertisePort: 30132})
	w := st.do(http.MethodPost, "/v1/join/12345678901234567890", "play.example.com:19132", "application/sdp", offer)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/sdp" {
		t.Fatalf("response = %d %v %q", w.Code, w.Header(), w.Body)
	}
	// The client gets the answer with the relay as the only candidate.
	if strings.Contains(w.Body.String(), "10.42.0.17") ||
		!strings.Contains(w.Body.String(), "a=ice-ufrag:SrvUfragXyZ1") ||
		!strings.Contains(w.Body.String(), "a=candidate:1 1 udp 2130706431 203.0.113.7 30132 typ host\r\n") {
		t.Errorf("answer = %q", w.Body)
	}
	// The backend gets the offer without candidates.
	reqs, bodies := st.backend.received()
	if len(reqs) != 1 || reqs[0].Host != "play.example.com:19132" ||
		!strings.Contains(bodies[0], "a=ice-ufrag:Cl1E") || strings.Contains(bodies[0], "candidate") ||
		reqs[0].URL.Path != "/v1/join/12345678901234567890" || reqs[0].Header.Get("Content-Type") != "application/sdp" ||
		reqs[0].Header.Get("X-Forwarded-For") != "198.51.100.20" {
		t.Errorf("backend got %v %q", reqs, bodies)
	}
	// The answer's username fragment is bindable to the media endpoint.
	st.relay.mu.Lock()
	p := st.relay.pending["SrvUfragXyZ1"]
	st.relay.mu.Unlock()
	if p == nil || p.media != mediaEndpoint || p.client != netip.MustParseAddr("198.51.100.20") || p.route.Name != "srv" {
		t.Errorf("pending = %+v", p)
	}
	if wakes, _, _ := st.hooks.get(); wakes != 0 {
		t.Errorf("wakes = %d", wakes)
	}

	// The same username fragment again is refused.
	if w := st.do(http.MethodPost, "/v1/join/1", "play.example.com", "application/sdp", offer); w.Code != http.StatusServiceUnavailable {
		t.Errorf("same ufrag: %d", w.Code)
	}
	// A backend that reads the offer must return its final rejection even when the client used Expect.
	st.backend.code, st.backend.answer = http.StatusForbidden, "banned"
	if w := st.do(http.MethodPost, "/v1/join/1", "play.example.com", "application/sdp", offer, "Expect", "100-continue"); w.Code != http.StatusForbidden || w.Body.String() != "banned" {
		t.Errorf("forbidden: %d %q", w.Code, w.Body)
	}
	st.relay.mu.Lock()
	n := len(st.relay.pending)
	st.relay.mu.Unlock()
	if n != 1 {
		t.Errorf("pending registrations = %d", n)
	}
}

func TestBedrockJoinUnavailable(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{})
	st.router.set("play.example.com", bedrockBinding("srv", false))
	w := st.do(http.MethodPost, "/v1/join/1", "play.example.com", "application/sdp", offer)
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != "Starting.\nTry again soon." ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("response = %d %v %q", w.Code, w.Header(), w.Body)
	}
	if wakes, _, _ := st.hooks.get(); wakes != 1 {
		t.Errorf("wakes = %d", wakes)
	}
	// A route that changes during the dial answers as it is after. Neither
	// a replica that stopped serving nor a replaced route requests a wake.
	for _, c := range []struct {
		name   string
		change func(r *fakeRouter, b *routing.Binding)
		body   string
		wakes  int
	}{
		{"drained", func(_ *fakeRouter, b *routing.Binding) { b.Drain = true }, "Changed.", 1},
		{"recreated", func(_ *fakeRouter, b *routing.Binding) { b.Route.UID = "new" }, "Changed.", 0},
		{"media replaced", func(_ *fakeRouter, b *routing.Binding) { b.Bedrock.Media[0] = signalingEndpoint }, "Changed.", 1},
		{"stopped serving", func(r *fakeRouter, _ *routing.Binding) { r.notServing = true }, defaultDisconnectMessage, 0},
	} {
		st := newSignalingTest(t, BedrockOptions{})
		st.b.opts.Dial = func(ctx context.Context, a string) (net.Conn, error) {
			b := bedrockBinding("srv", true)
			b.Unavailable.DisconnectMessage = "Changed."
			c.change(st.router, b)
			st.router.set("play.example.com", b)
			return st.backend.dial(ctx, a)
		}
		w := st.do(http.MethodPost, "/v1/join/1", "play.example.com", "application/sdp", offer)
		wakes, _, _ := st.hooks.get()
		if w.Code != http.StatusServiceUnavailable || w.Body.String() != c.body || wakes != c.wakes {
			t.Errorf("%s during the dial: %d %q, %d wakes; want 503 %q, %d", c.name, w.Code, w.Body, wakes, c.body, c.wakes)
		}
		if reqs, _ := st.backend.received(); len(reqs) != 0 {
			t.Errorf("%s during the dial: backend requests = %d", c.name, len(reqs))
		}
	}
}

func TestBedrockJoinLimits(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{MaxSessionsPerIP: 2})
	for i := range 3 {
		st.backend.answer = strings.ReplaceAll(strings.Join(answerLines, "\r\n")+"\r\n", "SrvUfragXyZ1", "Ufrag"+string(rune('A'+i)))
		w := st.do(http.MethodPost, "/v1/join/1", "play.example.com", "application/sdp", offer)
		if want := []int{200, 200, 503}[i]; w.Code != want {
			t.Errorf("join %d: %d %q, want %d", i, w.Code, w.Body, want)
		}
	}
	// The third was refused before reaching the backend.
	if reqs, _ := st.backend.received(); len(reqs) != 2 {
		t.Errorf("backend requests = %d", len(reqs))
	}
	// A stopped relay refuses joins.
	st.relay.stop()
	if w := st.do(http.MethodPost, "/v1/join/1", "play.example.com", "application/sdp", offer); w.Code != http.StatusServiceUnavailable {
		t.Errorf("stopped: %d", w.Code)
	}
	if l := st.b.limits; l.total != 0 || len(l.byIP) != 0 {
		t.Errorf("limits after stop = %d %v", l.total, l.byIP)
	}
}

func TestBedrockWakePolicies(t *testing.T) {
	for _, p := range []struct {
		policy, route string
		want          int
	}{{"", "", 1}, {OnJoin, "", 1}, {Disabled, "", 0}, {OnDiscovery, "", 2},
		{OnJoin, OnDiscovery, 1}, {OnDiscovery, OnJoin, 1}, {OnDiscovery, Disabled, 0}, {Disabled, OnDiscovery, 0}} {
		st := newSignalingTest(t, BedrockOptions{WakePolicy: p.policy})
		b := bedrockBinding("sleeping", false)
		u := b.Unavailable
		u.BedrockWakePolicy = p.route
		u.SleepingMOTD, u.StartupMessage = "Join to start", "Starting now"
		u.BedrockVersion, u.BedrockProtocol = "26.60", 944
		st.router.set("play.example.com", b)
		name, msg := string(u.SleepingMOTD), string(u.StartupMessage)
		if p.want == 0 {
			name, msg = string(u.MOTD), string(u.DisconnectMessage)
		}
		w := st.do("GET", "/v1/join", "play.example.com", "", "")
		var got nethernet.Status
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got != (nethernet.Status{Name: name, Version: "26.60", Protocol: 944}) {
			t.Fatalf("policy %q: status = %d %s", p.policy, w.Code, w.Body)
		}
		if w := st.do("POST", "/v1/join/id-123", "play.example.com", "application/sdp", offer); w.Code != 503 || w.Body.String() != msg {
			t.Fatalf("policy %q: join = %d %s", p.policy, w.Code, w.Body)
		}
		off := bedrockBinding("stopped", false)
		off.Unavailable.WakeOnJoin = false
		st.router.set("play.example.com", off)
		st.do("POST", "/v1/join/1", "play.example.com", "application/sdp", offer)
		if wakes, _, _ := st.hooks.get(); wakes != p.want {
			t.Errorf("policy %q: %d wakes, want %d", p.policy, wakes, p.want)
		}
	}
}

// A client leaving during signaling must not wake the backend or wait for its timeout.
func TestBedrockCanceledSignaling(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{WakePolicy: OnDiscovery})
	ctx, cancel := context.WithCancel(t.Context())
	st.b.opts.Dial = func(context.Context, string) (net.Conn, error) {
		cancel()
		return nil, context.Canceled
	}
	st.h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://play.example.com/v1/join", nil))

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		conn, server := net.Pipe()
		defer server.Close()
		st.b.opts.Dial = func(context.Context, string) (net.Conn, error) { return conn, nil }
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://play.example.com/v1/join/1", strings.NewReader(offer))
		req.Header.Set("Content-Type", "application/sdp")
		done := make(chan struct{})
		go func() {
			defer close(done)
			st.h.ServeHTTP(httptest.NewRecorder(), req)
		}()
		synctest.Wait() // The backend has not read the offer.
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("canceled join waited for the backend timeout")
		}
	})
	if wakes, _, _ := st.hooks.get(); wakes != 0 {
		t.Errorf("canceled requests issued %d wakes", wakes)
	}
}

// A failed body read cancels the request context, but the client may still be
// reading. Only a real connection shows that it gets an answer.
func TestBedrockUnreadableOffer(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{})
	srv := st.b.server(bedrockListenerPort, st.relay)
	srv.ReadTimeout = 200 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	for _, c := range []struct {
		name, body string
		closeWrite bool
	}{
		{"truncated", "Content-Length: 100\r\n\r\nv=0\r\n", true},
		{"stalled", "Content-Length: 100\r\n\r\nv=0\r\n", false},
		{"invalid chunk", "Transfer-Encoding: chunked\r\n\r\nzz\r\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.WriteString(conn, "POST /v1/join/1 HTTP/1.1\r\nHost: play.example.com\r\nContent-Type: application/sdp\r\n"+c.body); err != nil {
				t.Fatal(err)
			}
			if c.closeWrite {
				_ = conn.(*net.TCPConn).CloseWrite()
			}
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusBadRequest {
				t.Errorf("answer = %s with body %q, want 400", res.Status, body)
			}
		})
	}
}

func TestInvalidAnswerLog(t *testing.T) {
	st := newSignalingTest(t, BedrockOptions{})
	var logs bytes.Buffer
	st.b.opts.Log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st.backend.answer = strings.Replace(st.backend.answer, "SrvUfragXyZ1", "private-fragment!", 1)
	w := st.do(http.MethodPost, "/v1/join/private-network-id", "play.example.com", "application/sdp", offer)
	if w.Code != http.StatusBadGateway || !strings.Contains(logs.String(), "invalid SDP answer") || strings.Contains(logs.String(), "private-") {
		t.Fatalf("status %d, expected sanitized backend diagnostic", w.Code)
	}
}

func TestBedrockPendingJoinRechecksRoute(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*routing.Binding)
	}{
		{"drain", func(b *routing.Binding) { b.Drain = true }},
		{"replacement", func(b *routing.Binding) { b.Route.UID = "new" }},
		{"lost endpoints", func(b *routing.Binding) { b.Bedrock = &routing.Backend{Resolved: true} }},
		{"changed signaling", func(b *routing.Binding) { b.Bedrock.Endpoints[0] = endpoint }},
		{"changed media", func(b *routing.Binding) { b.Bedrock.Media[0] = endpoint }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var network memNet
			st := newSignalingTest(t, BedrockOptions{DialUDP: network.dial, MaxSessions: 1})
			const host = "play.example.com"
			if w := st.do(http.MethodPost, "/v1/join/1", host, "application/sdp", offer); w.Code != http.StatusOK {
				t.Fatalf("join returned %d", w.Code)
			}
			b := bedrockBinding("srv", true)
			tc.change(b)
			st.router.set(host, b)
			st.relay.receive(netip.MustParseAddrPort("198.51.100.20:50000"), bindingRequest("SrvUfragXyZ1:Cl1E"))
			if len(network.all()) != 0 || len(st.relay.pending) != 0 || st.b.limits.total != 0 {
				t.Fatal("stale join dialed media or retained its slot")
			}
		})
	}
}

// Admission and continuation differ during startup. A controller can clear
// wakeOnJoin and drain together before the endpoint pair becomes ready.
func TestBedrockJoinWait(t *testing.T) {
	const host = "sleep.example.com"
	for _, outcome := range []string{"ready", "timeout", "cancel", "replace", "disabled", "removed", "stopped"} {
		t.Run(outcome, func(t *testing.T) {
			st := newSignalingTest(t, BedrockOptions{JoinWaitTimeout: time.Second})
			b := bedrockBinding("sleep", false)
			b.Drain = true
			b.Unavailable.BedrockJoinWaitTimeout = &metav1.Duration{Duration: 10 * time.Second}
			if outcome == "ready" {
				b.Unavailable.BedrockJoinWaitTimeout.Duration = 100 * time.Millisecond
			}
			st.router.set(host, b)
			synctest.Test(t, func(t *testing.T) {
				st.relay.done = make(chan struct{})
				defer st.relay.stop()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://"+host+"/v1/join/1", strings.NewReader(offer))
				req.Header.Set("Content-Type", "application/sdp")
				w := httptest.NewRecorder()
				start := time.Now()
				done := make(chan struct{})
				go func() { defer close(done); st.h.ServeHTTP(w, req) }()
				synctest.Wait()
				if st.b.waiters.total != 1 {
					t.Fatal("missing wait reservation")
				}
				if outcome == "cancel" {
					st.b.waiters.perIP = 1
					other := httptest.NewRecorder()
					second := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://"+host+"/v1/join/2", strings.NewReader(offer))
					second.Header.Set("Content-Type", "application/sdp")
					st.h.ServeHTTP(other, second)
					if other.Code != 503 || !time.Now().Equal(start) {
						t.Fatal("over-capacity join waited")
					}
				}
				cur := bedrockBinding("sleep", false)
				cur.Unavailable.BedrockJoinWaitTimeout = b.Unavailable.BedrockJoinWaitTimeout
				cur.Unavailable.WakeOnJoin = false
				switch outcome {
				case "disabled":
					cur.Unavailable.BedrockWakePolicy = Disabled
				case "removed":
					cur.Unavailable.BedrockJoinWaitTimeout = nil
				case "stopped":
					cur.Drain = true
				case "replace":
					cur = bedrockBinding("other", true)
				}
				st.router.set(host, cur)
				switch outcome {
				case "ready":
					time.Sleep(30 * time.Millisecond)
					if got := st.do("POST", "/v1/join/2", host, "application/sdp", offer); got.Code != 503 {
						t.Fatal(got.Code)
					}
					if got := st.do("GET", joinPath, "play.example.com", "", ""); got.Header().Get("X-Backend") != "geyser" {
						t.Fatal("other hostname blocked")
					}
					next := *cur
					next.Bedrock = bedrockBinding("sleep", true).Bedrock
					st.router.set(host, &next)
				case "cancel":
					cancel()
				}
				<-done
				if st.b.waiters.total != 0 {
					t.Fatal("leaked waiter")
				}
				want := 1
				if outcome == "cancel" {
					want++ // Even over capacity, the second join can request a wake.
				}
				if wakes, _, _ := st.hooks.get(); wakes != want {
					t.Fatalf("got %d wakes", wakes)
				}
				elapsed := time.Since(start)
				switch outcome {
				case "ready":
					reqs, _ := st.backend.received()
					if w.Code != 200 || len(reqs) != 2 || reqs[1].Method != http.MethodPost {
						t.Fatalf("status %d requests %d", w.Code, len(reqs))
					}
				case "cancel":
					if elapsed != 0 {
						t.Fatal("cancellation waited for timer")
					}
				default:
					if w.Code != 503 || (elapsed == time.Second) != (outcome == "timeout") {
						t.Fatalf("status %d after %v", w.Code, elapsed)
					}
				}
			})
		})
	}
}
