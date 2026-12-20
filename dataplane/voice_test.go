package dataplane

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestVoiceFraming(t *testing.T) {
	for _, size := range []int{1, 127, 128, 1024, maxVoicePacket - 19} {
		data := append([]byte{0xff}, make([]byte, 16)...)
		data = binary.AppendUvarint(data, uint64(size))
		data = append(data, bytes.Repeat([]byte{42}, size)...)
		if !voiceFrame(data) || voiceFrame(data[:len(data)-1]) || voiceFrame(append(data, 0)) {
			t.Fatal(size)
		}
		data[0] = 0
		if voiceFrame(data) {
			t.Fatal("wrong protocol")
		}
	}
}

func TestVoiceClaimCollision(t *testing.T) {
	v := newVoiceRelay(t.Context(), nil, nil, 24454)
	a, b, c := new(voicePeer), new(voicePeer), new(voicePeer)
	id := voiceID{1}
	ids := map[voiceID]struct{}{id: {}}
	v.replace(a, ids)
	v.replace(a, ids) // heartbeat
	v.replace(b, ids)
	v.replace(c, ids)
	v.replace(b, nil)
	if v.owners[id].sole != nil || v.registrations != 2 {
		t.Fatal("two remaining claimants must still block forwarding")
	}
	v.replace(a, nil)
	if v.owners[id].sole != c {
		t.Fatal("remaining registration lost after collision")
	}
	v.replace(c, nil)
	if len(v.owners) != 0 || v.registrations != 0 {
		t.Fatal("disconnected peer retained a registration")
	}
}
