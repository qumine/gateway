package minecraft

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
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
// players.
func LegacyKickPacket(p LegacyPing, motd string) []byte {
	return legacyStatus(int(p.ProtocolVersion), versionName, motd)
}

const (
	hostlessMOTD = "Join to play. Live status needs Minecraft 1.6."
	// hostlessProtocol is that of 1.5.2. Clients from 1.4 show another
	// server's version in place of the player count, and can join anyway.
	hostlessProtocol = 61
)

// HostlessStatusPacket answers the ping of a client before 1.6, which names
// no hostname, for every server at once. b is the ping: from 1.4 on it has a
// second byte and takes an answer with a version.
func HostlessStatusPacket(b []byte) []byte {
	if len(b) > 1 {
		return legacyStatus(hostlessProtocol, "Join to play", hostlessMOTD)
	}
	return legacyKick(hostlessMOTD + "§0§0")
}

// LegacyDisconnectPacket refuses a legacy login with a message.
func LegacyDisconnectPacket(message string) []byte { return legacyKick(message) }

func legacyStatus(protocol int, version, motd string) []byte {
	head := strings.Join([]string{"§1", strconv.Itoa(protocol), version, ""}, "\x00")
	const tail = "\x000\x000"
	units := utf16.Encode([]rune(motd))
	return legacyKick(head + string(utf16.Decode(units[:min(len(units), maxLegacyKick-len(utf16.Encode([]rune(head+tail))))])) + tail)
}

// maxLegacyKick is the longest kick message a legacy client reads.
const maxLegacyKick = 256

// legacyKick encodes a kick packet. Legacy clients show a single line, so
// newlines become spaces.
func legacyKick(s string) []byte {
	units := utf16.Encode([]rune(strings.ReplaceAll(s, "\n", " ")))
	units = units[:min(len(units), maxLegacyKick)]
	out := make([]byte, 3, 3+2*len(units))
	out[0] = 0xFF
	binary.BigEndian.PutUint16(out[1:], uint16(len(units)))
	for _, u := range units {
		out = binary.BigEndian.AppendUint16(out, u)
	}
	return out
}

const (
	// LegacyLoginByte starts a login from 1.3 to 1.6. No modern handshake
	// frame is two bytes long.
	LegacyLoginByte = 0x02
	// legacyKeyResponse starts a legacy client's second packet.
	legacyKeyResponse = 0xFC

	maxLegacyName = 16
	maxLegacyHost = 255
)

// ReadLegacyLogin reads the first packet of a login from 1.3 to 1.6 and
// returns its bytes and the hostname the player used:
// 02 <u8 protocol> <name> <hostname> <u32 port>, both strings UTF-16BE after
// a u16 length. Earlier versions send another layout, which is malformed here.
func ReadLegacyLogin(r io.Reader) (raw []byte, host string, err error) {
	var read bytes.Buffer
	r = io.TeeReader(r, &read)
	defer func() { raw = read.Bytes() }()
	text := func(limit int) (string, error) {
		var n [2]byte
		if _, err := io.ReadFull(r, n[:]); err != nil {
			return "", err
		}
		size := int(binary.BigEndian.Uint16(n[:]))
		if size == 0 || size > limit {
			return "", fmt.Errorf("%w: legacy string of %d characters", errMalformed, size)
		}
		b := make([]byte, 2*size)
		_, err := io.ReadFull(r, b)
		return decodeUTF16(b), err
	}
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, "", err
	}
	if head[0] != LegacyLoginByte || head[1] == 0 {
		return nil, "", fmt.Errorf("%w: not a legacy login", errMalformed)
	}
	if _, err := text(maxLegacyName); err != nil {
		return nil, "", err
	}
	if host, err = text(maxLegacyHost); err != nil {
		return nil, "", err
	}
	var port [4]byte
	if _, err := io.ReadFull(r, port[:]); err != nil {
		return nil, "", err
	}
	return nil, ServerHostname(host), nil
}

// FollowLegacyLogin waits for the client's key response, the activity signal
// of a legacy login, and reports whether it came. It takes nothing from src.
func FollowLegacyLogin(src *bufio.Reader) (bool, error) {
	next, err := src.Peek(1)
	return err == nil && next[0] == legacyKeyResponse, err
}

func decodeUTF16(b []byte) string {
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.BigEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(units))
}
