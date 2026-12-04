package mcpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Path is where the Streamable HTTP endpoint is served.
const Path = "/mcp"

// sessionIdleTimeout closes HTTP sessions that receive no requests for this long.
const sessionIdleTimeout = 30 * time.Minute

// NewHTTPHandler serves s over Streamable HTTP at [Path]. Every request must
// carry "Authorization: Bearer <token>". An empty token is an error: the
// endpoint is never served unauthenticated.
func NewHTTPHandler(s *mcp.Server, token string) (http.Handler, error) {
	if token == "" {
		return nil, errors.New("mcpserver: a bearer token is required for HTTP")
	}
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{SessionTimeout: sessionIdleTimeout},
	)
	// Refuse cross-origin browser requests; requests without an Origin header
	// (every non-browser MCP client) pass through.
	protected := http.NewCrossOriginProtection().Handler(streamable)

	mux := http.NewServeMux()
	mux.Handle(Path, requireBearer(token, protected))
	return mux, nil
}

// requireBearer rejects requests whose bearer token is not token. Both sides
// are hashed first so the comparison takes the same time whatever the length
// of the presented token.
func requireBearer(token string, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, presented, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		got := sha256.Sum256([]byte(presented))
		if !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="homebridge-mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
