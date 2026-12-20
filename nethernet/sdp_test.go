package nethernet

import (
	"bytes"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

// offerLines is a client's offer as libwebrtc writes it: host, srflx and
// mDNS candidates, then a=end-of-candidates.
var offerLines = []string{
	"v=0",
	"o=- 4611731400430051336 2 IN IP4 127.0.0.1",
	"s=-",
	"t=0 0",
	"a=group:BUNDLE 0",
	"a=extmap-allow-mixed",
	"a=msid-semantic: WMS",
	"m=application 9 UDP/DTLS/SCTP webrtc-datachannel",
	"c=IN IP4 0.0.0.0",
	"a=candidate:1467250027 1 udp 2122260223 192.168.1.20 54321 typ host generation 0 network-id 1",
	"a=candidate:842163049 1 udp 1686052607 198.51.100.20 54321 typ srflx raddr 192.168.1.20 rport 54321 generation 0 network-id 1",
	"a=candidate:3098175849 1 udp 2122260223 6f3b2a1c-1d2e-4f5a-9b8c-7d6e5f4a3b2c.local 54322 typ host generation 0 network-id 2",
	"a=end-of-candidates",
	"a=ice-ufrag:Cl1E",
	"a=ice-pwd:clientpasswordclientpass24",
	"a=ice-options:trickle",
	"a=fingerprint:sha-256 0B:6C:4E:1A:9F:22:31:7D:5E:88:AA:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89",
	"a=setup:actpass",
	"a=mid:0",
	"a=sctp-port:5000",
	"a=max-message-size:262144",
}

// answerLines is a backend's answer with a host and an srflx candidate.
var answerLines = []string{
	"v=0",
	"o=- 8123412341234 2 IN IP4 0.0.0.0",
	"s=-",
	"t=0 0",
	"a=fingerprint:sha-256 1C:2D:3E:4F:50:61:72:83:94:A5:B6:C7:D8:E9:FA:0B:1C:2D:3E:4F:50:61:72:83:94:A5:B6:C7:D8:E9:FA:0B",
	"a=group:BUNDLE 0",
	"m=application 9 UDP/DTLS/SCTP webrtc-datachannel",
	"c=IN IP4 0.0.0.0",
	"a=setup:active",
	"a=mid:0",
	"a=sendrecv",
	"a=sctp-port:5000",
	"a=ice-ufrag:SrvUfragXyZ1",
	"a=ice-pwd:serverpasswordserverpassw",
	"a=candidate:1 1 udp 2130706431 10.42.0.17 19132 typ host",
	"a=candidate:2 1 udp 1694498815 203.0.113.99 19132 typ srflx raddr 0.0.0.0 rport 19132",
	"a=end-of-candidates",
}

func join(lines []string, eol string) []byte {
	return []byte(strings.Join(lines, eol) + eol)
}

func without(lines []string, drop func(string) bool) []string {
	var out []string
	for _, l := range lines {
		if !drop(l) {
			out = append(out, l)
		}
	}
	return out
}

func isCandidateLine(l string) bool {
	return strings.HasPrefix(l, "a=candidate:") || l == "a=end-of-candidates"
}

func TestRewriteOfferRemovesCandidates(t *testing.T) {
	want := without(offerLines, isCandidateLine)
	for _, eol := range []string{"\r\n", "\n"} {
		in, expected := join(offerLines, eol), join(want, eol)
		if eol == "\n" {
			// A final non-candidate line is preserved without a newline.
			in, expected = bytes.TrimSuffix(in, []byte(eol)), bytes.TrimSuffix(expected, []byte(eol))
		}
		got, err := RewriteOffer(in)
		if err != nil {
			t.Fatalf("eol %q: %v", eol, err)
		}
		if !bytes.Equal(got, expected) {
			t.Errorf("eol %q: got\n%q\nwant\n%q", eol, got, expected)
		}
	}
}

func TestRewriteOfferWithoutTrailingNewline(t *testing.T) {
	// Only complete ICE attributes are removed, including the final line.
	in := "v=0\na=candidates:x\na=end-of-candidates-not\na=end-of-candidates"
	want := "v=0\na=candidates:x\na=end-of-candidates-not\n"
	if got, err := RewriteOffer([]byte(in)); err != nil || string(got) != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}

var advertise = []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8::7")}

func TestRewriteAnswer(t *testing.T) {
	want := without(answerLines, isCandidateLine)
	want = append(want,
		"a=candidate:1 1 udp 2130706431 203.0.113.7 19132 typ host",
		"a=candidate:2 1 udp 2130706175 2001:db8::7 19132 typ host",
		"a=end-of-candidates",
	)
	for _, eol := range []string{"\r\n", "\n"} {
		ufrag, got, err := RewriteAnswer(join(answerLines, eol), advertise, 19132)
		if err != nil {
			t.Fatalf("eol %q: %v", eol, err)
		}
		if ufrag != "SrvUfragXyZ1" {
			t.Errorf("eol %q: ufrag %q, want SrvUfragXyZ1", eol, ufrag)
		}
		if w := join(want, eol); !bytes.Equal(got, w) {
			t.Errorf("eol %q: got\n%q\nwant\n%q", eol, got, w)
		}
	}
}

// Every media section gets the candidates, at its end; a section without
// a=end-of-candidates doesn't get one; a last line without an end of line
// gets the document's.
func TestRewriteAnswerPerSection(t *testing.T) {
	in := "v=0\r\na=ice-ufrag:Sess\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=mid:0\r\na=end-of-candidates\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=ice-ufrag:Sess\r\na=mid:1"
	ufrag, got, err := RewriteAnswer([]byte(in), []netip.Addr{netip.MustParseAddr("::ffff:198.51.100.4")}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if ufrag != "Sess" {
		t.Errorf("ufrag %q, want Sess", ufrag)
	}
	w := "v=0\r\na=ice-ufrag:Sess\r\n" +
		"m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=mid:0\r\n" +
		"a=candidate:1 1 udp 2130706431 198.51.100.4 7 typ host\r\na=end-of-candidates\r\n" +
		"m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=ice-ufrag:Sess\r\na=mid:1\r\n" +
		"a=candidate:1 1 udp 2130706431 198.51.100.4 7 typ host\r\n"
	if string(got) != w {
		t.Errorf("got\n%q\nwant\n%q", got, w)
	}
}

func TestRewriteAnswerErrors(t *testing.T) {
	answer := join(answerLines, "\r\n")
	ufragLine := []byte("a=ice-ufrag:SrvUfragXyZ1")
	replaceUfrag := func(with string) []byte {
		return bytes.Replace(answer, ufragLine, []byte(with), 1)
	}
	tests := []struct {
		name  string
		in    []byte
		addrs []netip.Addr
		port  uint16
		want  error
	}{
		{"no ufrag", replaceUfrag("a=ice-lite"), advertise, 19132, ErrNoUfrag},
		{"two ufrags", append(bytes.Clone(answer), "a=ice-ufrag:Other1\r\n"...), advertise, 19132, ErrSDPInvalid},
		{"ufrag with colon", replaceUfrag("a=ice-ufrag:ab:cd"), advertise, 19132, ErrSDPInvalid},
		{"ufrag too short", replaceUfrag("a=ice-ufrag:abc"), advertise, 19132, ErrSDPInvalid},
		{"ufrag too long", replaceUfrag("a=ice-ufrag:" + strings.Repeat("a", 257)), advertise, 19132, ErrSDPInvalid},
		{"no media section", []byte("v=0\r\na=ice-ufrag:abcd\r\n"), advertise, 19132, ErrSDPInvalid},
		{"NUL", replaceUfrag("a=tool:x\x00y\r\na=ice-ufrag:SrvUfragXyZ1"), advertise, 19132, ErrSDPInvalid},
		{"too many bytes", append(bytes.Clone(answer), bytes.Repeat([]byte("a=x\r\n"), MaxSDPBytes/5)...), advertise, 19132, ErrSDPTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := RewriteAnswer(tt.in, tt.addrs, tt.port)
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	// Bad arguments are errors too, whatever the answer.
	for name, args := range map[string]struct {
		addrs []netip.Addr
		port  uint16
	}{
		"no addresses": {nil, 19132},
		"zero address": {[]netip.Addr{{}}, 19132},
		"zoned":        {[]netip.Addr{netip.MustParseAddr("fe80::1%eth0")}, 19132},
		"port 0":       {advertise, 0},
		"too many":     {tooManyAddrs(), 19132},
	} {
		if _, _, err := RewriteAnswer(answer, args.addrs, args.port); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRewriteOfferErrors(t *testing.T) {
	offer := join(offerLines, "\n")
	tests := []struct {
		name string
		in   []byte
		want error
	}{
		{"NUL", append(bytes.Clone(offer), "a=x\x00\n"...), ErrSDPInvalid},
		{"bare CR", append(bytes.Clone(offer), "a=end-of-candidates\r\r\n"...), ErrSDPInvalid},
		{"too many bytes", bytes.Repeat([]byte("a"), MaxSDPBytes+1), ErrSDPTooLarge},
		{"too many lines", bytes.Repeat([]byte("a=x\r\n"), MaxSDPLines+1), ErrSDPTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := RewriteOffer(tt.in); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	// The limits are inclusive.
	if _, err := RewriteOffer(bytes.Repeat([]byte("a=x\r\n"), MaxSDPLines)); err != nil {
		t.Errorf("%d lines: %v", MaxSDPLines, err)
	}
	if _, err := RewriteOffer(bytes.Repeat([]byte("a"), MaxSDPBytes)); err != nil {
		t.Errorf("%d bytes: %v", MaxSDPBytes, err)
	}
}

func FuzzRewriteOffer(f *testing.F) {
	f.Add(join(offerLines, "\r\n"))
	f.Add(join(offerLines, "\n"))
	f.Add([]byte("a=candidate:1\ra=end-of-candidates\r\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := RewriteOffer(in)
		if err != nil {
			return
		}
		if len(out) > len(in) {
			t.Fatalf("output longer than input: %q", out)
		}
		for l := range bytes.Lines(out) {
			l = bytes.TrimRight(l, "\r\n")
			if bytes.HasPrefix(l, []byte("a=candidate:")) || string(l) == "a=end-of-candidates" {
				t.Fatalf("candidate line left: %q in %q", l, out)
			}
		}
		// Rewriting again changes nothing.
		again, err := RewriteOffer(out)
		if err != nil || !bytes.Equal(again, out) {
			t.Fatalf("second rewrite: %q, %v; want %q", again, err, out)
		}
	})
}

func FuzzRewriteAnswer(f *testing.F) {
	f.Add(join(answerLines, "\r\n"))
	f.Add(join(answerLines, "\n"))
	f.Add([]byte("v=0\ra=ice-ufrag:abcd\nm=x\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		ufrag, out, err := RewriteAnswer(in, advertise, 19132)
		if err != nil {
			return
		}
		if !validUfrag(ufrag) {
			t.Fatalf("invalid ufrag %q", ufrag)
		}
		sections, candidates := 0, 0
		for l := range bytes.Lines(out) {
			l = bytes.TrimRight(l, "\r\n")
			switch {
			case bytes.HasPrefix(l, []byte("m=")):
				sections++
			case bytes.HasPrefix(l, []byte("a=candidate:")):
				candidates++
				if !bytes.HasSuffix(l, []byte(" 19132 typ host")) {
					t.Fatalf("foreign candidate %q in %q", l, out)
				}
			case bytes.HasPrefix(l, []byte("a=ice-ufrag:")) && string(l[len("a=ice-ufrag:"):]) != ufrag:
				t.Fatalf("ufrag line %q, want %q", l, ufrag)
			}
		}
		if sections == 0 || candidates != sections*len(advertise) {
			t.Fatalf("%d sections, %d candidates in %q", sections, candidates, out)
		}
	})
}

// tooManyAddrs returns one address more than MaxAdvertiseAddresses.
func tooManyAddrs() []netip.Addr {
	var addrs []netip.Addr
	for i := range MaxAdvertiseAddresses + 1 {
		addrs = append(addrs, netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)}))
	}
	return addrs
}
