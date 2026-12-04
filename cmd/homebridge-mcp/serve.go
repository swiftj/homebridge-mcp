package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/aptpkg"
	"github.com/swiftj/homebridge-mcp/internal/audit"
	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/hostnpm"
	"github.com/swiftj/homebridge-mcp/internal/hostops"
	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/mcpserver"
	"github.com/swiftj/homebridge-mcp/internal/nodedist"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/npm"
	"github.com/swiftj/homebridge-mcp/internal/promtext"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
	"github.com/swiftj/homebridge-mcp/internal/scenes"
	"github.com/swiftj/homebridge-mcp/internal/uitoken"
	"github.com/swiftj/homebridge-mcp/internal/watchdog"
)

// serve runs the MCP server until SIGINT or SIGTERM.
func serve(s *settings, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// stdout carries the protocol in stdio mode, so logs always go to stderr.
	log := slog.New(slog.NewTextHandler(stderr, nil))

	ui, err := newHomebridgeClient(s)
	if err != nil {
		return err
	}
	if warning := ui.TransportWarning(); warning != "" {
		log.Warn(warning)
	}

	auditLog, err := audit.Open(audit.Config{Path: filepath.Join(s.dataDir, audit.FileName)})
	if err != nil {
		return fmt.Errorf("audit log: %w (set -data-dir to a directory this user can write)", err)
	}
	defer func() { _ = auditLog.Close() }()

	history, err := changes.Open(filepath.Join(s.dataDir, "changes"), changes.Options{})
	if err != nil {
		return fmt.Errorf("change history: %w (set -data-dir to a directory this user can write)", err)
	}
	sceneStore, err := scenes.Open(filepath.Join(s.dataDir, "scenes.json"))
	if err != nil {
		return fmt.Errorf("scenes: %w (fix or move the file, or set -data-dir to a directory this user can write)", err)
	}
	jobRunner, err := jobs.Open(filepath.Join(s.dataDir, "jobs"), jobs.Options{})
	if err != nil {
		return fmt.Errorf("jobs: %w (set -data-dir to a directory this user can write)", err)
	}
	// A running job is cut off at exit and marked failed; give one that is
	// finishing a moment to record its end.
	defer jobRunner.Close(5 * time.Second)
	var fallback mcpserver.PluginFallback
	if len(s.helper) > 0 {
		fallback = &hostnpm.Fallback{Helper: s.helper}
	}
	// Host operations change the Homebridge on this machine, so they are
	// only offered when the Homebridge UI is on this machine too.
	var hostOps mcpserver.HostOps
	if len(s.helper) > 0 && uiIsLocal(s.uiURL) {
		hostOps = &hostops.Ops{Helper: s.helper}
	}
	reserved := reservedPorts(s)
	notifications, err := notify.Open(filepath.Join(s.dataDir, "notifications.json"))
	if err != nil {
		return fmt.Errorf("notifications: %w (fix or move the file, or set -data-dir to a directory this user can write)", err)
	}
	sender := &notify.Sender{}
	counters := &promtext.Counters{}

	var (
		live        *mcpserver.LiveHub
		historyData recorder.Scanner
		alerts      mcpserver.AlertSource
	)
	if s.recorder {
		live = mcpserver.NewLiveHub(log)
		store, stopRecorder, err := startRecorder(ctx, s, ui, live, counters, log)
		if err != nil {
			return err
		}
		// Let the recorder write its stop record before the process exits.
		defer stopRecorder()
		historyData = store

		// The watchdog reads the recorder's history, so it runs with it.
		dog, err := watchdog.New(watchdog.Config{
			History:   store,
			Rules:     notifications.Rules,
			Jobs:      jobRunner,
			Requested: mcpserver.RequestedRestarts(history),
			Notify:    mcpserver.AlertNotifier(notifications, sender),
			StatePath: filepath.Join(s.dataDir, "alerts.json"),
			OnChange:  live.NotifyAlerts,
			Logger:    log.With("component", "watchdog"),
		})
		if err != nil {
			return fmt.Errorf("watchdog: %w (fix or move alerts.json, or set -data-dir to a directory this user can write)", err)
		}
		go func() {
			if err := dog.Run(ctx); err != nil {
				log.Error("watchdog stopped", "err", err)
			}
		}()
		alerts = dog
	}
	exposure := mcpserver.Exposure{
		HTTP: s.http, Host: s.host, TLS: s.tlsCert != "",
		DataDir: s.dataDir, TokensFile: s.tokensFile,
	}

	options := func(p auth.Principal) mcpserver.Options {
		return mcpserver.Options{
			Principal:      p,
			ReadOnly:       s.readOnly,
			AllowSecrets:   s.allowSecrets,
			Elicitation:    s.elicitation,
			Audit:          auditLog,
			Logger:         log,
			Changes:        history,
			ReservedPorts:  reserved,
			History:        historyData,
			HistoryDays:    s.historyDays,
			Live:           live,
			Scenes:         sceneStore,
			Jobs:           jobRunner,
			NPM:            &npm.Client{},
			PluginFallback: fallback,
			Node:           &nodedist.Client{},
			Apt:            &aptpkg.Client{},
			Host:           hostOps,
			Notifications:  notifications,
			Sender:         sender,
			Alerts:         alerts,
			Exposure:       exposure,
			Metrics:        counters,
		}
	}

	if !s.http {
		// The client that starts the process is trusted with every scope;
		// -read-only still caps it.
		server := mcpserver.New(version, ui, options(auth.Principal{Name: "stdio", Scope: auth.ScopeAdmin}))
		err := server.Run(ctx, &mcp.StdioTransport{})
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	authenticator, err := httpAuthenticator(s)
	if err != nil {
		return err
	}
	var metrics http.Handler
	if s.metrics {
		metrics = mcpserver.MetricsHandler(mcpserver.MetricsSource{
			HB: ui, History: historyData, Jobs: jobRunner, Alerts: alerts, Counters: counters, Logger: log,
			Requested: mcpserver.RequestedRestarts(history), HistoryDays: s.historyDays,
		})
	}
	handler, err := mcpserver.NewHTTPHandler(mcpserver.HTTPConfig{
		Authenticator:  authenticator,
		NewServer:      func(p auth.Principal) *mcp.Server { return mcpserver.New(version, ui, options(p)) },
		AllowedOrigins: s.allowedOrigins,
		Logger:         log,
		Metrics:        metrics,
		MetricsPublic:  s.metricsPublic,
	})
	if err != nil {
		return err
	}
	return listen(ctx, s, handler, log)
}

// httpAuthenticator combines HOMEBRIDGE_MCP_TOKEN with the tokens file. HTTP
// mode refuses to start without at least one token.
func httpAuthenticator(s *settings) (auth.Authenticator, error) {
	store, err := auth.OpenStore(s.tokensFile)
	if err != nil {
		return nil, fmt.Errorf("tokens file: %w", err)
	}
	var as []auth.Authenticator
	if s.token != "" {
		as = append(as, auth.NewStatic("default", auth.ScopeAdmin, s.token))
	}
	as = append(as, store)
	if s.token == "" && len(store.List()) == 0 {
		return nil, fmt.Errorf("-http needs a token: set %s, or add one with: homebridge-mcp token add <name> <scope>", envToken)
	}
	return auth.Multi(as...), nil
}

// listen serves handler until ctx ends.
func listen(ctx context.Context, s *settings, handler http.Handler, log *slog.Logger) error {
	tls := s.tlsCert != ""
	if !tls && !isLoopbackHost(s.host) {
		log.Warn("listening on a non-loopback address without TLS: tokens cross the network in clear text; set -tls-cert and -tls-key", "host", s.host)
	}
	srv := &http.Server{
		Addr:              net.JoinHostPort(s.host, strconv.Itoa(s.port)),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	scheme := "http"
	if tls {
		scheme = "https"
	}
	errc := make(chan error, 1)
	go func() {
		if tls {
			errc <- srv.ListenAndServeTLS(s.tlsCert, s.tlsKey)
		} else {
			errc <- srv.ListenAndServe()
		}
	}()
	log.Info("listening", "url", scheme+"://"+srv.Addr+mcpserver.Path, "version", version, "readOnly", s.readOnly)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// ctx is already cancelled here; shutdown gets its own deadline.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Open MCP streams do not end on their own; close them.
		return srv.Close()
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// newHomebridgeClient configures the Homebridge UI client for -ui-auth.
func newHomebridgeClient(s *settings) (*hbui.Client, error) {
	cfg := hbui.Config{URL: s.uiURL, Timeout: s.uiTimeout}
	switch s.uiAuth {
	case uiAuthPassword:
		if s.uiUsername == "" || s.uiPassword == "" {
			return nil, fmt.Errorf("set %s and %s (or -ui-password-file) to reach the Homebridge UI at %s, or use -ui-auth helper",
				envUIUsername, envUIPassword, s.uiURL)
		}
		cfg.Username, cfg.Password = s.uiUsername, s.uiPassword
	case uiAuthSecretsFile:
		src, err := uitoken.NewSecretsFileSource(s.uiSecretsFile, uitoken.DefaultService, true)
		if err != nil {
			return nil, err
		}
		cfg.TokenSource = src
	case uiAuthHelper:
		src, err := uitoken.NewHelperSource(nil, helperMintArgv(s))
		if err != nil {
			return nil, err
		}
		cfg.TokenSource = src
	}
	c, err := hbui.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("homebridge UI client: %w", err)
	}
	return c, nil
}

// helperMintArgv is the command that asks the helper for a Homebridge UI
// token. The storage directory is passed only when -ui-secrets-file was set;
// the helper checks it against the layouts it knows.
func helperMintArgv(s *settings) []string {
	argv := append([]string{}, s.helper...)
	argv = append(argv, opMintUIToken)
	if s.uiSecretsGiven {
		argv = append(argv, filepath.Dir(s.uiSecretsFile))
	}
	return argv
}

// uiIsLocal reports whether the Homebridge UI URL points at this machine.
func uiIsLocal(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// reservedPorts are the ports config validation keeps bridges off: the
// Homebridge UI's port and, in HTTP mode, this server's.
func reservedPorts(s *settings) []int {
	var out []int
	if u, err := url.Parse(s.uiURL); err == nil {
		port := u.Port()
		if port == "" && u.Scheme == "https" {
			port = "443"
		} else if port == "" {
			port = "80"
		}
		if n, err := strconv.Atoi(port); err == nil {
			out = append(out, n)
		}
	}
	if s.http {
		out = append(out, s.port)
	}
	return out
}
