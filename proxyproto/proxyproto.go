// Package proxyproto reads and writes PROXY protocol version 2 headers
// (https://www.haproxy.org/download/2.9/doc/proxy-protocol.txt), which tell
// a backend the client's real address.
package proxyproto

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
)

const signature = "\r\n\r\n\x00\r\nQUIT\n"

const (
	verCmdLocal = 0x20 // version 2, LOCAL
	verCmdProxy = 0x21 // version 2, PROXY

	famUnspec  = 0x00
	famTCPv4   = 0x11
	famTCPv6   = 0x21
	addrLenV4  = 12
	addrLenV6  = 36
	headerSize = 16
)

// HeaderV2 returns the header for a TCP connection from src to dst (the
// address the client connected to). IPv4-mapped addresses are sent as IPv4;
// when only one side is IPv4, both are sent as IPv6. Anything but two TCP
// addresses gets a LOCAL header: the backend uses the connection's own.
func HeaderV2(src, dst net.Addr) []byte {
	s, sok := tcpAddrPort(src)
	d, dok := tcpAddrPort(dst)
	if !sok || !dok {
		h := make([]byte, headerSize)
		copy(h, signature)
		h[12] = verCmdLocal
		h[13] = famUnspec
		return h
	}
	if s.Addr().Is4() && d.Addr().Is4() {
		h := make([]byte, headerSize, headerSize+addrLenV4)
		copy(h, signature)
		h[12] = verCmdProxy
		h[13] = famTCPv4
		binary.BigEndian.PutUint16(h[14:], addrLenV4)
		sa, da := s.Addr().As4(), d.Addr().As4()
		h = append(h, sa[:]...)
		h = append(h, da[:]...)
		h = binary.BigEndian.AppendUint16(h, s.Port())
		return binary.BigEndian.AppendUint16(h, d.Port())
	}
	h := make([]byte, headerSize, headerSize+addrLenV6)
	copy(h, signature)
	h[12] = verCmdProxy
	h[13] = famTCPv6
	binary.BigEndian.PutUint16(h[14:], addrLenV6)
	sa, da := s.Addr().As16(), d.Addr().As16()
	h = append(h, sa[:]...)
	h = append(h, da[:]...)
	h = binary.BigEndian.AppendUint16(h, s.Port())
	return binary.BigEndian.AppendUint16(h, d.Port())
}

func tcpAddrPort(a net.Addr) (netip.AddrPort, bool) {
	t, ok := a.(*net.TCPAddr)
	if !ok || t == nil {
		return netip.AddrPort{}, false
	}
	ap := t.AddrPort()
	if !ap.Addr().IsValid() {
		return netip.AddrPort{}, false
	}
	// Zones cannot be encoded.
	return netip.AddrPortFrom(ap.Addr().Unmap().WithZone(""), ap.Port()), true
}

var errInvalid = errors.New("invalid TCP PROXY v2 header")

// ReadV2 reads one PROXY command for TCP from an already trusted peer.
// The caller sets the deadline. Discard framed TLVs without forwarding them.
func ReadV2(r *bufio.Reader) (*net.TCPAddr, *net.TCPAddr, error) {
	var h [headerSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, nil, err
	}
	if string(h[:12]) != signature || h[12] != verCmdProxy {
		return nil, nil, errInvalid
	}
	var size int
	switch h[13] {
	case famTCPv4:
		size = addrLenV4
	case famTCPv6:
		size = addrLenV6
	default:
		return nil, nil, errInvalid
	}
	remaining := int(binary.BigEndian.Uint16(h[14:])) - size
	if remaining < 0 {
		return nil, nil, errInvalid
	}
	var addr [addrLenV6]byte
	if _, err := io.ReadFull(r, addr[:size]); err != nil {
		return nil, nil, err
	}
	for remaining > 0 {
		var tlv [3]byte
		if remaining < len(tlv) {
			return nil, nil, errInvalid
		}
		if _, err := io.ReadFull(r, tlv[:]); err != nil {
			return nil, nil, err
		}
		n := int(binary.BigEndian.Uint16(tlv[1:]))
		remaining -= len(tlv) + n
		if remaining < 0 {
			return nil, nil, errInvalid
		}
		if _, err := r.Discard(n); err != nil {
			return nil, nil, err
		}
	}
	width := (size - 4) / 2
	src := &net.TCPAddr{IP: addr[:width], Port: int(binary.BigEndian.Uint16(addr[size-4:]))}
	dst := &net.TCPAddr{IP: addr[width : 2*width], Port: int(binary.BigEndian.Uint16(addr[size-2:]))}
	return src, dst, nil
}
