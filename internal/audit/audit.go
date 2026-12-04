// Package audit records every call of a tool that can change something, as
// JSON lines in the data directory.
package audit

import (
	"context"
	"time"
)

// Entry is one audit record. Callers fill it in as it happened; the sink is
// responsible for redacting Args and masking Error before anything is written,
// so a caller cannot forget to.
type Entry struct {
	Time time.Time `json:"ts"`
	Tool string    `json:"tool"`
	// Args are the call's arguments as the client sent them.
	Args map[string]any `json:"args"`
	OK   bool           `json:"ok"`
	// Error is the text of a failed call.
	Error string `json:"error,omitempty"`
	// NotConfirmed marks a call the user declined or cancelled at the
	// confirmation prompt.
	NotConfirmed bool   `json:"notConfirmed,omitempty"`
	Session      string `json:"session,omitempty"`
	// Client is the MCP client's "name/version".
	Client    string `json:"client,omitempty"`
	Principal string `json:"principal"`
	Scope     string `json:"scope"`
}

// Sink receives audit entries.
type Sink interface {
	// Record stores e. An error is reported by the caller's logs but never
	// fails the call being recorded.
	Record(ctx context.Context, e Entry) error
}
