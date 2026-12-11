package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/greezyBob/worldsweep/internal/api"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"github.com/greezyBob/worldsweep/internal/webhook"
	"github.com/greezyBob/worldsweep/internal/worker"
)

func main() {
	cpu := flag.Bool("cpu", false, "run one lightweight CPU classifier slot alongside the API")
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	image := flag.String("worker-image", "", "process one queued run using this immutable local image ID, then exit")
	clusterImage := flag.String("cluster-image", "", "reconcile Kubernetes Jobs using this registry image pinned by digest")
	kubeContext := flag.String("kube-context", "", "kubeconfig context for the cluster worker (required with -cluster-image)")
	kubeNamespace := flag.String("kube-namespace", "worldsweep", "namespace for cluster Jobs")
	kueueQueue := flag.String("kueue-queue", "gpu", "Kueue LocalQueue for cluster Jobs")
	watch := flag.Bool("watch", false, "keep the worker running to pick up new submissions")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := experiment.LoadRegistry(os.Getenv("WORLDSWEEP_REGISTRY")); err != nil {
		logger.Error("registry", "error", err)
		os.Exit(2)
	}
	if *cpu && (*image != "" || *clusterImage != "" || os.Getenv("WORLDSWEEP_DATABASE_URL") == "") {
		logger.Error("-cpu requires API mode with WORLDSWEEP_DATABASE_URL")
		os.Exit(2)
	}
	if (*watch && *image == "" && *clusterImage == "") || (*image != "" && *clusterImage != "") {
		logger.Error("select exactly one of -worker-image or -cluster-image when running a worker")
		os.Exit(2)
	}
	shutdownTelemetry, err := startTelemetry(context.Background())
	if err != nil {
		logger.Error("telemetry setup failed", "error", err)
		os.Exit(1)
	}
	var serveErr error
	if *image != "" || *clusterImage != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		databaseURL := os.Getenv("WORLDSWEEP_DATABASE_URL")
		if *clusterImage != "" {
			target := runstore.ClusterTarget{Context: *kubeContext, Namespace: *kubeNamespace, Queue: *kueueQueue}
			serveErr = worker.RunKubernetes(ctx, logger, target, databaseURL, *clusterImage, *watch)
		} else {
			serveErr = worker.RunDocker(ctx, logger, databaseURL, *image, *watch)
		}
		stop()
	} else {
		serveErr = serve(*addr, logger, *cpu)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	telemetryErr := shutdownTelemetry(shutdown)
	cancel()
	if err := errors.Join(serveErr, telemetryErr); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func serve(addr string, logger *slog.Logger, cpu bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var store *runstore.Store
	if url := os.Getenv("WORLDSWEEP_DATABASE_URL"); url != "" {
		openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		var err error
		store, err = runstore.Open(openCtx, url)
		cancel()
		if err != nil {
			return err
		}
		defer store.Close()
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if cpu {
		work, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); worker.RunCPU(work, store) }()
		defer func() { cancel(); <-done }()
	}
	if endpoint := os.Getenv("WORLDSWEEP_WEBHOOK_URL"); endpoint != "" {
		dispatcher, err := webhook.New(store, endpoint)
		if err != nil {
			return err
		}
		dispatchCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); dispatcher.Run(dispatchCtx, logger) }()
		defer func() { cancel(); <-done }()
	}
	server := &http.Server{
		Handler:           api.WithRuns(store),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- server.Serve(listener)
	}()
	logger.Info("API listening", "address", listener.Addr().String())

	select {
	case err := <-serverErr:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return err
		}
		err := <-serverErr
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
