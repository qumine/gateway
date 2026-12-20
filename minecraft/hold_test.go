package minecraft

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestLoginStart(t *testing.T) {
	uuid := [16]byte{0x06, 0x9a, 0x79, 0xf4, 0x44, 0xe9, 0x47, 0x26, 0xa5, 0xbe, 0xfc, 0xa9, 0x0e, 0x38, 0xaa, 0xf5}
	ls, err := ParseLoginStart(append(AppendString([]byte{0x00}, "Notch"), uuid[:]...))
	if err != nil || ls.Name != "Notch" || ls.UUID != uuid {
		t.Fatalf("ParseLoginStart = %+v, %v", ls, err)
	}
	for _, bad := range [][]byte{
		AppendString([]byte{0x00}, "Notch"),                                     // no UUID (before 1.20.2)
		append(AppendString([]byte{0x00}, ""), uuid[:]...),                      // empty name
		append(AppendString([]byte{0x00}, strings.Repeat("a", 17)), uuid[:]...), // too long
		{0x01},
	} {
		if _, err := ParseLoginStart(bad); !errors.Is(err, errMalformed) {
			t.Errorf("ParseLoginStart(%x) = %v, want errMalformed", bad, err)
		}
	}
	if !IsLoginAcknowledged([]byte{0x03}) || IsLoginAcknowledged([]byte{0x03, 0x01}) {
		t.Error("IsLoginAcknowledged")
	}
}

// The simulated client uses HoldProfileFor too. Check actual, framed bytes
// against independent expectations for each protocol, including versions
// where the packet IDs stayed the same but the payload changed.
func TestHoldPacketsByVersion(t *testing.T) {
	ls := LoginStart{Name: "Steve", UUID: [16]byte{0xde, 0xad}}
	session := [16]byte{0xaa, 15: 0xbb}
	const (
		profile     = "02" + "dead0000000000000000000000000000" + "055374657665" + "00"
		strict      = "19" + profile + "00" // strict error handling disabled
		plain       = "18" + profile
		withSession = profile + "aa0000000000000000000000000000bb"
		target      = "09612e6578616d706c65e2c701" // a.example:25570
		transfer    = "0e0b" + target
	)
	for _, tc := range []struct {
		version         string
		protocol        int32
		login, transfer string
	}{
		{"1.20.5", 766, strict, transfer},
		{"1.21", 767, strict, transfer},
		{"1.21.2", 768, plain, transfer},
		{"1.21.4", 769, plain, transfer},
		{"1.21.5", 770, plain, transfer},
		{"1.21.6", 771, plain, transfer},
		{"1.21.7", 772, plain, transfer},
		{"1.21.9", 773, plain, transfer},
		{"1.21.11", 774, plain, transfer},
		{"26.1", 775, plain, transfer},
		{"26.2", 776, "28" + withSession, transfer},
		{"26.3", 777, "28" + withSession, "0e0c" + target},
		// No connection options and an empty property map are both explicit.
		{"26.4", 778, "29" + withSession + "00", "0f0c" + target + "00"},
		{"26.4.1", 779, "29" + withSession + "00", "0f0c" + target + "00"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			p, ok := HoldProfileFor(tc.protocol)
			if !ok {
				t.Fatalf("protocol %d cannot be held", tc.protocol)
			}
			if got := LoginFinishedPacket(p, ls, session); hex.EncodeToString(got) != tc.login {
				t.Errorf("Login Success = %x, want %s", got, tc.login)
			}
			if got := ConfigTransferPacket(p, "a.example", 25570); hex.EncodeToString(got) != tc.transfer {
				t.Errorf("Transfer = %x, want %s", got, tc.transfer)
			}
		})
	}
}

func TestConfigurationPackets(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  []byte
		want string
	}{
		{"keep-alive", ConfigKeepAlivePacket(-2), "0904fffffffffffffffe"},
		// A root TAG_String: type, u16 length, modified UTF-8.
		{"disconnect", ConfigDisconnectPacket("Bye.\nSoon."), "0e0208000a" + hex.EncodeToString([]byte("Bye.\nSoon."))},
	} {
		if got := hex.EncodeToString(tc.got); got != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestNBTStringIsModifiedUTF8(t *testing.T) {
	got := appendNBTString(nil, "a\x00§😀")
	want := []byte{0x08, 0x00, 0x0b, 'a', 0xc0, 0x80, 0xc2, 0xa7, 0xed, 0xa0, 0xbd, 0xed, 0xb8, 0x80}
	if !bytes.Equal(got, want) {
		t.Errorf("appendNBTString = %x, want %x", got, want)
	}
}
