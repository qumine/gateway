package proxyproto

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"net"
	"net/netip"
	"testing"
)

func tcp(s string) *net.TCPAddr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(s)) }

func TestHeaderV2(t *testing.T) {
	for _, tc := range []struct {
		name     string
		src, dst net.Addr
		want     string // after the signature
	}{
		{"IPv4", tcp("192.0.2.10:51234"), tcp("10.0.0.5:25565"),
			"21" + "11" + "000c" + "c000020a" + "0a000005" + "c822" + "63dd"},
		{"IPv6", tcp("[2001:db8::1]:40000"), tcp("[2001:db8::2]:25565"),
			"21" + "21" + "0024" + "20010db8000000000000000000000001" + "20010db8000000000000000000000002" + "9c40" + "63dd"},
		{"IPv4-mapped as IPv4", tcp("[::ffff:192.0.2.10]:1000"), tcp("10.0.0.5:25565"),
			"21" + "11" + "000c" + "c000020a" + "0a000005" + "03e8" + "63dd"},
		{"one IPv4 side as IPv6", tcp("192.0.2.10:1000"), tcp("[2001:db8::2]:25565"),
			"21" + "21" + "0024" + "00000000000000000000ffffc000020a" + "20010db8000000000000000000000002" + "03e8" + "63dd"},
		{"not TCP: LOCAL", &net.UnixAddr{Name: "/tmp/x", Net: "unix"}, tcp("10.0.0.5:25565"),
			"20" + "00" + "0000"},
	} {
		h := HeaderV2(tc.src, tc.dst)
		if got := hex.EncodeToString(h); got != "0d0a0d0a000d0a515549540a"+tc.want {
			t.Errorf("%s: header = %s\nwant                   0d0a0d0a000d0a515549540a%s", tc.name, got, tc.want)
		}
	}
}

func TestReadV2(t *testing.T) {
	src, dst := tcp("[2001:db8::1]:50000"), tcp("[2001:db8::2]:25565")
	h := HeaderV2(src, dst)
	h[15] += 4
	r := bufio.NewReader(bytes.NewReader(append(h, 0xee, 0, 1, 42, 0xfe)))
	s, d, err := ReadV2(r)
	if err != nil || s.String() != src.String() || d.String() != dst.String() {
		t.Fatalf("addresses %v -> %v, err %v", s, d, err)
	}
	if b, err := r.ReadByte(); err != nil || b != 0xfe {
		t.Fatal("lost first Minecraft byte")
	}
	for _, bad := range [][]byte{
		h[:15], h[:30], h, append(h, 0xee, 0, 2, 42),
	} {
		if _, _, err := ReadV2(bufio.NewReader(bytes.NewReader(bad))); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
	for offset, value := range map[int]byte{0: 0, 12: verCmdLocal, 13: 0x22, 15: 35} {
		bad := bytes.Clone(h)
		bad[15] = addrLenV6
		bad[offset] = value
		if _, _, err := ReadV2(bufio.NewReader(bytes.NewReader(bad))); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
}
