package nethernet

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// ErrNotBindingRequest is returned for a datagram that is not a well-formed
// STUN Binding Request with a valid USERNAME.
var ErrNotBindingRequest = errors.New("nethernet: not a STUN Binding Request with a USERNAME")

const (
	stunHeaderSize   = 20
	stunMagicCookie  = 0x2112A442
	stunBindingReq   = 0x0001
	attrUsername     = 0x0006
	attrIntegrity    = 0x0008
	attrIntegrity256 = 0x001C
)

// BindingUsername returns the two halves of the USERNAME of a STUN Binding
// Request (RFC 8489): in an ICE connectivity check (RFC 8445 §7.2.2) it is
// "serverUfrag:clientUfrag", where serverUfrag is the a=ice-ufrag of the
// answer (see RewriteAnswer) and clientUfrag that of the offer.
//
// Anything else is refused with ErrNotBindingRequest: other STUN messages,
// a wrong magic cookie or length, truncated or unpadded attributes, a
// USERNAME after MESSAGE-INTEGRITY (which it doesn't cover), and halves that
// are not valid ICE username fragments. DTLS, which carries SCTP, never
// parses: its first byte is 20 to 63 (RFC 7983), a Binding Request's is 0.
//
// The integrity is not checked: the relay has no ICE password, and the
// backend checks it.
func BindingUsername(b []byte) (serverUfrag, clientUfrag string, err error) {
	if len(b) < stunHeaderSize ||
		binary.BigEndian.Uint16(b) != stunBindingReq ||
		binary.BigEndian.Uint32(b[4:]) != stunMagicCookie {
		return "", "", ErrNotBindingRequest
	}
	if n := int(binary.BigEndian.Uint16(b[2:])); n%4 != 0 || n != len(b)-stunHeaderSize {
		return "", "", ErrNotBindingRequest
	}
	for attrs := b[stunHeaderSize:]; len(attrs) >= 4; {
		typ := binary.BigEndian.Uint16(attrs)
		n := int(binary.BigEndian.Uint16(attrs[2:]))
		padded := (n + 3) &^ 3
		if padded > len(attrs)-4 {
			return "", "", ErrNotBindingRequest
		}
		switch typ {
		case attrUsername:
			server, client, ok := bytes.Cut(attrs[4:4+n], []byte(":"))
			if !ok || !validUfrag(string(server)) || !validUfrag(string(client)) {
				return "", "", ErrNotBindingRequest
			}
			return string(server), string(client), nil
		case attrIntegrity, attrIntegrity256:
			return "", "", ErrNotBindingRequest
		}
		attrs = attrs[4+padded:]
	}
	return "", "", ErrNotBindingRequest
}
