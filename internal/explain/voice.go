package explain

const voiceCaveat = "Hostname predicts listener attachment only. Voice UDP uses registrations. Live subscriptions, registrations and audio delivery are unknown. Voice never wakes or holds."

type voicePrediction struct {
	BridgePairs  int    `json:"readyBridgePairs"`
	JavaPort     int32  `json:"javaPort"`
	JavaResolved bool   `json:"javaResolved"`
	JavaMessage  string `json:"javaMessage,omitempty"`
	JavaReady    int    `json:"javaReadyEndpoints"`
}
