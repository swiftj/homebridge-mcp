// Package auth holds the scopes MCP sessions are granted and the bearer
// tokens that grant them.
package auth

import "fmt"

// Scope is what a session may do. Each scope includes the ones before it:
// read < control < admin. The zero value is not a valid scope.
type Scope int

// The scopes, least to most.
const (
	ScopeRead Scope = iota + 1
	ScopeControl
	ScopeAdmin
)

// ParseScope parses "read", "control" or "admin".
func ParseScope(s string) (Scope, error) {
	switch s {
	case "read":
		return ScopeRead, nil
	case "control":
		return ScopeControl, nil
	case "admin":
		return ScopeAdmin, nil
	}
	return 0, fmt.Errorf("unknown scope %q: use read, control or admin", s)
}

func (s Scope) String() string {
	switch s {
	case ScopeRead:
		return "read"
	case ScopeControl:
		return "control"
	case ScopeAdmin:
		return "admin"
	}
	return fmt.Sprintf("Scope(%d)", int(s))
}

// Valid reports whether s is one of the defined scopes.
func (s Scope) Valid() bool { return s >= ScopeRead && s <= ScopeAdmin }

// Allows reports whether a session granted s may use something that needs
// need. An invalid scope allows nothing.
func (s Scope) Allows(need Scope) bool { return s.Valid() && need.Valid() && s >= need }

// Principal is who a session acts for: a token's name over HTTP, "stdio" for
// the stdio transport. Name appears in the audit log; it is never the token.
type Principal struct {
	Name  string
	Scope Scope
}

// Authenticator checks a presented bearer token.
type Authenticator interface {
	// Authenticate returns the principal the token belongs to. It must take
	// the same time whichever token, if any, matches.
	Authenticate(token string) (Principal, bool)
}

// NewStatic returns an Authenticator that accepts one token as the principal
// name with scope. It backs HOMEBRIDGE_MCP_TOKEN.
//
// Only the SHA-256 of token is kept. An empty token, given here or presented
// later, matches nothing, so callers should refuse an empty token before
// calling NewStatic rather than rely on it failing.
func NewStatic(name string, scope Scope, token string) Authenticator {
	return newStatic(name, scope, token)
}
