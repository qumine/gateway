// Command gateway routes Minecraft: Java Edition connections to backend
// Services by the hostname in the client's handshake, and Bedrock Edition
// joins by the hostname of their signaling request, based on
// gateway.qumine.io MinecraftRoutes attached to Gateway API Gateways.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	_ "sigs.k8s.io/controller-runtime/pkg/controller/priorityqueue" // Install the workqueue metrics provider for the status queue.
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway"
	"github.com/qumine/gateway/explain"
)

// version is the release, set at build time with -ldflags "-X main.version=...".
var version string

func main() { os.Exit(run()) }

// buildVersion is version, or else the main module's version and the VCS
// revision from the build information.
func buildVersion() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return info.Main.Version + " (" + s.Value + ")"
		}
	}
	return info.Main.Version
}

func run() int {
	if len(os.Args) > 1 && os.Args[1] == "explain" {
		return explain.Run("gateway explain", os.Args[2:])
	}
	o, logs, printVersion, err := parseFlags(os.Args[1:], os.Getenv)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if printVersion {
		fmt.Println(buildVersion())
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second signal ends the process at once.
	context.AfterFunc(ctx, stop)

	log := slog.New(logs.handler(os.Stderr)).With("gateway", o.Gateway, "replica", o.Identity)
	slog.SetDefault(log)
	kube := slog.New(logs.kubernetesHandler(os.Stderr)).With("gateway", o.Gateway, "replica", o.Identity)
	kubeLog := logr.FromSlogHandler(kube.Handler())
	ctrllog.SetLogger(kubeLog)
	klog.SetLoggerWithOptions(kubeLog.WithName("klog"), klog.ContextualLogger(true))
	// The manager's all-runtime collector includes hundreds of series
	// unrelated to the gateway. Keep the standard Go and process sets.
	ctrlmetrics.Registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	setup := log.With("logger", "setup")
	cfg, err := config.GetConfig()
	if err != nil {
		setup.Error("unable to get kubeconfig", "err", err)
		return 1
	}
	g, err := gateway.New(cfg, o, log)
	if err != nil {
		setup.Error("setting up the gateway", "err", err)
		return 1
	}
	setup.Info("starting gateway", "version", buildVersion(), "controllerName", gatewayv1alpha1.ControllerName)
	if err := g.Run(ctx); err != nil {
		setup.Error("running the gateway", "err", err)
		return 1
	}
	return 0
}
