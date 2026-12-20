package minecraft

import (
	"bufio"
	"errors"
	"io"
)

const (
	packetLoginStart         = 0x00
	packetEncryptionResponse = 0x01

	// MaxLoginFrame bounds the login frames followed. Login Start and
	// Encryption Response take a few hundred bytes, cookie responses 5 KiB.
	MaxLoginFrame  = 32 << 10
	maxLoginFrames = 16
)

// FollowLogin copies login frames up to the client's key response, the
// activity signal even when the peers apply encryption later (26.4).
// It gives up (false, nil) on oversized or malformed frames or after
// maxLoginFrames. Every byte read is copied.
func FollowLogin(dst io.Writer, src *bufio.Reader) (bool, error) {
	for range maxLoginFrames {
		raw, payload, err := ReadFrame(src, MaxLoginFrame)
		if len(raw) > 0 {
			if _, werr := dst.Write(raw); werr != nil {
				return false, werr
			}
		}
		switch {
		case errors.Is(err, errFrameTooLarge), errors.Is(err, errVarIntTooLong), errors.Is(err, errMalformed):
			return false, nil
		case err != nil:
			return false, err
		}
		if id, err := packetID(payload); err == nil && id == packetEncryptionResponse {
			return true, nil
		}
	}
	return false, nil
}
