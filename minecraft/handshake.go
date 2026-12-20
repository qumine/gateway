package minecraft

import (
	"fmt"
	"strings"
)

// Intent is the handshake's next state.
type Intent int32

// Intent values are wire IDs. A status probe never requests a wake.
const (
	IntentStatus   Intent = 1
	IntentLogin    Intent = 2
	IntentTransfer Intent = 3 // 1.20.5+
)

// IsLogin includes transfer attempts. Both intents may wake a sleeping server.
func (i Intent) IsLogin() bool { return i == IntentLogin || i == IntentTransfer }

func (i Intent) String() string {
	switch i {
	case IntentStatus:
		return "status"
	case IntentLogin:
		return "login"
	case IntentTransfer:
		return "transfer"
	}
	return fmt.Sprintf("Intent(%d)", int32(i))
}

const (
	// The 26.4 address may contain 1024 characters including properties.
	// Keep the byte allowance for Forge and Floodgate suffixes too.
	maxServerAddress = 4096
	// MaxHandshake includes the packet ID and excludes the frame length.
	MaxHandshake = 1 + maxVarIntLen + 3 + maxServerAddress + 2 + maxVarIntLen

	packetHandshake = 0x00
)

// Handshake is the first packet of a 1.7+ connection.
type Handshake struct {
	ProtocolVersion int32
	ServerAddress   string
	ServerPort      uint16
	Intent          Intent
}

// ParseHandshake accepts any protocol number using this handshake layout.
// Only holding a client needs a version profile. The backend gets the
// original bytes, including any trailing data after the intent.
func ParseHandshake(payload []byte) (Handshake, error) {
	p := &packetReader{b: payload}
	id, err := p.varInt()
	if err != nil {
		return Handshake{}, err
	}
	if id != packetHandshake {
		return Handshake{}, fmt.Errorf("%w: packet 0x%02x is not a handshake", errMalformed, id)
	}
	var h Handshake
	if h.ProtocolVersion, err = p.varInt(); err != nil {
		return Handshake{}, err
	}
	if h.ServerAddress, err = p.string(maxServerAddress); err != nil {
		return Handshake{}, err
	}
	if h.ServerPort, err = p.uint16(); err != nil {
		return Handshake{}, err
	}
	intent, err := p.varInt()
	if err != nil {
		return Handshake{}, err
	}
	h.Intent = Intent(intent)
	if h.Intent != IntentStatus && !h.Intent.IsLogin() {
		return Handshake{}, fmt.Errorf("%w: unknown intent %d", errMalformed, intent)
	}
	return h, nil
}

// Hostname is the primary Java host, independent of connection properties
// (including the SRV origin _o). Keep the query out of route keys and logs.
func (h Handshake) Hostname() string {
	host, _, _ := strings.Cut(h.ServerAddress, "?")
	return ServerHostname(host)
}

// ServerHostname returns the hostname routes match: it drops everything
// from the first NUL (Forge's "\x00FML2\x00" and similar markers), a port
// and a trailing dot, and lowercases the rest.
func ServerHostname(addr string) string {
	addr, _, _ = strings.Cut(addr, "\x00")
	switch {
	case strings.HasPrefix(addr, "["):
		// A bracketed IPv6 literal, with or without a port.
		if end := strings.IndexByte(addr, ']'); end > 0 {
			addr = addr[1:end]
		}
	case strings.Count(addr, ":") == 1:
		addr, _, _ = strings.Cut(addr, ":")
	}
	addr = strings.TrimSuffix(addr, ".")
	return strings.ToLower(addr)
}
