package mcpserver

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/audit"
	"github.com/swiftj/homebridge-mcp/internal/auth"
)

// Session policy: which tools a session gets, confirmation of destructive
// tools, and the audit record of every call that can change something.

// registry is what tool registration needs to know about the session it
// builds tools for.
type registry struct {
	server *mcp.Server
	opts   Options
	// scope is the session's effective scope (see [Options.scope]).
	scope  auth.Scope
	logger *slog.Logger
	now    func() time.Time
	// tools are the tools registered in this session, for the prompts.
	tools map[string]bool
}

func newRegistry(s *mcp.Server, opts Options) *registry {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &registry{server: s, opts: opts, scope: opts.scope(), logger: logger, now: time.Now, tools: map[string]bool{}}
}

// secretsAllowed reports whether get_config may return real secret values
// in this session: only with -allow-secrets, outside read-only mode, and for
// admin sessions.
func (r *registry) secretsAllowed() bool {
	return r.opts.AllowSecrets && !r.opts.ReadOnly && r.scope.Allows(auth.ScopeAdmin)
}

// ── Confirmation ────────────────────────────────────────────────────
//
// Confirmation uses multi-round-trip input requests: the first call returns
// an input-required result holding an elicitation, the client asks the user,
// and retries the call with the answer. For clients on protocol versions
// without multi-round-trip, the SDK does the round trip itself by eliciting
// directly and calling the handler again. Either way the handler runs twice;
// only the second run acts.

// confirmInputID is the input request id of a confirmation.
const confirmInputID = "confirm"

// confirmTTL is how long a confirmation request stays answerable.
const confirmTTL = 10 * time.Minute

// notConfirmedError is returned by [registry.confirm] when the user declined
// or cancelled. [handle] turns it into a successful result whose text starts
// "Not run:", and the audit record marks the call as not confirmed.
type notConfirmedError struct {
	action  string // "declined" or "cancelled"
	message string
}

func (e *notConfirmedError) Error() string {
	return fmt.Sprintf("Not run: the user %s the confirmation (%s).", e.action, e.message)
}

// inputRequiredError carries an input-required result out of a handler;
// [handle] returns the result as is.
type inputRequiredError struct {
	result *mcp.CallToolResult
}

func (e *inputRequiredError) Error() string { return "input required" }

// confirmSchema asks for nothing besides accept, decline or cancel.
var confirmSchema = map[string]any{"type": "object", "properties": map[string]any{}}

// confirm asks the user to approve message, which must say exactly what will
// happen ("Unlock Front Door"). It returns nil when the user accepted, and
// also when confirmation is off or the client cannot elicit: such clients
// rely on their own approval of tools annotated as destructive. Otherwise it
// returns an error the handler must return unchanged: either the request for
// confirmation or the user's refusal. Dry runs must not call it.
//
// The answer is accepted only together with the request state this server
// issued for the same principal, tool and message, so an answer cannot be
// supplied up front or carried over to a different action.
func (r *registry) confirm(ctx context.Context, req *mcp.CallToolRequest, message string) error {
	if !r.opts.Elicitation || req == nil || req.Params == nil || !canElicit(req) {
		return nil
	}
	tool := req.Params.Name
	if resp, ok := req.Params.InputResponses[confirmInputID]; ok && r.validConfirmState(req.Params.RequestState, tool, message) {
		res, ok := resp.(*mcp.ElicitResult)
		if !ok {
			return fmt.Errorf("the client answered the confirmation with %T", resp)
		}
		switch res.Action {
		case "accept":
			return nil
		case "decline":
			markNotConfirmed(ctx)
			return &notConfirmedError{action: "declined", message: message}
		default:
			markNotConfirmed(ctx)
			return &notConfirmedError{action: "cancelled", message: message}
		}
	}
	return &inputRequiredError{result: &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{confirmInputID: &mcp.ElicitParams{
			Message:         "Confirm: " + message,
			RequestedSchema: confirmSchema,
		}},
		RequestState: r.confirmState(tool, message, r.now().Add(confirmTTL)),
	}}
}

// canElicit reports whether the client declared form elicitation.
func canElicit(req *mcp.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	if caps == nil || caps.Elicitation == nil {
		return false
	}
	e := caps.Elicitation
	// A client that declares neither mode supports form, for compatibility
	// with clients written before modes existed.
	return e.Form != nil || e.URL == nil
}

// stateKey signs confirmation request states. It is per process: a restart
// only means a pending confirmation is asked again.
var stateKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic("mcpserver: no randomness for the request state key: " + err.Error())
	}
	return k
})

// confirmState is "<expiry unix seconds>.<signature>", binding the expiry to
// the principal, the tool and the confirmation message.
func (r *registry) confirmState(tool, message string, expires time.Time) string {
	exp := strconv.FormatInt(expires.Unix(), 10)
	return exp + "." + r.confirmMAC(exp, tool, message)
}

func (r *registry) confirmMAC(exp, tool, message string) string {
	m := hmac.New(sha256.New, stateKey())
	for _, part := range []string{"confirm", r.opts.Principal.Name, tool, message, exp} {
		// Length-prefix each part so no two different lists sign alike.
		_, _ = fmt.Fprintf(m, "%d:%s|", len(part), part) // hash writes never fail
	}
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (r *registry) validConfirmState(state, tool, message string) bool {
	exp, mac, ok := strings.Cut(state, ".")
	if !ok {
		return false
	}
	secs, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || r.now().After(time.Unix(secs, 0)) {
		return false
	}
	return hmac.Equal([]byte(mac), []byte(r.confirmMAC(exp, tool, message)))
}

// ── Audit ───────────────────────────────────────────────────────────

// callState carries what a handler learned during one call back to the
// audit wrapper.
type callState struct {
	notConfirmed bool
}

type callStateKey struct{}

func markNotConfirmed(ctx context.Context) {
	if st, ok := ctx.Value(callStateKey{}).(*callState); ok {
		st.notConfirmed = true
	}
}

// audited wraps a tool handler so every call is recorded in the audit log,
// whatever its outcome. A failure to record is logged and never fails the
// call.
func audited[In, Out any](r *registry, tool string, h mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	if r.opts.Audit == nil {
		return h
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		st := &callState{}
		start := r.now()
		res, out, err := h(context.WithValue(ctx, callStateKey{}, st), req, in)
		if err == nil && res != nil && (res.InputRequests != nil || res.RequestState != "") {
			// Not finished: the call comes back with the client's input and
			// is recorded then.
			return res, out, err
		}

		e := audit.Entry{
			Time:         start.UTC(),
			Tool:         tool,
			Args:         callArgs(req),
			OK:           err == nil && (res == nil || !res.IsError) && !st.notConfirmed,
			NotConfirmed: st.notConfirmed,
			Principal:    r.opts.Principal.Name,
			Scope:        r.scope.String(),
		}
		switch {
		case err != nil:
			e.Error = err.Error()
		case res != nil && res.IsError:
			e.Error = resultText(res)
		}
		if req != nil && req.Session != nil {
			e.Session = req.Session.ID()
			if ci := req.ClientInfo(); ci != nil {
				e.Client = ci.Name + "/" + ci.Version
			}
		}
		if rerr := r.opts.Audit.Record(context.WithoutCancel(ctx), e); rerr != nil {
			r.logger.Error("audit log write failed", "tool", tool, "err", rerr)
		}
		return res, out, err
	}
}

// callArgs is the call's arguments as the client sent them. Arguments that
// are not a JSON object are kept under "_raw" so the record is never empty
// by accident; the audit sink redacts them either way.
func callArgs(req *mcp.CallToolRequest) map[string]any {
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal(req.Params.Arguments, &m); err != nil || m == nil {
		return map[string]any{"_raw": string(req.Params.Arguments)}
	}
	return m
}

// resultText joins a result's text content.
func resultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}
