//go:build load

package voiceqa

import (
	"bytes"
	"encoding/binary"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSwitchUnderLoad(t *testing.T) {
	const clients = 16
	const count = 250
	a := world(t)
	_, first, kill := gateway(t, a)
	_, second, _ := gateway(t, a)
	c := make([]*net.UDPConn, clients)
	ids := make([]int, clients)
	for i := range clients {
		c[i] = local(t)
		ids[i] = i + 1
	}
	reg(a, ids...)
	roundtrip(t, c[0], first, a, 1)
	roundtrip(t, c[1], second, a, 2)
	var replies, bad atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			got, sender := read(a.plugin, 2*time.Second)
			if len(got) == 0 {
				return
			}
			if _, err := a.plugin.WriteToUDPAddrPort(got, sender); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	start := time.Now().Add(100 * time.Millisecond)
	for i := range clients {
		wg.Go(func() {
			for j := range count {
				time.Sleep(time.Until(start.Add(time.Duration(j) * 20 * time.Millisecond)))
				edge := first
				if j >= count/2 {
					edge = second
				}
				buf := packet(byte(i + 1))
				binary.BigEndian.PutUint32(buf[19:], uint32(j))
				if _, err := c[i].WriteToUDPAddrPort(buf, edge); err != nil {
					t.Error(err)
					return
				}
				got, from := read(c[i], 100*time.Millisecond)
				if len(got) == 0 {
					continue
				}
				if from != edge || !bytes.Equal(buf, got) {
					bad.Add(1)
				} else {
					replies.Add(1)
				}
			}
		})
	}
	time.Sleep(time.Until(start.Add(time.Duration(count/2) * 20 * time.Millisecond)))
	kill()
	wg.Wait()
	stats := a.agent.Status()
	t.Logf("%d/%d matched round trips, %d wrong, %d two-way flows", replies.Load(), clients*count, bad.Load(), stats.Bidirectional)
	if bad.Load() > 0 || replies.Load() < clients*count*98/100 {
		t.Fail()
	}
	_ = a.plugin.Close()
	<-done
}
