package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
)

func TestGetMCPServerInfo(t *testing.T) {
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()

	ss, err := New("1.2.3", nil, adminOptions).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "get_mcp_server_info" {
		t.Fatalf("tools = %+v, want only get_mcp_server_info", tools.Tools)
	}
	if a := tools.Tools[0].Annotations; a == nil || !a.ReadOnlyHint {
		t.Errorf("get_mcp_server_info must be annotated read-only, got %+v", a)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_mcp_server_info"})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool returned an error: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var got Info
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("structured content %s: %v", raw, err)
	}
	want := Info{Name: Name, Version: "1.2.3", GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if got != want {
		t.Errorf("info = %+v, want %+v", got, want)
	}
}

// tokenAuth accepts one token as an admin principal named "test".
type tokenAuth string

func (a tokenAuth) Authenticate(token string) (auth.Principal, bool) {
	if token == "" || token != string(a) {
		return auth.Principal{}, false
	}
	return auth.Principal{Name: "test", Scope: auth.ScopeAdmin}, true
}

func newTestServer(p auth.Principal) *mcp.Server {
	return New("test", nil, Options{Principal: p})
}

func TestHTTPRequiresConfig(t *testing.T) {
	if _, err := NewHTTPHandler(HTTPConfig{NewServer: newTestServer}); err == nil {
		t.Fatal("NewHTTPHandler accepted a config without an Authenticator")
	}
}

func TestHTTPAuth(t *testing.T) {
	h, err := NewHTTPHandler(HTTPConfig{Authenticator: tokenAuth("s3cret"), NewServer: newTestServer})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`

	tests := []struct {
		name, auth, origin string
		want               int
	}{
		{"no header", "", "", http.StatusUnauthorized},
		{"wrong token", "Bearer nope", "", http.StatusUnauthorized},
		{"wrong scheme", "Basic s3cret", "", http.StatusUnauthorized},
		{"token only", "s3cret", "", http.StatusUnauthorized},
		{"correct token", "Bearer s3cret", "", http.StatusOK},
		{"cross-origin browser request", "Bearer s3cret", "https://evil.example", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+Path, strings.NewReader(initialize))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}
