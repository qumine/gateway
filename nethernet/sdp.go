package nethernet

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
)

const (
	// MaxSDPBytes is the largest offer or answer the rewrites accept.
	MaxSDPBytes = 64 << 10
	// MaxSDPLines is the most lines an offer or answer may have.
	MaxSDPLines = 200
	// MaxAdvertiseAddresses is the most addresses RewriteAnswer advertises.
	MaxAdvertiseAddresses = 16
)

var (
	// ErrSDPTooLarge is returned for an offer or answer over MaxSDPBytes or
	// MaxSDPLines.
	ErrSDPTooLarge = errors.New("nethernet: SDP too large")
	// ErrSDPInvalid is returned for an offer or answer the rewrites can't
	// handle: a NUL byte, a carriage return outside an end of line, an
	// invalid or ambiguous ICE username fragment, or an answer without a
	// media section.
	ErrSDPInvalid = errors.New("nethernet: invalid SDP")
	// ErrNoUfrag is returned for an answer without a=ice-ufrag.
	ErrNoUfrag = errors.New("nethernet: SDP answer without a=ice-ufrag")
)

var (
	crlf = []byte("\r\n")
	lf   = []byte("\n")
)

// Validate before rewriting so even discarded candidate lines respect
// the limits. bytes.Lines keeps the original terminators for forwarding.
func validateLines(sdp []byte) error {
	if len(sdp) > MaxSDPBytes {
		return ErrSDPTooLarge
	}
	if bytes.IndexByte(sdp, 0) >= 0 {
		return fmt.Errorf("%w: NUL byte", ErrSDPInvalid)
	}
	n := 0
	for raw := range bytes.Lines(sdp) {
		n++
		if n > MaxSDPLines {
			return ErrSDPTooLarge
		}
		if bytes.IndexByte(lineText(raw), '\r') >= 0 {
			return fmt.Errorf("%w: carriage return without line feed", ErrSDPInvalid)
		}
	}
	return nil
}

func lineText(raw []byte) []byte {
	n := len(raw)
	if n > 0 && raw[n-1] == '\n' {
		n--
		if n > 0 && raw[n-1] == '\r' {
			n--
		}
	}
	return raw[:n]
}

// attribute returns the name and value of an a= line (RFC 8866 §5.13);
// ok is false for other lines.
func attribute(text []byte) (name, value []byte, ok bool) {
	rest, ok := bytes.CutPrefix(text, []byte("a="))
	if !ok {
		return nil, nil, false
	}
	name, value, _ = bytes.Cut(rest, []byte(":"))
	return name, value, true
}

// Both candidate attributes are removed. Only the end marker is
// restored after the relay's candidates in an answer.
func candidate(text []byte) (remove, end bool) {
	name, _, _ := attribute(text)
	end = string(name) == "end-of-candidates"
	return end || string(name) == "candidate", end
}

// RewriteOffer returns offer without its ICE candidates: every a=candidate
// and a=end-of-candidates line is removed, everything else is kept byte for
// byte. The backend then learns the client's address only from the relay's
// connectivity checks, so it sends media nowhere but to the relay.
//
// Offers over MaxSDPBytes or MaxSDPLines are refused with ErrSDPTooLarge,
// offers with a NUL byte or a lone carriage return with ErrSDPInvalid.
func RewriteOffer(offer []byte) ([]byte, error) {
	if err := validateLines(offer); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(offer))
	for raw := range bytes.Lines(offer) {
		if remove, _ := candidate(lineText(raw)); !remove {
			out = append(out, raw...)
		}
	}
	return out, nil
}

// RewriteAnswer returns the answer's ICE username fragment (a=ice-ufrag),
// which starts the USERNAME of the client's STUN checks, and answer with its
// candidates replaced: every a=candidate and a=end-of-candidates line is
// removed, and each media section ends with one host candidate per address
// in addrs on port, followed by a=end-of-candidates if the section had one.
// Everything else is kept byte for byte; added lines end like the answer's
// first line.
//
// Answers without a=ice-ufrag are refused with ErrNoUfrag. Answers with an
// invalid ufrag (RFC 8839 §5.4: 4 to 256 letters, digits, '+' or '/'), with
// different ufrags, or without a media section are refused with
// ErrSDPInvalid, as are the answers RewriteOffer refuses. addrs must have 1
// to MaxAdvertiseAddresses addresses without zones, and port must not be 0.
func RewriteAnswer(answer []byte, addrs []netip.Addr, port uint16) (ufrag string, out []byte, err error) {
	if len(addrs) == 0 || len(addrs) > MaxAdvertiseAddresses {
		return "", nil, fmt.Errorf("nethernet: %d addresses to advertise, want 1 to %d", len(addrs), MaxAdvertiseAddresses)
	}
	for _, a := range addrs {
		if !a.IsValid() || a.Zone() != "" {
			return "", nil, fmt.Errorf("nethernet: can't advertise address %q", a)
		}
	}
	if port == 0 {
		return "", nil, errors.New("nethernet: can't advertise port 0")
	}
	if err := validateLines(answer); err != nil {
		return "", nil, err
	}

	eol := crlf
	sections := 0
	for raw := range bytes.Lines(answer) {
		text := lineText(raw)
		if bytes.HasPrefix(text, []byte("m=")) {
			sections++
		}
		if name, value, ok := attribute(text); ok && string(name) == "ice-ufrag" {
			if !validUfrag(string(value)) {
				return "", nil, fmt.Errorf("%w: invalid ICE username fragment", ErrSDPInvalid)
			}
			if ufrag != "" && ufrag != string(value) {
				return "", nil, fmt.Errorf("%w: conflicting ICE username fragments", ErrSDPInvalid)
			}
			ufrag = string(value)
		}
	}
	if i := bytes.IndexByte(answer, '\n'); i >= 0 && (i == 0 || answer[i-1] != '\r') {
		eol = lf
	}
	if ufrag == "" {
		return "", nil, ErrNoUfrag
	}
	if sections == 0 {
		return "", nil, fmt.Errorf("%w: no media section", ErrSDPInvalid)
	}

	candidates := make([]byte, 0, 96*len(addrs))
	for i, a := range addrs {
		// RFC 8445 §5.1.2.1: host type preference 126, the local
		// preference falling with each address, component 1.
		priority := 126<<24 | (65535-i)<<8 | 255
		candidates = append(candidates, "a=candidate:"...)
		candidates = strconv.AppendInt(candidates, int64(i+1), 10)
		candidates = append(candidates, " 1 udp "...)
		candidates = strconv.AppendInt(candidates, int64(priority), 10)
		candidates = append(candidates, ' ')
		candidates = a.Unmap().AppendTo(candidates)
		candidates = append(candidates, ' ')
		candidates = strconv.AppendUint(candidates, uint64(port), 10)
		candidates = append(candidates, " typ host"...)
		candidates = append(candidates, eol...)
	}

	out = make([]byte, 0, len(answer)+sections*(len(candidates)+len("a=end-of-candidates\r\n")))
	inSection, ended := false, false
	endSection := func() {
		if !inSection {
			return
		}
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, eol...)
		}
		out = append(out, candidates...)
		if ended {
			out = append(append(out, "a=end-of-candidates"...), eol...)
		}
	}
	for raw := range bytes.Lines(answer) {
		text := lineText(raw)
		if bytes.HasPrefix(text, []byte("m=")) {
			endSection()
			inSection, ended = true, false
		}
		if remove, end := candidate(text); remove {
			ended = ended || end
			continue
		}
		out = append(out, raw...)
	}
	endSection()
	return ufrag, out, nil
}

// validUfrag reports whether s is a valid ICE username fragment (RFC 8839
// §5.4): 4 to 256 ice-chars.
func validUfrag(s string) bool {
	if len(s) < 4 || len(s) > 256 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '+', c == '/':
			continue
		default:
			return false
		}
	}
	return true
}
