package tshttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.uber.org/zap"
	"tailscale.com/ipn"
	"tailscale.com/tsnet"
	taillogger "tailscale.com/types/logger"
)

type Server struct {
	Logger      *zap.Logger
	Name        string
	ControlURL  string
	StateDir    string
	Debug       bool
	tailnet     *tsnet.Server
	cancel      context.CancelFunc
	srvCtx      context.Context
	srvCancel   context.CancelFunc
	initOnce    sync.Once
	running     chan struct{}
	runningOnce sync.Once
}

func sanitize(path string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == rune('-') {
			return r
		}
		return '_'
	}, path)
}

func (s *Server) init() {
	if s.Logger == nil {
		s.Logger = zap.NewNop()
	}
	if s.Name == "" {
		s.Name = "unknown"
	}
	if s.StateDir == "" {
		s.StateDir = "."
	}
	s.srvCtx, s.srvCancel = context.WithCancel(context.Background())
	s.running = make(chan struct{})
	s.Logger.Debug("tshttp init")

	var logf taillogger.Logf
	if s.Debug || s.Logger.Core().Enabled(zap.DebugLevel) {
		logf = s.Logger.Named("tsnet.Server").WithOptions(zap.AddCallerSkip(1)).Sugar().Infof
	} else {
		logf = taillogger.Discard
	}

	dir := fmt.Sprintf("%s/data-%s", s.StateDir, sanitize(s.Name))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.Logger.Fatal("unable to create state dir", zap.Error(err))
	}

	s.tailnet = &tsnet.Server{
		Dir:        dir,
		Hostname:   s.Name,
		ControlURL: s.ControlURL,
		Logf:       logf,
		UserLogf:   logf, // NOTE: UserLogf is intended to be seen by the user, but it is spammy
	}
}

func logAuthURL(logger *zap.Logger, authURL string) chan struct{} {
	stop := make(chan struct{})
	go func() {
		logger.Error("Needs authentication", zap.String("url", authURL))
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				logger.Error("Needs authentication", zap.String("url", authURL))
			case <-stop:
				return
			}
		}
	}()
	return stop
}

// authenticate watches the IPN bus and logs auth and running events.
func (s *Server) authenticate() {
	logger := s.Logger
	go func() {
		lc, err := s.tailnet.LocalClient()
		if err != nil {
			logger.Error("LocalClient", zap.Error(err))
			return
		}
		watcher, err := lc.WatchIPNBus(s.srvCtx, ipn.NotifyInitialState)
		if err != nil {
			if s.srvCtx.Err() == nil {
				logger.Error("WatchIPNBus", zap.Error(err))
			}
			return
		}
		defer watcher.Close()
		var authStop chan struct{}
		stopAuthReminder := func() {
			if authStop != nil {
				close(authStop)
				authStop = nil
			}
		}
		defer stopAuthReminder()
		for {
			n, err := watcher.Next()
			if err != nil {
				if s.srvCtx.Err() == nil {
					logger.Error("WatchIPNBus", zap.Error(err))
				}
				return
			}
			if n.BrowseToURL != nil && *n.BrowseToURL != "" {
				stopAuthReminder()
				authStop = logAuthURL(logger, *n.BrowseToURL)
			}
			if n.State != nil && *n.State == ipn.Running {
				stopAuthReminder()
				s.runningOnce.Do(func() { close(s.running) })
				ss, err := lc.StatusWithoutPeers(context.Background())
				if err == nil {
					var ips []string
					for _, ip := range ss.TailscaleIPs {
						ips = append(ips, ip.String())
					}
					logger.Info("tailnet running",
						zap.String("id", fmt.Sprintf("%v", ss.Self.ID)),
						zap.String("dns", ss.Self.DNSName),
						zap.Strings("ips", ips),
					)
				} else {
					logger.Info("tailnet running")
				}
			}
		}
	}()
}

// WaitUntilRunning blocks until the tailnet backend reaches the Running
// state. Returns ctx.Err() if the context is cancelled before that happens.
// authenticate() must be running to signal the transition.
func (s *Server) WaitUntilRunning(ctx context.Context) error {
	s.initOnce.Do(s.init)
	select {
	case <-s.running:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Tailnet returns the tsnet.Server which you might want access to
// before calling Serve(handler) -- for example if your http handler uses
// the tailnet client.
func (s *Server) Tailnet() *tsnet.Server {
	s.initOnce.Do(s.init)
	return s.tailnet
}

// Serve brings up the tailnet and starts serving HTTP on port 80.
// When authentication is needed to continue, a repeating log message
// will be output.  Use Shutdown when ready to stop HTTP and the tailnet.
func (s *Server) Serve(handler http.Handler) error {
	s.initOnce.Do(s.init)

	logger := s.Logger

	logger.Info("tailnet starting")

	s.authenticate()

	logger.Debug("listen", zap.Int("port", 80))

	listen, err := s.tailnet.Listen("tcp", ":80")
	if err != nil {
		return err
	}

	httpsrv := &http.Server{
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  5 * time.Second,
	}
	if stdlogger, err := zap.NewStdLogAt(logger.Named("http"), zap.ErrorLevel); err == nil {
		httpsrv.ErrorLog = stdlogger
	}
	// Connections stay open despite IdleTimeout (proxy not reusing connections), so force one per connection.
	httpsrv.SetKeepAlivesEnabled(false)

	s.cancel = func() {
		httpctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		httpsrv.Shutdown(httpctx)
		cancel()
		listen.Close()
		s.tailnet.Close()
		logger.Info("shutdown")
	}

	go func() {
		logger.Debug("serving", zap.Int("port", 80))
		err = httpsrv.Serve(listen)
		switch {
		case err == nil:
			fallthrough
		case errors.Is(err, http.ErrServerClosed):
			logger.Info("shutting down")
		default:
			logger.Error("http.Serve", zap.Error(err))
		}
	}()

	return nil
}

// Shutdown is safe to call anytime after Serve() has returned.
func (s *Server) Shutdown() {
	if s.srvCancel != nil {
		s.srvCancel()
	}
	if s.cancel != nil {
		s.cancel()
	}
}
