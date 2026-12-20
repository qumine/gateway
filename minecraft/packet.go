// Package minecraft handles Minecraft: Java Edition connections before
// encryption, on uncompressed frames: a VarInt length, a VarInt packet ID
// and the data.
package minecraft

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var (
	errVarIntTooLong = errors.New("minecraft: VarInt is longer than 5 bytes")
	errFrameTooLarge = errors.New("minecraft: frame exceeds the size limit")
	errMalformed     = errors.New("minecraft: malformed packet")
)

const maxVarIntLen = 5

// ReadVarInt reads a VarInt and returns it with its encoded length.
func ReadVarInt(r io.ByteReader) (int32, int, error) {
	var v uint32
	for i := range maxVarIntLen {
		b, err := r.ReadByte()
		if err != nil {
			if i > 0 && errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return 0, i, err
		}
		v |= uint32(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return int32(v), i + 1, nil
		}
	}
	return 0, maxVarIntLen, errVarIntTooLong
}

// AppendVarInt uses Minecraft's two's-complement encoding. Negative values occupy five bytes.
func AppendVarInt(b []byte, v int32) []byte {
	u := uint32(v)
	for u >= 0x80 {
		b = append(b, byte(u)|0x80)
		u >>= 7
	}
	return append(b, byte(u))
}

// AppendString appends a VarInt byte length and the UTF-8 bytes.
func AppendString(b []byte, s string) []byte {
	b = AppendVarInt(b, int32(len(s)))
	return append(b, s...)
}

// Frame wraps a packet (ID and data) in a length-prefixed frame.
func Frame(packetID int32, data []byte) []byte {
	return append(frameHeader(packetID, len(data)), data...)
}

// Reserve the payload in the final frame so even multi-byte IDs only need
// a stack-sized scratch buffer.
func frameHeader(packetID int32, dataLen int) []byte {
	var scratch [maxVarIntLen]byte
	id := AppendVarInt(scratch[:0], packetID)
	size := len(id) + dataLen
	out := AppendVarInt(make([]byte, 0, maxVarIntLen+size), int32(size))
	return append(out, id...)
}

// ReadFrame reads one frame of at most limit payload bytes. It returns the
// raw bytes as read (length prefix included), so a proxy can replay them,
// and the payload (packet ID and data). On an error, raw holds the bytes
// consumed so far.
func ReadFrame(r *bufio.Reader, limit int) (raw, payload []byte, err error) {
	var prefix [maxVarIntLen]byte
	n, length, err := frameLength(r, limit, &prefix)
	if err != nil {
		return bytes.Clone(prefix[:n]), nil, err
	}
	raw = make([]byte, n+length)
	copy(raw, prefix[:n])
	if m, err := io.ReadFull(r, raw[n:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return raw[:n+m], nil, err
	}
	return raw, raw[n:], nil
}

// DiscardFrame skips one bounded frame without allocating its payload.
// A held client only needs to signal that it sent a complete frame.
func DiscardFrame(r *bufio.Reader, limit int) error {
	var prefix [maxVarIntLen]byte
	_, length, err := frameLength(r, limit, &prefix)
	if err != nil {
		return err
	}
	// Discard refills one reader buffer at a time. For larger frames,
	// io.Discard's bulk reads avoid a syscall per small refill.
	if length <= r.Buffered() {
		_, err = r.Discard(length)
	} else {
		_, err = io.CopyN(io.Discard, r, int64(length))
	}
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func frameLength(r *bufio.Reader, limit int, prefix *[maxVarIntLen]byte) (int, int, error) {
	n := 0
	var length uint32
	for {
		if n == len(prefix) {
			return n, 0, errVarIntTooLong
		}
		b, err := r.ReadByte()
		if err != nil {
			if n > 0 && errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return n, 0, err
		}
		prefix[n] = b
		length |= uint32(b&0x7f) << (7 * n)
		n++
		// The bits read so far are a lower bound of the length, so an
		// oversized frame is rejected before more of it is read.
		if length > uint32(limit) {
			return n, 0, errFrameTooLarge
		}
		if b&0x80 == 0 {
			break
		}
	}
	if length == 0 {
		return n, 0, fmt.Errorf("%w: empty frame", errMalformed)
	}
	return n, int(length), nil
}

type packetReader struct {
	b   []byte
	off int
}

func (p *packetReader) ReadByte() (byte, error) {
	if p.off >= len(p.b) {
		return 0, io.ErrUnexpectedEOF
	}
	c := p.b[p.off]
	p.off++
	return c, nil
}

func (p *packetReader) varInt() (int32, error) {
	v, _, err := ReadVarInt(p)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errMalformed, err)
	}
	return v, nil
}

func (p *packetReader) string(limit int) (string, error) {
	n, err := p.varInt()
	if err != nil {
		return "", err
	}
	if n < 0 || int(n) > limit {
		return "", fmt.Errorf("%w: string of %d bytes exceeds %d", errMalformed, n, limit)
	}
	if len(p.b)-p.off < int(n) {
		return "", fmt.Errorf("%w: truncated string", errMalformed)
	}
	s := string(p.b[p.off : p.off+int(n)])
	p.off += int(n)
	return s, nil
}

func (p *packetReader) uint16() (uint16, error) {
	if len(p.b)-p.off < 2 {
		return 0, fmt.Errorf("%w: truncated", errMalformed)
	}
	v := binary.BigEndian.Uint16(p.b[p.off:])
	p.off += 2
	return v, nil
}

func (p *packetReader) remaining() []byte { return p.b[p.off:] }
