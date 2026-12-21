package routing

import (
	"testing"

	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	api "github.com/qumine/gateway/api/gateway/v1alpha1"
)

func TestVoiceUsesOnlyTheSelectedListener(t *testing.T) {
	r := route("t1", "srv", 0, []gwapiv1.ParentReference{parent("gw", "java")}, "world.example")
	// Reuse the paired TCP/UDP service fixture. The voice bridge need
	// not use the same port numbers as the public listener.
	r.Spec.VoiceChatPort = 19132
	in := bedrockInput(r)
	in.Gateways[0].Spec.Listeners = append(in.Gateways[0].Spec.Listeners, listener("voice", 24454, withProtocol(api.ListenerProtocolVoice)))
	k := key("t1", "srv")
	if b := Build(bedrockOpts, in).Bindings[k]; b == nil || len(b.VoiceListeners) != 0 {
		t.Fatal("unrequested voice listener")
	}
	in.Routes[0].Spec.ParentRefs = append(in.Routes[0].Spec.ParentRefs, parent("gw", "voice"))
	s := Build(bedrockOpts, in)
	if parents := s.Routes[k].Parents; len(parents[0].Backends) != 1 || !parents[0].Backends["JavaBackendAvailable"].Status || len(parents[1].Backends) != 1 || !parents[1].Backends["VoiceBackendAvailable"].Status {
		t.Fatalf("availability leaked across listeners: %+v", parents)
	}
	b := s.Bindings[k]
	if b == nil || b.Voice == nil || len(b.VoiceListeners) != 1 || b.VoiceListeners[0] != 24454 || len(b.Voice.Media) != 1 || b.Voice.Media[0].Port() != 19133 || b.Bedrock != nil {
		t.Fatalf("voice binding: %+v", b)
	}
	in.Routes[0].Spec.VoiceChatPort = 0
	s = Build(bedrockOpts, in)
	if s.Routes[k].Parents[1].Accepted.Status || s.Bindings[k].Voice != nil || s.Lookup(25565, "world.example") == nil {
		t.Fatal("removing voice must preserve Java")
	}
}
