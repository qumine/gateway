package dataplane

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

// Connection results.
const (
	resultProxied     = "proxied"
	resultUnavailable = "unavailable"
	resultClosed      = "closed"
	resultNoRoute     = "no_route"
	resultMalformed   = "malformed"
	resultLegacy      = "legacy_answered"
)

// Hold outcomes.
const (
	holdTransferred = "transferred"
	holdTimedOut    = "timed_out"
	holdReleased    = "released" // the route stopped asking for holds
	holdShutdown    = "shutdown"
	holdClientLeft  = "client_left"
	holdRefused     = "refused" // over the limit of held clients
	holdMalformed   = "malformed"
)

// Bind the finite label sets once. This exposes zeroes before the first
// event and keeps CounterVec label validation and locks off the packet path.
func counters(name, help, label string, values ...string) map[string]prometheus.Counter {
	vec := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "qumine_gateway_" + name, Help: help}, []string{label})
	out := make(map[string]prometheus.Counter, len(values))
	for _, value := range values {
		out[value] = vec.WithLabelValues(value)
	}
	metrics.Registry.MustRegister(vec)
	return out
}

var (
	connections = counters("connections_total", "Java connections by routing result, including status pings.", "result",
		resultProxied, resultUnavailable, resultClosed, resultNoRoute, resultMalformed, resultLegacy, "refused")
	refusals = counters("java_admission_refusals_total", "Java admission refusals by capacity limit.", "limit", "pending", "held", "held_ip", "held_route")
	holds    = counters("holds_total", "Java hold outcomes, including refused attempts.", "outcome",
		holdTransferred, holdTimedOut, holdReleased, holdShutdown, holdClientLeft, holdRefused, holdMalformed)
	wakes = counters("wake_requests_total", "Wake requests before per-route coalescing, not server starts.", "trigger",
		"java_login", "bedrock_join", "bedrock_discovery")
	bedrockJoins = counters("bedrock_joins_total", "Matched Bedrock join attempts by final outcome. Successful signaling waits for UDP binding.", "result",
		"bound", "expired", "stopped", "limited", "unavailable", "rejected", "malformed", "error")
	voicePackets = counters("voice_packets_total", "Simple Voice Chat datagrams by forwarding outcome.", "result",
		"malformed", "unknown", "ambiguous", "unavailable", "limited", "forwarded", "error",
		"reply", "reply_dropped", "reply_limited", "reply_error")
	voiceFailures = counters("voice_subscription_failures_total", "Voice bridge subscription failures, excluding intentional shutdown.", "stage",
		"connect", "media", "read", "protocol", "limit")
	openConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "qumine_gateway_proxied_connections",
		Help: "Java connections and Bedrock media sessions currently forwarded to backends.",
	})
	countedConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "qumine_gateway_counted_connections",
		Help: "Java and Bedrock connections currently counted as player activity.",
	})
	heldConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "qumine_gateway_held_connections",
		Help: "Joining players currently held while their Java backend becomes available.",
	})
	holdDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "qumine_gateway_hold_duration_seconds",
		Help:    "Time spent in admitted Java holds, including login.",
		Buckets: []float64{1, 2.5, 5, 10, 20, 30, 60, 90, 120, 180, 300, 600},
	})
	bedrockPending = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "qumine_gateway_bedrock_pending_joins",
		Help: "Bedrock joins awaiting their first UDP binding request.",
	})
	bedrockSessions = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "qumine_gateway_bedrock_sessions",
		Help: "Active Bedrock UDP relay sessions, including draining sessions.",
	})
)

func init() {
	metrics.Registry.MustRegister(openConnections, countedConnections, heldConnections, holdDuration, bedrockPending, bedrockSessions)
}
