package minecraft

import (
	"encoding/binary"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// HoldProfile is what differs between the protocol versions that can be
// held.
type HoldProfile struct {
	LoginStrict        bool  // Login Success ends with strictErrorHandling (1.20.5 to 1.21.1)
	LoginSessionID     bool  // Login Success carries a session UUID (26.2 on)
	LoginOptions       bool  // Connection options follow the UUID (26.4 on)
	Transfer           int32 // clientbound configuration Transfer
	TransferProperties bool  // Transfer carries a string map (26.4 on)
}

// holdProfiles lists the protocol versions that can be held, from 1.20.5
// (the first with transfers). hack/hold-packets.sh checks the table against
// Mojang's reports. Protocol 766 predates those reports.
var holdProfiles = map[int32]HoldProfile{
	766: {LoginStrict: true, Transfer: 0x0B},    // 1.20.5, 1.20.6
	767: {LoginStrict: true, Transfer: 0x0B},    // 1.21, 1.21.1
	768: {Transfer: 0x0B},                       // 1.21.2, 1.21.3
	769: {Transfer: 0x0B},                       // 1.21.4
	770: {Transfer: 0x0B},                       // 1.21.5
	771: {Transfer: 0x0B},                       // 1.21.6
	772: {Transfer: 0x0B},                       // 1.21.7, 1.21.8
	773: {Transfer: 0x0B},                       // 1.21.9, 1.21.10
	774: {Transfer: 0x0B},                       // 1.21.11
	775: {Transfer: 0x0B},                       // 26.1 to 26.1.2
	776: {LoginSessionID: true, Transfer: 0x0B}, // 26.2
	777: {LoginSessionID: true, Transfer: 0x0C}, // 26.3
	778: { // 26.4
		LoginSessionID: true, LoginOptions: true,
		Transfer: 0x0C, TransferProperties: true,
	},
	779: { // 26.4.1
		LoginSessionID: true, LoginOptions: true,
		Transfer: 0x0C, TransferProperties: true,
	},
}

// HoldProfileFor returns false for unverified layouts. Those clients can still use a ready backend.
func HoldProfileFor(protocol int32) (HoldProfile, bool) {
	p, ok := holdProfiles[protocol]
	return p, ok
}

// Packet IDs that are the same in every held version.
const (
	packetLoginFinished     = 0x02 // clientbound, login
	packetLoginAcknowledged = 0x03 // serverbound, login
	packetConfigDisconnect  = 0x02 // clientbound, configuration
	packetConfigKeepAlive   = 0x04 // both directions, configuration
)

const maxPlayerName = 16

// LoginStart is the profile a client claims; nothing authenticates it.
type LoginStart struct {
	Name string
	UUID [16]byte
}

// ParseLoginStart decodes a Login Start payload in the 1.20.2+ layout (name
// and UUID).
func ParseLoginStart(payload []byte) (LoginStart, error) {
	p := &packetReader{b: payload}
	id, err := p.varInt()
	if err != nil {
		return LoginStart{}, err
	}
	if id != packetLoginStart {
		return LoginStart{}, fmt.Errorf("%w: packet 0x%02x is not a Login Start", errMalformed, id)
	}
	var ls LoginStart
	// 16 characters; names are ASCII, but the client may send any string.
	if ls.Name, err = p.string(maxPlayerName * 4); err != nil {
		return LoginStart{}, err
	}
	if ls.Name == "" || utf8.RuneCountInString(ls.Name) > maxPlayerName {
		return LoginStart{}, fmt.Errorf("%w: invalid player name", errMalformed)
	}
	rest := p.remaining()
	if len(rest) != len(ls.UUID) {
		return LoginStart{}, fmt.Errorf("%w: Login Start without a UUID", errMalformed)
	}
	copy(ls.UUID[:], rest)
	return ls, nil
}

// LoginFinishedPacket is an offline Login Success for a claimed profile,
// without properties (no skin).
func LoginFinishedPacket(p HoldProfile, ls LoginStart, sessionID [16]byte) []byte {
	b := append([]byte(nil), ls.UUID[:]...)
	b = AppendString(b, ls.Name)
	b = AppendVarInt(b, 0) // properties
	if p.LoginStrict {
		b = append(b, 0) // strictErrorHandling
	}
	if p.LoginSessionID {
		b = append(b, sessionID[:]...)
	}
	if p.LoginOptions {
		b = append(b, 0) // The hold negotiates neither encryption nor compression.
	}
	return Frame(packetLoginFinished, b)
}

func packetID(payload []byte) (int32, error) {
	return (&packetReader{b: payload}).varInt()
}

// IsLoginAcknowledged marks the transition from login to configuration during a hold.
func IsLoginAcknowledged(payload []byte) bool {
	id, err := packetID(payload)
	return err == nil && id == packetLoginAcknowledged && len(payload) == 1
}

// ConfigKeepAlivePacket keeps a held client connected without entering the play state.
func ConfigKeepAlivePacket(id int64) []byte {
	return Frame(packetConfigKeepAlive, binary.BigEndian.AppendUint64(nil, uint64(id)))
}

// TransferPacket returns the player to the same host and port. Decode
// properties only for a hold. A malformed query must not prevent proxying
// to a ready backend or be reflected in a disconnect message.
func (h Handshake) TransferPacket(p HoldProfile) ([]byte, error) {
	host, port := h.Hostname(), int32(h.ServerPort)
	addr, _, _ := strings.Cut(h.ServerAddress, "\x00")
	_, query, _ := strings.Cut(addr, "?")
	if !p.TransferProperties || query == "" {
		return transferPacket(p, host, port, nil), nil
	}
	// Match Minecraft's QueryProperties: form decoding, bare keys have
	// empty values, and the last value wins for repeated keys.
	props := make(map[string]string)
	for pair := range strings.SplitSeq(query, "&") {
		k, v, _ := strings.Cut(pair, "=")
		key, keyErr := url.QueryUnescape(k)
		value, valueErr := url.QueryUnescape(v)
		if keyErr != nil || valueErr != nil || !utf8.ValidString(key) || !utf8.ValidString(value) {
			return nil, fmt.Errorf("%w: invalid connection properties", errMalformed)
		}
		props[key] = value
	}
	return transferPacket(p, host, port, props), nil
}

func transferPacket(p HoldProfile, host string, port int32, props map[string]string) []byte {
	b := AppendVarInt(AppendString(nil, host), port)
	if p.TransferProperties {
		b = AppendVarInt(b, int32(len(props)))
		for _, key := range slices.Sorted(maps.Keys(props)) {
			b = AppendString(b, key)
			b = AppendString(b, props[key])
		}
	}
	return Frame(p.Transfer, b)
}

// ConfigDisconnectPacket is a configuration Disconnect. Since 1.20.3 the
// reason is a text component in network NBT; a string tag is literal text.
func ConfigDisconnectPacket(message string) []byte {
	return Frame(packetConfigDisconnect, appendNBTString(nil, message))
}

// appendNBTString appends a network NBT string tag: the type byte, a uint16
// length and modified UTF-8, which encodes each UTF-16 unit on its own.
func appendNBTString(b []byte, s string) []byte {
	enc := make([]byte, 0, len(s))
	for _, u := range utf16.Encode([]rune(s)) {
		switch {
		case u != 0 && u < 0x80:
			enc = append(enc, byte(u))
		case u < 0x800:
			enc = append(enc, 0xC0|byte(u>>6), 0x80|byte(u&0x3F))
		default:
			enc = append(enc, 0xE0|byte(u>>12), 0x80|byte(u>>6&0x3F), 0x80|byte(u&0x3F))
		}
	}
	b = append(b, 0x08) // TAG_String
	b = binary.BigEndian.AppendUint16(b, uint16(len(enc)))
	return append(b, enc...)
}
