// Command homebridge-mcp is an MCP server for administering Homebridge.
//
// With no flags it speaks MCP over stdio. With -http it serves Streamable HTTP
// at /mcp, authenticated by the bearer token in HOMEBRIDGE_MCP_TOKEN.
//
// It reaches the Homebridge UI at HOMEBRIDGE_URL (default
// http://127.0.0.1:8581) with HOMEBRIDGE_TOKEN, or with HOMEBRIDGE_USERNAME
// and HOMEBRIDGE_PASSWORD.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/mcpserver"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	tokenEnv          = "HOMEBRIDGE_MCP_TOKEN"
	defaultUIURL      = "http://127.0.0.1:8581"
	homebridgeURLEnv  = "HOMEBRIDGE_URL"
	homebridgeAuthEnv = "HOMEBRIDGE_TOKEN"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "homebridge-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	useHTTP := flag.Bool("http", false, "serve Streamable HTTP instead of stdio")
	host := flag.String("host", "127.0.0.1", "address to listen on with -http")
	port := flag.Int("port", 8582, "port to listen on with -http")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// stdout carries the protocol in stdio mode, so logs always go to stderr.
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ui, err := newHomebridgeClient()
	if err != nil {
		return err
	}
	if warning := ui.TransportWarning(); warning != "" {
		log.Warn(warning)
	}

	if !*useHTTP {
		server := mcpserver.New(version, ui, mcpserver.Options{Principal: auth.Principal{Name: "stdio", Scope: auth.ScopeAdmin}})
		err := server.Run(ctx, &mcp.StdioTransport{})
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	token := os.Getenv(tokenEnv)
	if token == "" {
		return fmt.Errorf("-http needs a bearer token in %s", tokenEnv)
	}
	handler, err := mcpserver.NewHTTPHandler(mcpserver.HTTPConfig{
		Authenticator: auth.NewStatic("default", auth.ScopeAdmin, token),
		NewServer: func(p auth.Principal) *mcp.Server {
			return mcpserver.New(version, ui, mcpserver.Options{Principal: p})
		},
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              net.JoinHostPort(*host, strconv.Itoa(*port)),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "url", "http://"+srv.Addr+mcpserver.Path, "version", version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Open MCP streams do not end on their own; close them.
		return srv.Close()
	}
	return nil
}

// newHomebridgeClient configures the Homebridge UI client from the environment.
func newHomebridgeClient() (*hbui.Client, error) {
	url := os.Getenv(homebridgeURLEnv)
	if url == "" {
		url = defaultUIURL
	}
	cfg := hbui.Config{
		URL:      url,
		Token:    os.Getenv(homebridgeAuthEnv),
		Username: os.Getenv("HOMEBRIDGE_USERNAME"),
		Password: os.Getenv("HOMEBRIDGE_PASSWORD"),
	}
	if cfg.Token == "" && (cfg.Username == "" || cfg.Password == "") {
		return nil, fmt.Errorf("set %s, or HOMEBRIDGE_USERNAME and HOMEBRIDGE_PASSWORD, to reach the Homebridge UI at %s", homebridgeAuthEnv, url)
	}
	c, err := hbui.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("homebridge UI client: %w", err)
	}
	return c, nil
}
