package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"
	"tailscale.com/envknob"
	"tailscale.com/logtail"

	"github.com/jamessanford/tailmon/internal/log"
	"github.com/jamessanford/tailmon/internal/tshttp"
)

var usageMessage = `Usage:
    tailmon -state <dir> EXPORTER:PORT [EXPORTER:PORT ...]
    tailmon -state <dir> -advertise <addr>

Register exporters on a tailscale network, or advertise Prometheus HTTP SD
and serve metrics by proxying to other exporters on the tailnet.

Examples:

    tailmon -state /var/lib/tailmon node-exporter:9100 postgres-exporter:9187
    tailmon -state /var/lib/tailmon -advertise localhost:9083

Custom tailscale control servers may be set with TS_CONTROL_URL or -control-url

Flags:
`

func usage() {
	flag.CommandLine.Output().Write([]byte(usageMessage))
	flag.PrintDefaults()
	os.Exit(1)
}

type config struct {
	debug      bool
	stateDir   string
	noLogs     bool
	advertise  string
	controlURL string
	args       []string
}

func parseFlags() config {
	flagDebug := flag.Bool("debug", false, "Print debug logs")
	flagState := flag.String("state", "", "Path to store tailnet state")
	flagNoLogs := flag.Bool("no-logs-no-support", true, "Disable logtail uploading")
	flagAdvertise := flag.String("advertise", "", "Address for the connector HTTP server (e.g. localhost:9083)")
	flagControlURL := flag.String("control-url", os.Getenv("TS_CONTROL_URL"), "URL of custom tailscale control server")
	flag.Usage = usage
	flag.Parse()

	if *flagState == "" {
		flag.CommandLine.Output().Write([]byte("ERROR: Must provide -state dir\n\n"))
		flag.Usage()
	}

	return config{
		debug:      *flagDebug,
		stateDir:   *flagState,
		noLogs:     *flagNoLogs,
		advertise:  *flagAdvertise,
		controlURL: *flagControlURL,
		args:       flag.Args(),
	}
}

func waitForSignal(ctx context.Context) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-sigs:
	case <-ctx.Done():
	}
}

func NewProxyHandler(logger *zap.Logger, upstreamURL *url.URL, name string) http.Handler {
	proxy := newReverseProxy(logger, upstreamURL, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			logger.Info("accept", zap.String("path", r.URL.Path))
			proxy.ServeHTTP(w, r)
		} else {
			logger.Info("reject", zap.String("path", r.URL.Path))
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "%s\n", name)
		}
	})
}

func runConnector(ctx context.Context, logger *zap.Logger, cfg config) {
	if len(cfg.args) > 0 {
		flag.CommandLine.Output().Write([]byte("ERROR: --advertise cannot be combined with exporter arguments\n\n"))
		flag.Usage()
	}

	srv := &tshttp.Server{
		Logger:     logger,
		Name:       "tailmon-connector",
		ControlURL: cfg.controlURL,
		StateDir:   cfg.stateDir,
		Debug:      cfg.debug,
	}
	tailnet := srv.Tailnet()

	if err := srv.Serve(NewDiscoverHandler(logger, tailnet)); err != nil {
		logger.Fatal("unable to initialize tailnet", zap.Error(err))
	}
	if err := srv.WaitUntilRunning(ctx); err != nil {
		logger.Fatal("tailnet did not become ready", zap.Error(err))
	}

	s := &http.Server{
		Addr:    cfg.advertise,
		Handler: newConnectorHandler(logger, tailnet, cfg.advertise),
	}
	if stdlogger, err := zap.NewStdLogAt(logger.Named("http"), zap.ErrorLevel); err == nil {
		s.ErrorLog = stdlogger
	}
	go func() {
		if err := s.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatal("advertise server", zap.Error(err))
		}
	}()

	waitForSignal(ctx)

	sctx, scancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer scancel()
	s.Shutdown(sctx)
	srv.Shutdown()
}

func runExporters(ctx context.Context, logger *zap.Logger, cfg config) {
	var exporters []exporter
	for _, epStr := range cfg.args {
		ep, err := newExporter(epStr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", epStr, err)
			os.Exit(1)
		}
		exporters = append(exporters, ep)
	}

	if len(exporters) == 0 {
		flag.CommandLine.Output().Write([]byte("ERROR: Must specify one or more exporters to announce.\n\n"))
		flag.Usage()
	}

	var srvs []*tshttp.Server
	for _, ep := range exporters {
		epLogger := logger.With(zap.String("name", ep.name))
		upstreamURL := &url.URL{Scheme: "http", Host: fmt.Sprintf("localhost:%d", ep.port)}
		srv := &tshttp.Server{
			Logger:     epLogger,
			Name:       ep.TailscaleNodeName(),
			ControlURL: cfg.controlURL,
			StateDir:   cfg.stateDir,
			Debug:      cfg.debug,
		}
		if err := srv.Serve(NewProxyHandler(epLogger, upstreamURL, ep.TailscaleNodeName())); err != nil {
			epLogger.Fatal("unable to initialize", zap.Error(err))
		}
		srvs = append(srvs, srv)
	}

	waitForSignal(ctx)

	var wg sync.WaitGroup
	for _, srv := range srvs {
		wg.Add(1)
		go func(srv *tshttp.Server) {
			srv.Shutdown()
			wg.Done()
		}(srv)
	}
	wg.Wait()
}

func main() {
	cfg := parseFlags()

	if cfg.noLogs {
		logtail.Disable()
		envknob.SetNoLogsNoSupport()
	}

	logger := log.MustZapLogger(cfg.debug)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if cfg.advertise != "" {
		runConnector(ctx, logger, cfg)
		return
	}

	runExporters(ctx, logger, cfg)
}
