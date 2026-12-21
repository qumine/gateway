package minecraft

import (
	"bytes"
	"encoding/json"
)

const (
	packetStatusRequest   = 0x00
	packetStatusResponse  = 0x00
	packetPing            = 0x01
	packetPong            = 0x01
	packetLoginDisconnect = 0x00
)

// versionName names the version of an unavailable server. Clients show it
// only when protocol versions differ; the gateway echoes the client's.
const versionName = "QuMine"

// Status describes a modern Java server list response.
type Status struct {
	Favicon     string        `json:"favicon,omitempty"`
	Version     StatusVersion `json:"version"`
	Players     StatusPlayers `json:"players"`
	Description TextComponent `json:"description"`
}

// StatusVersion controls the compatibility indicator in the client's server list.
type StatusVersion struct {
	Name     string `json:"name"`
	Protocol int32  `json:"protocol"`
}

// StatusPlayers includes both counts even when the server reports zero players.
type StatusPlayers struct {
	Max    int `json:"max"`
	Online int `json:"online"`
}

// TextComponent is a plain text component; clients render § codes in it.
type TextComponent struct {
	Text string `json:"text"`
}

func marshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err) // the types above always encode
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// UnavailableStatus echoes the client's protocol version, so the server
// list never shows the server as incompatible, and reports no players.
func UnavailableStatus(protocolVersion int32, motd string) Status {
	return Status{
		Version:     StatusVersion{Name: versionName, Protocol: protocolVersion},
		Description: TextComponent{Text: motd},
	}
}

func jsonPacket(id int32, data []byte) []byte {
	var scratch [maxVarIntLen]byte
	size := AppendVarInt(scratch[:0], int32(len(data)))
	out := frameHeader(id, len(size)+len(data))
	return append(append(out, size...), data...)
}

// StatusResponsePacket includes the frame length and packet ID for direct writes to the client.
func StatusResponsePacket(s Status) []byte {
	return jsonPacket(packetStatusResponse, marshal(s))
}

// PongPacket echoes the eight request bytes without interpreting the client clock.
func PongPacket(payload [8]byte) []byte {
	return Frame(packetPong, payload[:])
}

// LoginDisconnectPacket carries the message as a JSON text component: the
// login state still uses JSON, unlike configuration and play.
func LoginDisconnectPacket(message string) []byte {
	return jsonPacket(packetLoginDisconnect, marshal(TextComponent{Text: message}))
}

// StatusRequestKind classifies a client packet in the status state.
type StatusRequestKind int

// StatusRequestUnknown covers both malformed frames and unsupported packet IDs.
const (
	StatusRequestUnknown StatusRequestKind = iota
	StatusRequestStatus
	StatusRequestPing
)

// ParseStatusRequest classifies a status-state payload and returns a Ping
// Request's payload.
func ParseStatusRequest(payload []byte) (StatusRequestKind, [8]byte) {
	var out [8]byte
	p := &packetReader{b: payload}
	id, err := p.varInt()
	if err != nil {
		return StatusRequestUnknown, out
	}
	rest := p.remaining()
	switch {
	case id == packetStatusRequest && len(rest) == 0:
		return StatusRequestStatus, out
	case id == packetPing && len(rest) == 8:
		copy(out[:], rest)
		return StatusRequestPing, out
	}
	return StatusRequestUnknown, out
}
