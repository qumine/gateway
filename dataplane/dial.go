package dataplane

import (
	"context"
	"math/rand/v2"
	"net"
	"net/netip"
	"time"
)

// A random start spreads connections across ready endpoints. Each attempt
// gets its own timeout. The index also identifies the paired Bedrock media
// endpoint. Callers check route ownership again after dialing.
func dialEndpoint(ctx context.Context, protocol string, endpoints []netip.AddrPort, timeout time.Duration, dial func(context.Context, string) (net.Conn, error)) (net.Conn, int, error) {
	const maxDialTries = 2
	start := rand.IntN(len(endpoints))
	var err error
	for i := range min(len(endpoints), maxDialTries) {
		idx := (start + i) % len(endpoints)
		dctx, cancel := context.WithTimeout(ctx, timeout)
		var conn net.Conn
		began := time.Now()
		conn, err = dial(dctx, endpoints[idx].String())
		cancel()
		recordDial(protocol, began, err)
		if err == nil {
			return conn, idx, nil
		}
	}
	return nil, 0, err
}

func dialTCP(ctx context.Context, address string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", address)
}
