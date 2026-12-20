package nethernet

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

type attr struct {
	typ   uint16
	value []byte
}

// stunMessage encodes a STUN message (RFC 8489 §5, §14) with padded
// attributes and a correct length.
func stunMessage(typ uint16, attrs ...attr) []byte {
	b := binary.BigEndian.AppendUint16(nil, typ)
	b = append(b, 0, 0)
	b = binary.BigEndian.AppendUint32(b, 0x2112A442)
	b = append(b, "txn-id-12345"...)
	for _, a := range attrs {
		b = binary.BigEndian.AppendUint16(b, a.typ)
		b = binary.BigEndian.AppendUint16(b, uint16(len(a.value)))
		b = append(b, a.value...)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)-20))
	return b
}

var (
	priorityAttr    = attr{0x0024, []byte{0x6e, 0x7f, 0x1e, 0xff}}
	controllingAttr = attr{0x802A, []byte("tiebreak")}
	integrityAttr   = attr{0x0008, bytes.Repeat([]byte{0xAB}, 20)}
	fingerprintAttr = attr{0x8028, []byte{1, 2, 3, 4}}
)

func username(s string) attr { return attr{0x0006, []byte(s)} }

// bindingRequest is a client's connectivity check as libwebrtc sends it.
var bindingRequest = stunMessage(0x0001, username("SrvUfragXyZ1:Cl1E"), attr{0xC057, []byte{0, 1, 0, 10}}, controllingAttr, priorityAttr, integrityAttr, fingerprintAttr)

func TestBindingUsername(t *testing.T) {
	for name, msg := range map[string][]byte{
		"libwebrtc order": bindingRequest,
		"username later":  stunMessage(0x0001, priorityAttr, controllingAttr, username("SrvUfragXyZ1:Cl1E"), integrityAttr),
		"no integrity":    stunMessage(0x0001, username("SrvUfragXyZ1:Cl1E")),
	} {
		server, client, err := BindingUsername(msg)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if server != "SrvUfragXyZ1" || client != "Cl1E" {
			t.Errorf("%s: got %q, %q; want SrvUfragXyZ1, Cl1E", name, server, client)
		}
	}
}

func TestBindingUsernameRejects(t *testing.T) {
	badCookie := bytes.Clone(bindingRequest)
	badCookie[4] = 0x12
	longLength := bytes.Clone(bindingRequest)
	binary.BigEndian.PutUint16(longLength[2:], uint16(len(bindingRequest)-20+4))
	oddLength := append(bytes.Clone(bindingRequest), 0, 0)
	binary.BigEndian.PutUint16(oddLength[2:], uint16(len(oddLength)-20))
	// The USERNAME claims more bytes than the message has.
	truncatedAttr := stunMessage(0x0001, username("abcd:efgh"))
	binary.BigEndian.PutUint16(truncatedAttr[22:], 13)
	// The message ends inside an attribute header.
	truncatedHeader := append(stunMessage(0x0001, username("abcd:efgh")), 0x00, 0x24, 0, 0)
	truncatedHeader = truncatedHeader[:len(truncatedHeader)-2]
	binary.BigEndian.PutUint16(truncatedHeader[2:], uint16(len(truncatedHeader)-20))
	// The USERNAME's padding is cut off.
	unpadded := stunMessage(0x0001, username("abcd:efghi"))
	unpadded = unpadded[:len(unpadded)-2]
	binary.BigEndian.PutUint16(unpadded[2:], uint16(len(unpadded)-20))

	// A DTLS 1.2 ClientHello record header and an SCTP common header.
	dtls := append([]byte{0x16, 0xfe, 0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x7c, 0x01}, make([]byte, 120)...)
	sctp := append([]byte{0x13, 0x88, 0x13, 0x88, 0, 0, 0, 0, 0x12, 0x34, 0x56, 0x78}, make([]byte, 20)...)

	for name, msg := range map[string][]byte{
		"empty":                  nil,
		"short":                  bindingRequest[:19],
		"header only, no attrs":  stunMessage(0x0001),
		"bad cookie":             badCookie,
		"success response":       stunMessage(0x0101, username("SrvUfragXyZ1:Cl1E")),
		"indication":             stunMessage(0x0011, username("SrvUfragXyZ1:Cl1E")),
		"top bits set":           stunMessage(0x4001, username("SrvUfragXyZ1:Cl1E")),
		"length past the end":    longLength,
		"length not 4-aligned":   oddLength,
		"truncated attribute":    truncatedAttr,
		"truncated attr header":  truncatedHeader,
		"unpadded attribute":     unpadded,
		"no username":            stunMessage(0x0001, priorityAttr, integrityAttr),
		"username after MI":      stunMessage(0x0001, priorityAttr, integrityAttr, username("SrvUfragXyZ1:Cl1E")),
		"username after MI-256":  stunMessage(0x0001, attr{0x001C, make([]byte, 32)}, username("SrvUfragXyZ1:Cl1E")),
		"username without colon": stunMessage(0x0001, username("SrvUfragXyZ1")),
		"empty server ufrag":     stunMessage(0x0001, username(":Cl1E")),
		"empty client ufrag":     stunMessage(0x0001, username("SrvUfragXyZ1:")),
		"short server ufrag":     stunMessage(0x0001, username("abc:Cl1E")),
		"bad server chars":       stunMessage(0x0001, username("Srv-Ufrag:Cl1E")),
		"bad client chars":       stunMessage(0x0001, username("SrvUfragXyZ1:Cl\x001E")),
		"two colons":             stunMessage(0x0001, username("abcd:efgh:ijkl")),
		"DTLS":                   dtls,
		"SCTP":                   sctp,
	} {
		if s, c, err := BindingUsername(msg); !errors.Is(err, ErrNotBindingRequest) {
			t.Errorf("%s: got %q, %q, %v; want ErrNotBindingRequest", name, s, c, err)
		}
	}
}

func FuzzBindingUsername(f *testing.F) {
	f.Add(bindingRequest)
	f.Add(stunMessage(0x0001, priorityAttr, username("abcd:efgh")))
	f.Add(stunMessage(0x0001, integrityAttr, username("abcd:efgh")))
	f.Add([]byte{0x16, 0xfe, 0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x7c, 0x01})
	f.Fuzz(func(t *testing.T, b []byte) {
		server, client, err := BindingUsername(b)
		if err != nil {
			return
		}
		if !validUfrag(server) || !validUfrag(client) {
			t.Fatalf("invalid ufrags %q, %q", server, client)
		}
		if len(b) < 20 || b[0] != 0 || b[1] != 1 || binary.BigEndian.Uint32(b[4:]) != 0x2112A442 {
			t.Fatalf("accepted a non-Binding Request %x", b)
		}
		if !bytes.Contains(b, []byte(server+":"+client)) {
			t.Fatalf("username %s:%s not in %x", server, client, b)
		}
	})
}
