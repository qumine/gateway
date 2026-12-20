package minecraft

import (
	"encoding/binary"
	"fmt"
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

// LegacyFormat is the generation of a legacy server list ping.
type LegacyFormat int

// Legacy formats have different reply layouts. Only the last one carries a host.
const (
	LegacyBeta LegacyFormat = iota // "FE" (Beta 1.8 to 1.3)
	Legacy14                       // "FE 01" (1.4 and 1.5)
	Legacy16                       // "FE 01 FA" and MC|PingHost with the protocol and hostname (1.6)
)

// LegacyPing keeps the requested port separate from the client-supplied hostname.
type LegacyPing struct {
	Format LegacyFormat
	// Set for Legacy16 only.
	ProtocolVersion byte
	Hostname        string
	Port            int32
}

// MaxLegacyPing is the 1.6 form with a 255-character hostname.
const MaxLegacyPing = 3 + 2 + 2*len(pingHostChannel) + 2 + 1 + 2 + 2*255 + 4

const pingHostChannel = "MC|PingHost"

// ParseLegacyPing decodes the bytes read so far of a legacy ping. complete
// is false while a longer form could still follow; the caller decides how
// long to wait (1.4 clients send "FE 01" and wait for an answer) and then
// uses the shorter form.
func ParseLegacyPing(b []byte) (p LegacyPing, complete bool, err error) {
	if len(b) == 0 || b[0] != LegacyPingByte {
		return p, false, fmt.Errorf("%w: not a legacy ping", errMalformed)
	}
	if len(b) == 1 {
		return LegacyPing{Format: LegacyBeta}, false, nil
	}
	if b[1] != 0x01 {
		return LegacyPing{Format: LegacyBeta}, true, nil
	}
	p.Format = Legacy14
	if len(b) == 2 {
		return p, false, nil
	}
	if b[2] != 0xFA {
		return p, true, nil
	}
	// FA <u16 channel length> <channel UTF-16BE> <u16 data length> <data>
	rest := b[3:]
	need := func(n int) bool { return len(rest) >= n }
	if !need(2) {
		return p, false, nil
	}
	if n := int(binary.BigEndian.Uint16(rest)); n != len(pingHostChannel) {
		return LegacyPing{Format: Legacy14}, true, nil
	}
	rest = rest[2:]
	if !need(2 * len(pingHostChannel)) {
		return p, false, nil
	}
	if decodeUTF16(rest[:2*len(pingHostChannel)]) != pingHostChannel {
		return LegacyPing{Format: Legacy14}, true, nil
	}
	rest = rest[2*len(pingHostChannel):]
	if !need(2) {
		return p, false, nil
	}
	dataLen := int(binary.BigEndian.Uint16(rest))
	rest = rest[2:]
	if !need(3) {
		return p, false, nil
	}
	proto := rest[0]
	hostLen := int(binary.BigEndian.Uint16(rest[1:]))
	if hostLen > 255 || dataLen != 7+2*hostLen {
		return LegacyPing{Format: Legacy14}, true, nil
	}
	if !need(dataLen) {
		return p, false, nil
	}
	return LegacyPing{
		Format:          Legacy16,
		ProtocolVersion: proto,
		Hostname:        decodeUTF16(rest[3 : 3+2*hostLen]),
		Port:            int32(binary.BigEndian.Uint32(rest[3+2*hostLen:])),
	}, true, nil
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
