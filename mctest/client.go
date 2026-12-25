package mctest

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/qumine/gateway/minecraft"
)

// Dial connects to the gateway with a deadline for the whole exchange.
func Dial(addr string) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	return c, nil
}

// StatusResult is the outcome of a server list ping.
type StatusResult struct {
	Status minecraft.Status
	Pong   bool
}

// Ping runs a server list ping on c: handshake, Status Request, Ping.
func Ping(c net.Conn, host string, protocol int32) (StatusResult, error) {
	var res StatusResult
	if _, err := c.Write(append(Handshake(host, protocol, minecraft.IntentStatus), statusRequest()...)); err != nil {
		return res, err
	}
	r := bufio.NewReader(c)
	_, payload, err := minecraft.ReadFrame(r, 1<<20)
	if err != nil {
		return res, fmt.Errorf("reading status: %w", err)
	}
	js, err := readString(bytes.NewReader(payload[1:]))
	if err != nil {
		return res, err
	}
	if err := json.Unmarshal([]byte(js), &res.Status); err != nil {
		return res, fmt.Errorf("decoding %s: %w", js, err)
	}
	want := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	if _, err := c.Write(pingRequest(want)); err != nil {
		return res, err
	}
	_, payload, err = minecraft.ReadFrame(r, 64)
	if err != nil {
		return res, fmt.Errorf("reading pong: %w", err)
	}
	res.Pong = bytes.Equal(payload, append([]byte{0x01}, want[:]...))
	return res, nil
}

// Join sends a handshake with login intent and a Login Start on c, then
// reads one frame and returns the message if it is a Login Disconnect.
func Join(c net.Conn, host string) (string, error) {
	if _, err := c.Write(append(Handshake(host, 767, minecraft.IntentLogin), LoginStart("Steve", [16]byte{})...)); err != nil {
		return "", err
	}
	_, payload, err := minecraft.ReadFrame(bufio.NewReader(c), 1<<20)
	if err != nil {
		return "", err
	}
	if payload[0] != 0x00 {
		return "", fmt.Errorf("packet 0x%02x is not a disconnect", payload[0])
	}
	js, err := readString(bytes.NewReader(payload[1:]))
	if err != nil {
		return "", err
	}
	var t minecraft.TextComponent
	if err := json.Unmarshal([]byte(js), &t); err != nil {
		return "", err
	}
	return t.Text, nil
}

// ExpectClosed sends a handshake and a Status Request on c and reports an
// error unless the gateway closes c at once without a response. It needs a
// synctest bubble, where time only passes while the gateway waits.
func ExpectClosed(c net.Conn, host string, intent minecraft.Intent) error {
	start := time.Now()
	_, _ = c.Write(append(Handshake(host, 767, intent), statusRequest()...))
	b, _ := io.ReadAll(c)
	if len(b) > 0 {
		return fmt.Errorf("got %d bytes, want none", len(b))
	}
	if d := time.Since(start); d != 0 {
		return fmt.Errorf("closed after %v, want at once", d)
	}
	return nil
}

// HeldJoin is how a join the gateway held ended.
type HeldJoin struct {
	// Host and Port are the Transfer's target, empty without a Transfer.
	Host string
	Port int32
	// Properties are carried separately from the Transfer host since 26.4.
	Properties map[string]string
	// Disconnect is the reason of a configuration Disconnect.
	Disconnect string
	// LoginDisconnect is set when the gateway did not hold the client and
	// answered the login with a Login Disconnect instead.
	LoginDisconnect bool
	KeepAlives      int
	Held            time.Duration
}

// JoinHeld logs in on c like a client of the given protocol version,
// answers keep-alives in the configuration phase, and returns once the
// gateway transfers or disconnects it.
func JoinHeld(c net.Conn, host string, port uint16, protocol int32) (HeldJoin, error) {
	var res HeldJoin
	profile, ok := minecraft.HoldProfileFor(protocol)
	if !ok {
		return res, fmt.Errorf("protocol %d cannot be held", protocol)
	}
	start := time.Now()
	msg := append(handshake(host, port, protocol, minecraft.IntentLogin), LoginStart("Steve", [16]byte{0xde, 0xad})...)
	if _, err := c.Write(msg); err != nil {
		return res, err
	}
	r := bufio.NewReader(c)
	_, payload, err := minecraft.ReadFrame(r, 1<<20)
	if err != nil {
		return res, fmt.Errorf("reading the login answer: %w", err)
	}
	switch payload[0] {
	case 0x00:
		res.LoginDisconnect = true
		return res, nil
	case 0x02:
		if err := checkLoginFinished(profile, payload); err != nil {
			return res, fmt.Errorf("reading Login Success for protocol %d: %w", protocol, err)
		}
	default:
		return res, fmt.Errorf("login answer 0x%02x is neither a disconnect nor a Login Success", payload[0])
	}
	// Like the vanilla client: acknowledge, then client information and the
	// brand.
	ack := loginAcknowledged()
	ack = append(ack, minecraft.Frame(0x00, []byte("client information"))...)
	ack = append(ack, minecraft.Frame(0x02, minecraft.AppendString(minecraft.AppendString(nil, "minecraft:brand"), "vanilla"))...)
	if _, err := c.Write(ack); err != nil {
		return res, err
	}
	for {
		_, payload, err := minecraft.ReadFrame(r, 1<<20)
		if err != nil {
			return res, fmt.Errorf("held for %s: %w", time.Since(start).Round(time.Millisecond), err)
		}
		if id, ok := keepAliveID(payload); ok {
			res.KeepAlives++
			if _, err := c.Write(minecraft.Frame(0x04, binary.BigEndian.AppendUint64(nil, uint64(id)))); err != nil {
				return res, err
			}
			continue
		}
		res.Held = time.Since(start)
		if reason, ok := disconnectReason(payload); ok {
			res.Disconnect = reason
			return res, nil
		}
		if err := res.readTransfer(profile, payload); err != nil {
			return res, fmt.Errorf("unexpected packet 0x%02x while held: %w", payload[0], err)
		}
		return res, nil
	}
}
