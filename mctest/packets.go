package mctest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"unicode/utf16"

	"github.com/qumine/gateway/minecraft"
)

// Client packets, framed. The gateway only parses these, so they are built
// here rather than with a production encoder.

// Handshake is a handshake frame for port 25565.
func Handshake(host string, protocol int32, intent minecraft.Intent) []byte {
	return handshake(host, 25565, protocol, intent)
}

func handshake(host string, port uint16, protocol int32, intent minecraft.Intent) []byte {
	p := minecraft.AppendVarInt(nil, protocol)
	p = minecraft.AppendString(p, host)
	p = binary.BigEndian.AppendUint16(p, port)
	return minecraft.Frame(0x00, minecraft.AppendVarInt(p, int32(intent)))
}

// LoginStart is a Login Start in the 1.20.2+ layout: name and UUID.
func LoginStart(name string, uuid [16]byte) []byte {
	return minecraft.Frame(0x00, append(minecraft.AppendString(nil, name), uuid[:]...))
}

// EncryptionResponse is an Encryption Response (1.19.3+ layout) with a
// 128-byte shared secret and verify token.
func EncryptionResponse() []byte {
	b := minecraft.AppendVarInt(nil, 128)
	b = append(b, make([]byte, 128)...)
	b = minecraft.AppendVarInt(b, 128)
	b = append(b, make([]byte, 128)...)
	return minecraft.Frame(0x01, b)
}

// loginAcknowledged is the client's answer to Login Success.
func loginAcknowledged() []byte { return minecraft.Frame(0x03, nil) }

func statusRequest() []byte { return minecraft.Frame(0x00, nil) }

func pingRequest(payload [8]byte) []byte { return minecraft.Frame(0x01, payload[:]) }

func appendUTF16(b []byte, s string) []byte {
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}

// LegacyLogin is the first packet of a login from 1.3 to 1.6.
func LegacyLogin(protocol byte, name, host string) []byte {
	out := []byte{0x02, protocol}
	for _, s := range []string{name, host} {
		out = binary.BigEndian.AppendUint16(out, uint16(len(utf16.Encode([]rune(s)))))
		out = appendUTF16(out, s)
	}
	return binary.BigEndian.AppendUint32(out, 25565)
}

// LegacyKeyResponse is a legacy client's second packet, with a 128-byte
// shared secret and verify token.
func LegacyKeyResponse() []byte {
	key := append([]byte{0, 128}, make([]byte, 128)...)
	return append(append([]byte{0xFC}, key...), key...)
}

// LegacyPing16 is a 1.6 legacy server list ping.
func LegacyPing16(protocol byte, host string, port int32) []byte {
	const channel = "MC|PingHost"
	out := binary.BigEndian.AppendUint16([]byte{0xFE, 0x01, 0xFA}, uint16(len(channel)))
	out = appendUTF16(out, channel)
	n := len(utf16.Encode([]rune(host)))
	out = binary.BigEndian.AppendUint16(out, uint16(7+2*n))
	out = binary.BigEndian.AppendUint16(append(out, protocol), uint16(n))
	out = appendUTF16(out, host)
	return binary.BigEndian.AppendUint32(out, uint32(port))
}

// Server packets, decoded the way the client does: every field, nothing
// left over.

func readString(r *bytes.Reader) (string, error) {
	n, err := minecraft.ReadVarInt(r)
	if err != nil {
		return "", err
	}
	if n < 0 || int(n) > r.Len() {
		return "", errors.New("truncated string")
	}
	b := make([]byte, n)
	_, _ = io.ReadFull(r, b)
	return string(b), nil
}

// checkLoginFinished decodes a Login Success payload in the layout of the
// client's protocol version.
func checkLoginFinished(p minecraft.HoldProfile, payload []byte) error {
	r := bytes.NewReader(payload)
	if id, err := minecraft.ReadVarInt(r); err != nil || id != 0x02 {
		return errors.New("not a Login Success")
	}
	if r.Len() < 16 {
		return errors.New("truncated UUID")
	}
	_, _ = r.Seek(16, io.SeekCurrent)
	if _, err := readString(r); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	if n, err := minecraft.ReadVarInt(r); err != nil || n != 0 {
		return errors.New("properties")
	}
	want := 0
	if p.LoginStrict {
		want++
	}
	if p.LoginSessionID {
		want += 16
	}
	if p.LoginOptions {
		want++
		if payload[len(payload)-1] != 0 {
			return errors.New("hold requested connection options")
		}
	}
	if r.Len() != want {
		return fmt.Errorf("%d trailing bytes, want %d", r.Len(), want)
	}
	return nil
}

func (res *HeldJoin) readTransfer(p minecraft.HoldProfile, payload []byte) error {
	r := bytes.NewReader(payload)
	if id, err := minecraft.ReadVarInt(r); err != nil || id != p.Transfer {
		return fmt.Errorf("packet 0x%02x is not a Transfer", payload[0])
	}
	var err error
	if res.Host, err = readString(r); err != nil {
		return err
	}
	if res.Port, err = minecraft.ReadVarInt(r); err != nil {
		return err
	}
	if p.TransferProperties {
		n, err := minecraft.ReadVarInt(r)
		if err != nil || n < 0 || int(n) > r.Len()/2 {
			return errors.New("invalid property count")
		}
		res.Properties = make(map[string]string)
		for range n {
			key, err := readString(r)
			if err != nil {
				return err
			}
			value, err := readString(r)
			if err != nil {
				return err
			}
			res.Properties[key] = value
		}
	}
	if r.Len() != 0 {
		return fmt.Errorf("transfer packet has %d trailing bytes", r.Len())
	}
	return nil
}

// keepAliveID decodes a configuration Keep Alive.
func keepAliveID(payload []byte) (int64, bool) {
	if len(payload) != 9 || payload[0] != 0x04 {
		return 0, false
	}
	return int64(binary.BigEndian.Uint64(payload[1:])), true
}

// disconnectReason decodes a configuration Disconnect whose reason is an
// NBT string of plain ASCII.
func disconnectReason(payload []byte) (string, bool) {
	if len(payload) < 4 || payload[0] != 0x02 || payload[1] != 0x08 ||
		len(payload) != 4+int(binary.BigEndian.Uint16(payload[2:4])) {
		return "", false
	}
	return string(payload[4:]), true
}

// Proxy is a decoded PROXY protocol v2 header.
type Proxy struct {
	Source      netip.AddrPort
	Destination netip.AddrPort
}

const proxySignature = "\r\n\r\n\x00\r\nQUIT\n"

// parseProxy decodes a PROXY v2 header of the families the gateway sends. b
// is a whole header whose signature the caller checked; LOCAL has no addresses.
func parseProxy(b []byte) (Proxy, bool) {
	a := b[16:]
	switch {
	case b[12] == 0x20:
		return Proxy{}, true
	case b[12] == 0x21 && b[13] == 0x11 && len(a) == 12:
		return Proxy{
			Source:      netip.AddrPortFrom(netip.AddrFrom4([4]byte(a[0:4])), binary.BigEndian.Uint16(a[8:])),
			Destination: netip.AddrPortFrom(netip.AddrFrom4([4]byte(a[4:8])), binary.BigEndian.Uint16(a[10:])),
		}, true
	case b[12] == 0x21 && b[13] == 0x21 && len(a) == 36:
		return Proxy{
			Source:      netip.AddrPortFrom(netip.AddrFrom16([16]byte(a[0:16])), binary.BigEndian.Uint16(a[32:])),
			Destination: netip.AddrPortFrom(netip.AddrFrom16([16]byte(a[16:32])), binary.BigEndian.Uint16(a[34:])),
		}, true
	}
	return Proxy{}, false
}
