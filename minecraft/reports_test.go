//go:build holdreports

package minecraft

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestHoldReports compares the profiles actually used by the gateway with
// Mojang's release metadata. hack/hold-packets.sh prepares the input.
func TestHoldReports(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("QUMINE_HOLD_REPORTS"))
	if err != nil {
		t.Fatal(err)
	}
	var reports []struct {
		Version                                string
		Protocol                               int32
		IDs                                    map[string]int32
		Intention, Hello, Ack, Login, Transfer []string
	}
	if err := json.Unmarshal(data, &reports); err != nil || len(reports) == 0 {
		t.Fatalf("expected nonempty Minecraft packet reports: %v", err)
	}
	for _, r := range reports {
		t.Run(r.Version, func(t *testing.T) {
			p, ok := HoldProfileFor(r.Protocol)
			if !ok {
				t.Fatalf("protocol %d has no hold profile. Verify the wire format before adding it to minecraft/hold.go", r.Protocol)
			}
			for name, want := range map[string]int32{
				"handshake/serverbound/intention":      packetHandshake,
				"status/serverbound/status_request":    packetStatusRequest,
				"status/serverbound/ping_request":      packetPing,
				"status/clientbound/status_response":   packetStatusResponse,
				"status/clientbound/pong_response":     packetPong,
				"login/serverbound/hello":              packetLoginStart,
				"login/serverbound/key":                packetEncryptionResponse,
				"login/serverbound/login_acknowledged": packetLoginAcknowledged,
				"login/clientbound/login_finished":     packetLoginFinished,
				"login/clientbound/login_disconnect":   packetLoginDisconnect,
				"configuration/clientbound/keep_alive": packetConfigKeepAlive,
				"configuration/serverbound/keep_alive": packetConfigKeepAlive,
				"configuration/clientbound/disconnect": packetConfigDisconnect,
				"configuration/clientbound/transfer":   p.Transfer,
			} {
				if got, ok := r.IDs[name]; !ok || got != want {
					t.Errorf("%s: report has %d (present %t), gateway uses %d", name, got, ok, want)
				}
			}
			check := func(packet string, got []string, want ...string) {
				t.Helper()
				if !slices.Equal(got, want) {
					t.Errorf("%s: report has %v, gateway expects %v", packet, got, want)
				}
			}
			check("Intention", r.Intention, "protocolVersion:int", "hostName:String", "port:int", "intention:ClientIntent")
			check("Login Start", r.Hello, "name:String", "profileId:UUID")
			check("Login Acknowledged", r.Ack)
			login := []string{"gameProfile:GameProfile"}
			if p.LoginStrict {
				login = append(login, "strictErrorHandling:boolean")
			}
			if p.LoginSessionID {
				login = append(login, "sessionId:UUID")
			}
			if p.LoginOptions {
				login = append(login, "options:byte")
			}
			check("Login Success", r.Login, login...)
			transfer := []string{"host:String", "port:int"}
			if p.TransferProperties {
				transfer = append(transfer, "properties:Map")
			}
			check("Transfer", r.Transfer, transfer...)
		})
	}
}
