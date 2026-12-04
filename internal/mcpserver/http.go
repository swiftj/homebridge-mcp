package mcpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
)

// Path is where the Streamable HTTP endpoint is served.
const Path = "/mcp"

// Defaults for HTTPConfig.
const (
	DefaultMaxSessions = 32
	DefaultIdleTimeout = 30 * time.Minute
)

// HTTPConfig configures the Streamable HTTP endpoint.
type HTTPConfig struct {
	// Authenticator checks bearer tokens. Required.
	Authenticator auth.Authenticator
	// NewServer builds the MCP server for a new session opened by p.
	// Required.
	NewServer func(p auth.Principal) *mcp.Server
	// AllowedOrigins are browser origins allowed besides loopback and the
	// server's own addresses, e.g. "https://dash.example.com".
	AllowedOrigins []string
	// MaxSessions caps concurrent sessions. Zero means DefaultMaxSessions.
	MaxSessions int
	// IdleTimeout closes sessions without requests for this long. Zero
	// means DefaultIdleTimeout.
	IdleTimeout time.Duration
	// Logger receives security events (refused origins, throttled
	// addresses). Nil discards them.
	Logger *slog.Logger
}

type principalKey struct{}

// principalFrom returns the principal the request authenticated as.
func principalFrom(ctx context.Context) (auth.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(auth.Principal)
	return p, ok
}

// NewHTTPHandler serves MCP over Streamable HTTP at [Path]. Every request
// must carry "Authorization: Bearer <token>"; each new session gets its own
// server built for the token's principal.
func NewHTTPHandler(cfg HTTPConfig) (http.Handler, error) {
	if cfg.Authenticator == nil || cfg.NewServer == nil {
		return nil, errors.New("mcpserver: HTTPConfig needs an Authenticator and NewServer")
	}
	idle := cfg.IdleTimeout
	if idle == 0 {
		idle = DefaultIdleTimeout
	}
	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, ok := principalFrom(r.Context())
		if !ok {
			return nil
		}
		return cfg.NewServer(p)
	}, &mcp.StreamableHTTPOptions{SessionTimeout: idle})
	protected := http.NewCrossOriginProtection().Handler(streamable)

	mux := http.NewServeMux()
	mux.Handle(Path, requireBearer(cfg.Authenticator, protected))
	return mux, nil
}

// requireBearer rejects requests without a valid bearer token and stores the
// principal in the request context.
func requireBearer(a auth.Authenticator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, presented, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		var p auth.Principal
		if ok && strings.EqualFold(scheme, "Bearer") {
			p, ok = a.Authenticate(strings.TrimSpace(presented))
		} else {
			ok = false
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="homebridge-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}
