package minecraft

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestVarInt(t *testing.T) {
	for _, tc := range []struct {
		v    int32
		wire string
	}{
		{0, "00"}, {127, "7f"}, {128, "8001"}, {25565, "ddc701"},
		{math.MaxInt32, "ffffffff07"}, {-1, "ffffffff0f"}, {math.MinInt32, "8080808008"},
	} {
		if got := hex.EncodeToString(AppendVarInt(nil, tc.v)); got != tc.wire {
			t.Errorf("AppendVarInt(%d) = %s, want %s", tc.v, got, tc.wire)
		}
		b, _ := hex.DecodeString(tc.wire)
		r := bytes.NewReader(b)
		if got, err := ReadVarInt(r); err != nil || got != tc.v || r.Len() != 0 {
			t.Errorf("ReadVarInt(%s) = %d (%d bytes left, %v), want %d", tc.wire, got, r.Len(), err, tc.v)
		}
	}
	if _, err := ReadVarInt(bytes.NewReader([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x01})); !errors.Is(err, errVarIntTooLong) {
		t.Errorf("6-byte VarInt: err = %v, want errVarIntTooLong", err)
	}
	if _, err := ReadVarInt(bytes.NewReader([]byte{0x80})); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated VarInt: err = %v, want ErrUnexpectedEOF", err)
	}
}

func handshake(h Handshake) []byte {
	p := AppendVarInt([]byte{packetHandshake}, h.ProtocolVersion)
	p = AppendString(p, h.ServerAddress)
	p = binary.BigEndian.AppendUint16(p, h.ServerPort)
	return AppendVarInt(p, int32(h.Intent))
}

func handshakeFrame(h Handshake) []byte {
	p := handshake(h)
	return append(AppendVarInt(nil, int32(len(p))), p...)
}

func TestParseHandshakeRejects(t *testing.T) {
	valid := handshake(Handshake{ProtocolVersion: 767, ServerAddress: "a.example.com", ServerPort: 25565, Intent: IntentStatus})
	cases := map[string][]byte{
		"wrong packet id": append([]byte{0x01}, valid[1:]...),
		"truncated":       valid[:len(valid)-3],
		"unknown intent":  append(bytes.Clone(valid[:len(valid)-1]), 0x04),
		"string too long": handshake(Handshake{ServerAddress: strings.Repeat("a", maxServerAddress+1), Intent: IntentLogin}),
		"string past end": {0x00, 0x01, 0x7f, 'a'},
		"negative strlen": append([]byte{0x00, 0x01}, AppendVarInt(nil, -5)...),
		"overlong varint": {0x00, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01},
	}
	for name, payload := range cases {
		if _, err := ParseHandshake(payload); !errors.Is(err, errMalformed) {
			t.Errorf("%s: err = %v, want errMalformed", name, err)
		}
	}
	// Trailing bytes are left to the backend.
	if _, err := ParseHandshake(append(bytes.Clone(valid), 0x00)); err != nil {
		t.Errorf("trailing byte: %v", err)
	}
}

func TestReadFrameLimits(t *testing.T) {
	// A length prefix announcing more than the limit is rejected before
	// anything else is read.
	big := AppendVarInt(nil, MaxHandshake+1)
	if _, _, err := ReadFrame(bufio.NewReader(bytes.NewReader(big)), MaxHandshake); !errors.Is(err, errFrameTooLarge) {
		t.Errorf("oversized frame: err = %v", err)
	}
	huge := AppendVarInt(nil, math.MaxInt32)
	if _, _, err := ReadFrame(bufio.NewReader(bytes.NewReader(huge[:2])), MaxHandshake); !errors.Is(err, errFrameTooLarge) {
		t.Errorf("oversized prefix: err = %v", err)
	}
	if _, _, err := ReadFrame(bufio.NewReader(bytes.NewReader([]byte{0x00})), MaxHandshake); !errors.Is(err, errMalformed) {
		t.Errorf("empty frame: err = %v", err)
	}
	if _, _, err := ReadFrame(bufio.NewReader(bytes.NewReader([]byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x00})), math.MaxInt32); !errors.Is(err, errVarIntTooLong) {
		t.Errorf("long prefix: err = %v", err)
	}
}

func TestServerHostname(t *testing.T) {
	cases := map[string]string{
		"Play.Example.COM.":       "play.example.com",
		"play.example.com.:25565": "play.example.com",
		"2001:db8::1":             "2001:db8::1",
	}
	for in, want := range cases {
		if got := ServerHostname(in); got != want {
			t.Errorf("ServerHostname(%q) = %q, want %q", in, got, want)
		}
	}
}

// legacyPing16 is a 1.6 client's server list ping.
var legacyPing16, _ = hex.DecodeString("fe01fa" + "000b" + "004d0043007c00500069006e00670048006f00730074" + // MC|PingHost
	"000f" + "4e" + "0004" + "0041002e0069006f" + "000063dd") // data length, protocol 78, "A.io", 25565

func TestLegacyPing(t *testing.T) {
	full := legacyPing16
	for i := 3; i < len(full); i++ {
		if _, complete := ParseLegacyPing(full[:i]); complete {
			t.Fatalf("prefix of %d bytes is complete", i)
		}
	}
	p, complete := ParseLegacyPing(full)
	if !complete {
		t.Fatal("1.6 ping is not complete")
	}
	if !p.HasHost || p.ProtocolVersion != 78 || p.Hostname != "A.io" {
		t.Errorf("1.6 ping = %+v", p)
	}
	// A 1.6 server-list reply is a UTF-16 kick with a character count.
	reply := LegacyKickPacket(p, "§7Sleeping\n§8Join")
	const want = "§1\x0078\x00QuMine\x00§7Sleeping §8Join\x000\x000"
	if len(reply) < 3 || reply[0] != 0xff || 3+2*int(binary.BigEndian.Uint16(reply[1:])) != len(reply) || decodeUTF16(reply[3:]) != want {
		t.Errorf("1.6 reply = %x, want %q", reply, want)
	}
	// A wrong channel falls back to the 1.4 form.
	bad := bytes.Clone(full)
	bad[6] = 'X'
	if p, complete := ParseLegacyPing(bad); !complete || p.HasHost {
		t.Errorf("bad channel: %+v %v", p, complete)
	}
	// So does a hostname longer than its data, which must not be sliced.
	bad = bytes.Clone(full)
	bad[30] = 0xff
	if p, complete := ParseLegacyPing(bad); !complete || p.HasHost {
		t.Errorf("bad hostname length: %+v %v", p, complete)
	}
}

// legacyLogin15 is the first packet a 1.5.2 client sends to join.
var legacyLogin15, _ = hex.DecodeString("023d" + "0005" + "00530074006500760065" + "0005" + "0041002e0069006f002e" + "000063dd") // protocol 61, "Steve", "A.io.", 25565

func TestReadLegacyLogin(t *testing.T) {
	raw, host, err := ReadLegacyLogin(bytes.NewReader(append(bytes.Clone(legacyLogin15), 0xFC)))
	if err != nil || host != "a.io" || !bytes.Equal(raw, legacyLogin15) {
		t.Errorf("raw = %x, host = %q, %v", raw, host, err)
	}
	for i := range legacyLogin15 {
		if _, _, err := ReadLegacyLogin(bytes.NewReader(legacyLogin15[:i])); err == nil {
			t.Errorf("a prefix of %d bytes was accepted", i)
		}
	}
	long := bytes.Clone(legacyLogin15)
	long[14] = 1 // a hostname of 261 characters
	// 1.2 sends one string, "name;host:port".
	for name, b := range map[string][]byte{"long hostname": long, "1.2": append([]byte{0x02, 0x00}, legacyLogin15[2:]...)} {
		if _, _, err := ReadLegacyLogin(bytes.NewReader(b)); !errors.Is(err, errMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Legacy clients drop the connection over a longer kick, and need all six
// fields of a status.
func TestLegacyKicksFit(t *testing.T) {
	long := strings.Repeat("é\n", 300)
	for name, b := range map[string][]byte{
		"status": LegacyKickPacket(LegacyPing{HasHost: true, ProtocolVersion: 78}, long),
		"login":  LegacyDisconnectPacket(long),
	} {
		text := decodeUTF16(b[3:])
		if n := int(binary.BigEndian.Uint16(b[1:])); n != 256 || len(b) != 3+2*n || strings.Contains(text, "\n") {
			t.Errorf("%s: %d characters in %d bytes: %q", name, n, len(b), text)
		}
		if name == "status" && len(strings.Split(text, "\x00")) != 6 {
			t.Errorf("status fields = %q", text)
		}
	}
}

// The typed response in the proxy tests cannot distinguish omitted
// player counts from explicit zeros in the server list.
func TestUnavailableStatusPacket(t *testing.T) {
	frame := StatusResponsePacket(UnavailableStatus(767, "§7Sleeping <zzz>\n§8Join"))
	_, got, err := ReadFrame(bufio.NewReader(bytes.NewReader(frame)), 1<<20)
	want := AppendString([]byte{0}, `{"version":{"name":"QuMine","protocol":767},"players":{"max":0,"online":0},"description":{"text":"§7Sleeping <zzz>\n§8Join"}}`)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("status = %q, %v, want %q", got, err, want)
	}
}

// Only the packet ID signals activity. A proxy that tries to decode the
// newest Login Start or key format here would lose older players.
func TestFollowLogin(t *testing.T) {
	const (
		name = "\x05Steve"
		uuid = "0123456789abcdef"
		// One-byte stand-ins for the encrypted secret and verify token.
		key           = "\x01s\x01t"
		keyWithChoice = "\x01s\x01\x01t"
	)
	plugin := Frame(0x02, []byte{1, 0})                             // no plugin response data
	cookie := Frame(0x04, append(AppendString(nil, "test:key"), 0)) // absent cookie
	for _, tc := range []struct {
		version, start, response string
		extra                    []byte
	}{
		{"1.7", name, "\x00\x01s\x00\x01t", nil}, // short lengths
		{"1.13", name, key, plugin},
		{"1.19", name + "\x00", keyWithChoice, nil}, // no profile key
		{"1.19.1", name + "\x00\x01" + uuid, keyWithChoice, nil},
		{"1.19.3", name + "\x01" + uuid, key, nil}, // optional UUID
		{"1.20.2", name + uuid, key, nil},          // required UUID
		{"1.20.5", name + uuid, key, cookie},
	} {
		t.Run(tc.version, func(t *testing.T) {
			frames := append(Frame(0x00, []byte(tc.start)), tc.extra...)
			frames = append(frames, Frame(0x01, []byte(tc.response))...)
			tail := []byte{0x01, 0x7f, 0xff} // opaque bytes after the key
			r := bufio.NewReader(bytes.NewReader(append(frames, tail...)))
			var out bytes.Buffer
			found, err := FollowLogin(&out, r)
			if err != nil || !found || !bytes.Equal(out.Bytes(), frames) {
				t.Fatalf("followed %x, want %x through the key response (found=%v, err=%v)", out.Bytes(), frames, found, err)
			}
			if rest, err := io.ReadAll(r); err != nil || !bytes.Equal(rest, tail) {
				t.Fatalf("bytes after the key = %x, %v", rest, err)
			}
		})
	}
}

func TestFollowLoginGivesUp(t *testing.T) {
	// An oversized frame is forwarded unparsed and never counts.
	big := AppendVarInt(nil, MaxLoginFrame+1)
	stream := append(bytes.Clone(big), bytes.Repeat([]byte{0x01}, 64)...)
	var out bytes.Buffer
	r := bufio.NewReader(bytes.NewReader(stream))
	found, err := FollowLogin(&out, r)
	if found || err != nil {
		t.Fatalf("found=%v err=%v", found, err)
	}
	rest, _ := io.ReadAll(r)
	if !bytes.Equal(append(out.Bytes(), rest...), stream) {
		t.Error("bytes lost when giving up")
	}

	// Too many frames without an Encryption Response.
	var many []byte
	for range maxLoginFrames + 1 {
		many = append(many, Frame(packetLoginStart, AppendString(nil, "x"))...)
	}
	out.Reset()
	if found, err := FollowLogin(&out, bufio.NewReader(bytes.NewReader(many))); found || err != nil {
		t.Errorf("many frames: found=%v err=%v", found, err)
	}

	// A connection closed mid-frame forwards what it sent.
	partial := Frame(packetEncryptionResponse, make([]byte, 258))[:20]
	out.Reset()
	found, err = FollowLogin(&out, bufio.NewReader(bytes.NewReader(partial)))
	if found || !errors.Is(err, io.ErrUnexpectedEOF) || !bytes.Equal(out.Bytes(), partial) {
		t.Errorf("partial frame: found=%v err=%v forwarded %d of %d bytes", found, err, out.Len(), len(partial))
	}
	out.Reset()
	if found, err := FollowLogin(&out, bufio.NewReader(bytes.NewReader(nil))); found || !errors.Is(err, io.EOF) {
		t.Errorf("empty stream: found=%v err=%v", found, err)
	}
}

// FuzzParse feeds what internet clients send to every parser a connection
// reaches before it is proxied: a panic ends the process with every session
// on the replica. The frame readers also keep each byte they read, for the
// proxy to forward.
func FuzzParse(f *testing.F) {
	uuid := [16]byte{0x06, 0x9a, 0x79, 0xf4, 0x44, 0xe9, 0x47, 0x26, 0xa5, 0xbe, 0xfc, 0xa9, 0x0e, 0x38, 0xaa, 0xf5}
	loginStart := append(AppendString([]byte{packetLoginStart}, "Notch"), uuid[:]...)
	login := append(Frame(packetLoginStart, loginStart[1:]), Frame(packetEncryptionResponse, bytes.Repeat([]byte{0x80, 0x02, 0xAA}, 86))...)
	for _, seed := range [][]byte{
		handshakeFrame(Handshake{ProtocolVersion: 767, ServerAddress: "Play.Example.COM\x00FML2\x00", ServerPort: 25565, Intent: IntentLogin}),
		handshakeFrame(Handshake{ProtocolVersion: 769, ServerAddress: "play.example.com\x00^Floodgate^" + strings.Repeat("A", 2000),
			ServerPort: 25565, Intent: IntentLogin}),
		append(handshakeFrame(Handshake{ProtocolVersion: 767, ServerAddress: "a.example.com", ServerPort: 25565, Intent: IntentStatus}),
			append(Frame(packetStatusRequest, nil), Frame(packetPing, []byte{1, 2, 3, 4, 5, 6, 7, 8})...)...),
		Frame(packetStatusRequest, nil),
		Frame(packetPing, []byte{1, 2, 3, 4, 5, 6, 7, 8}),
		loginStart,
		append(login, bytes.Repeat([]byte{0x01, 0x7f, 0xff}, 100)...),
		{LegacyPingByte},
		{LegacyPingByte, 0x01},
		legacyPing16,
		legacyLogin15,
		StatusResponsePacket(UnavailableStatus(767, "§7Sleeping <zzz>\n§8Join")),
		LoginDisconnectPacket("Starting.\nTry again soon."),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		StartsHandshake(b)
		_, _ = ParseLegacyPing(b)
		if raw, _, err := ReadLegacyLogin(bytes.NewReader(b)); err == nil && !bytes.HasPrefix(b, raw) {
			t.Fatalf("legacy login %x was read as %x", b, raw)
		}
		_, _ = ParseHandshake(b)
		_, _ = ParseLoginStart(b)
		ParseStatusRequest(b)
		for _, limit := range []int{64, MaxHandshake, MaxLoginFrame} {
			r := bufio.NewReaderSize(bytes.NewReader(b), 1536)
			raw, payload, err := ReadFrame(r, limit)
			rest, _ := io.ReadAll(r)
			r.Reset(bytes.NewReader(b))
			discardErr := DiscardFrame(r, limit)
			after, _ := io.ReadAll(r)
			if (err == nil) != (discardErr == nil) || !bytes.Equal(after, rest) {
				t.Fatalf("DiscardFrame and ReadFrame disagree at limit %d: %v, %v", limit, discardErr, err)
			}
			if !bytes.Equal(slices.Concat(raw, rest), b) {
				t.Fatalf("ReadFrame(%d) returned raw %x and left %x of %x", limit, raw, rest, b)
			}
			if err != nil {
				continue
			}
			if len(payload) == 0 || len(payload) > limit || !bytes.HasSuffix(raw, payload) {
				t.Fatalf("ReadFrame(%d) = payload %x of raw %x", limit, payload, raw)
			}
			_, _ = ParseHandshake(payload)
			_, _ = ParseLoginStart(payload)
			ParseStatusRequest(payload)
		}
		var out bytes.Buffer
		r := bufio.NewReader(bytes.NewReader(b))
		_, _ = FollowLogin(&out, r)
		rest, _ := io.ReadAll(r)
		if !bytes.Equal(slices.Concat(out.Bytes(), rest), b) {
			t.Fatalf("FollowLogin forwarded %x and left %x of %x", out.Bytes(), rest, b)
		}
	})
}
