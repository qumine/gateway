package minecraft

import (
	"encoding/binary"
	"strconv"
	"strings"
	"unicode/utf16"
)

// LegacyPingByte starts a legacy (pre-1.7) server list ping. A modern frame
// of 126 + 128·n bytes starts with it too; StartsHandshake tells them apart.
const LegacyPingByte = 0xFE

// StartsHandshake reports whether b, which starts with LegacyPingByte, is
// the start of a modern handshake frame: a length of at most MaxHandshake,
// then the handshake packet ID. No legacy ping continues that way.
func StartsHandshake(b []byte) bool {
	if len(b) < 3 || b[1]&0x80 != 0 {
		return false
	}
	length := int(b[0]&0x7f) | int(b[1])<<7
	return length <= MaxHandshake && b[2] == packetHandshake
}

// LegacyPing is what the gateway reads from a legacy server list ping:
// "FE" (Beta 1.8 to 1.3), "FE 01" (1.4 and 1.5), or "FE 01 FA" and
// MC|PingHost with the protocol and hostname (1.6).
type LegacyPing struct {
	HasHost         bool // the 1.6 form; the others leave the rest unset
	ProtocolVersion byte
	Hostname        string
}

// MaxLegacyPing is the 1.6 form with a 255-character hostname.
const MaxLegacyPing = 3 + 2 + 2*len(pingHostChannel) + 2 + 1 + 2 + 2*255 + 4

const pingHostChannel = "MC|PingHost"

// ParseLegacyPing decodes the bytes read so far of a legacy ping, which
// start with LegacyPingByte. complete is false while a longer form could
// still follow; the caller decides how long to wait (1.4 clients send
// "FE 01" and wait for an answer) and then uses the shorter form.
func ParseLegacyPing(b []byte) (p LegacyPing, complete bool) {
	if len(b) < 2 {
		return p, false
	}
	if b[1] != 0x01 {
		return p, true
	}
	if len(b) == 2 {
		return p, false
	}
	if b[2] != 0xFA {
		return p, true
	}
	// FA <u16 channel length> <channel UTF-16BE> <u16 data length>
	// <u8 protocol> <u16 hostname length> <hostname UTF-16BE> <u32 port>
	rest := b[3:]
	need := func(n int) bool { return len(rest) >= n }
	if !need(2) {
		return p, false
	}
	if n := int(binary.BigEndian.Uint16(rest)); n != len(pingHostChannel) {
		return p, true
	}
	rest = rest[2:]
	if !need(2 * len(pingHostChannel)) {
		return p, false
	}
	if decodeUTF16(rest[:2*len(pingHostChannel)]) != pingHostChannel {
		return p, true
	}
	rest = rest[2*len(pingHostChannel):]
	if !need(2) {
		return p, false
	}
	dataLen := int(binary.BigEndian.Uint16(rest))
	rest = rest[2:]
	if !need(3) {
		return p, false
	}
	proto := rest[0]
	hostLen := int(binary.BigEndian.Uint16(rest[1:]))
	if hostLen > 255 || dataLen != 7+2*hostLen {
		return p, true
	}
	if !need(dataLen) {
		return p, false
	}
	return LegacyPing{
		HasHost:         true,
		ProtocolVersion: proto,
		Hostname:        decodeUTF16(rest[3 : 3+2*hostLen]),
	}, true
}

// LegacyKickPacket answers a 1.6 legacy ping with a kick packet carrying the
// status of an unavailable server: the client's protocol version and no
// players. Legacy clients show a single line, so newlines become spaces.
func LegacyKickPacket(p LegacyPing, motd string) []byte {
	motd = strings.ReplaceAll(motd, "\n", " ")
	s := strings.Join([]string{"§1", strconv.Itoa(int(p.ProtocolVersion)), versionName, motd, "0", "0"}, "\x00")
	units := utf16.Encode([]rune(s))
	out := make([]byte, 3, 3+2*len(units))
	out[0] = 0xFF
	binary.BigEndian.PutUint16(out[1:], uint16(len(units)))
	for _, u := range units {
		out = binary.BigEndian.AppendUint16(out, u)
	}
	return out
}

func decodeUTF16(b []byte) string {
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.BigEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(units))
}
