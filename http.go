package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/qumine/gateway/dataplane"
)

type httpServer struct {
	ln  net.Listener
	srv *http.Server
}

func (l httpServer) serve(ctx context.Context) error {
	done := make(chan error, 1)
	go func() { done <- l.srv.Serve(l.ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = l.srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func (g *Gateway) listen() ([]httpServer, error) {
	healthzChecks := &healthz.Handler{Checks: map[string]healthz.Checker{"ping": healthz.Ping}}
	readyzChecks := &healthz.Handler{Checks: map[string]healthz.Checker{"serving": ready(g.dp)}}
	probes := http.NewServeMux()
	for path, h := range map[string]http.Handler{"/healthz": healthzChecks, "/readyz": readyzChecks} {
		probes.Handle(path, http.StripPrefix(path, h))
		probes.Handle(path+"/", http.StripPrefix(path, h))
	}
	metrics := http.NewServeMux()
	metrics.Handle("/metrics", g.metricsHandler())

	var out []httpServer
	for _, s := range []struct {
		name, addr string
		handler    http.Handler
	}{
		{"health probes", g.opts.ProbeAddress, probes},
		{"metrics", cmp.Or(g.opts.MetricsAddress, ":8080"), metrics},
	} {
		if s.addr == "" || s.addr == "0" {
			continue
		}
		ln, err := net.Listen("tcp", s.addr)
		if err != nil {
			for _, l := range out {
				_ = l.ln.Close()
			}
			return nil, fmt.Errorf("listening for %s: %w", s.name, err)
		}
		out = append(out, httpServer{ln: ln, srv: &http.Server{Handler: s.handler, MaxHeaderBytes: 1 << 20,
			ErrorLog:    slog.NewLogLogger(g.log.With("logger", s.name).Handler(), slog.LevelWarn),
			IdleTimeout: 90 * time.Second, ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second}})
	}
	return out, nil
}

// Keep replica state local to this HTTP endpoint. The process-wide
// registry also backs embedders that run multiple Gateway instances.
func (g *Gateway) metricsHandler() http.Handler {
	state := prometheus.NewRegistry()
	state.MustRegister(
		g.writer,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "qumine_gateway_serving",
			Help: "Whether this replica has a live serving lease (1 or 0).",
		}, func() float64 {
			if g.dp.Serving() {
				return 1
			}
			return 0
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "qumine_gateway_listener_bind_failures",
			Help: "Listener ports with a failed last bind on this replica.",
		}, func() float64 {
			var failed float64
			for _, err := range g.dp.Binds() {
				if err != nil {
					failed++
				}
			}
			return failed
		}),
	)
	return promhttp.HandlerFor(prometheus.Gatherers{ctrlmetrics.Registry, state}, promhttp.HandlerOpts{
		ErrorHandling:       promhttp.HTTPErrorOnError,
		ErrorLog:            slog.NewLogLogger(g.log.With("logger", "metrics").Handler(), slog.LevelError),
		MaxRequestsInFlight: 8,
		Timeout:             10 * time.Second,
	})
}

// ready fails while lookups do not route, from the replica's Lease deadline
// on. Failing counter writes are logged and retried, and leave it ready.
func ready(dp *dataplane.Dataplane) healthz.Checker {
	return func(*http.Request) error {
		if !dp.Serving() {
			return errors.New("not serving: the replica lease is not live")
		}
		return nil
	}
}
