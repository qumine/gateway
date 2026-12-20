// Package nethernet holds the pure parts of the gateway's Bedrock edge.
// Bedrock clients (26.60 and later) join over NetherNet: an HTTP signaling
// exchange (GET /v1/join for the status, POST /v1/join/{networkID} with an
// SDP offer, answered with an SDP answer), then WebRTC over UDP (ICE, STUN,
// DTLS, SCTP).
//
// The gateway relays the media without taking part in WebRTC. It removes the
// ICE candidates from the client's offer, so the backend learns only the
// relay's address (as a peer-reflexive candidate), and replaces the
// candidates in the backend's answer with its own addresses, so the client
// sends its media to the relay. The relay then binds a client to a backend by
// the USERNAME of the client's first STUN Binding Request, which starts with
// the ICE username fragment of the answer.
//
// Nothing here parses or trusts more than that: login data, DTLS and SCTP
// stay end to end between the client and the backend.
package nethernet

// Status is the JSON body of GET /v1/join: the server card a Bedrock client
// shows in its server list.
type Status struct {
	// Name is the MOTD.
	Name string `json:"name"`
	// Level is the world name. Clients don't show it.
	Level string `json:"level"`
	// Protocol is the Bedrock protocol version of the server.
	Protocol int `json:"protocol"`
	// Version is the game version of the server, such as "26.60".
	Version string `json:"version"`
	// Players is the number of players online.
	Players int `json:"players"`
	// MaxPlayers is the number of player slots.
	MaxPlayers int `json:"maxPlayers"`
	// GameType is the world's game mode: 0 survival, 1 creative, 2
	// adventure.
	GameType int `json:"gameType"`
}
