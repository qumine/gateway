package status

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	pendingCount  = prometheus.NewDesc("qumine_gateway_route_ack_pending", "Current route generations awaiting replica acknowledgement on this writer.", nil, nil)
	pendingOldest = prometheus.NewDesc("qumine_gateway_route_ack_oldest_pending_seconds", "Seconds since this writer first observed the oldest pending route generation.", nil, nil)
)

// Describe implements prometheus.Collector for the per-Gateway registry.
func (w *Writer) Describe(ch chan<- *prometheus.Desc) {
	ch <- pendingCount
	ch <- pendingOldest
}

// Collect samples both gauges together, without performing a Lease read.
func (w *Writer) Collect(ch chan<- prometheus.Metric) {
	count, age := w.pendingAcks()
	ch <- prometheus.MustNewConstMetric(pendingCount, prometheus.GaugeValue, float64(count))
	ch <- prometheus.MustNewConstMetric(pendingOldest, prometheus.GaugeValue, age.Seconds())
}

func (w *Writer) pendingAcks() (int, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.queue == nil {
		return 0, 0
	}
	snap := w.Dataplane.Snapshot()
	if snap == nil {
		return 0, 0
	}
	// The informer observes even out-of-scope routes. Match the generation
	// and UID the writer would check, including while Lease reads fail.
	w.acks.mu.Lock()
	defer w.acks.mu.Unlock()
	now := time.Now()
	var count int
	var age time.Duration
	for _, r := range snap.Routes {
		if obs, ok := w.acks.gens[r.Route.UID]; ok && obs.generation == r.Generation && !obs.recorded {
			count++
			age = max(age, now.Sub(obs.at))
		}
	}
	return count, age
}
