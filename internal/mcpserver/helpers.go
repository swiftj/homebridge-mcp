package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/promtext"
)

// Conventions shared by every Homebridge tool: annotation presets, tool
// registration, results, errors and the untrusted-data wrapper.

// ── Annotations ─────────────────────────────────────────────────────

// hints is what a tool declares about its effects. The zero value is
// invalid: [addTool] refuses a tool that does not state its hints, so every
// tool has to pick [readOnly], [readRegistry] or [writes].
type hints struct {
	set         bool
	readOnly    bool
	destructive bool
	idempotent  bool
	openWorld   bool
}

// readOnly reads Homebridge state and changes nothing.
var readOnly = hints{set: true, readOnly: true}

// readRegistry reads from the npm registry through Homebridge.
var readRegistry = hints{set: true, readOnly: true, openWorld: true}

// writeEffect describes a tool that changes something. Every field must be
// thought about; the struct exists so call sites name them.
type writeEffect struct {
	Destructive bool
	Idempotent  bool
	OpenWorld   bool
}

// writes returns the hints of a tool that changes state.
func writes(e writeEffect) hints {
	return hints{set: true, destructive: e.Destructive, idempotent: e.Idempotent, openWorld: e.OpenWorld}
}

// annotations converts h to MCP tool annotations. Read tools leave
// destructiveHint and idempotentHint unset: they do not apply.
func (h hints) annotations() *mcp.ToolAnnotations {
	openWorld := h.openWorld
	a := &mcp.ToolAnnotations{ReadOnlyHint: h.readOnly, OpenWorldHint: &openWorld}
	if !h.readOnly {
		destructive := h.destructive
		a.DestructiveHint = &destructive
		a.IdempotentHint = h.idempotent
	}
	return a
}

// ── Registration ────────────────────────────────────────────────────

// toolSpec is everything a tool declares besides its handler.
type toolSpec struct {
	Name        string
	Title       string
	Description string
	// Hints is required.
	Hints hints
	// Scope is what a session needs to see the tool. Zero means read, which
	// only read-only tools may use: a tool that changes something must say
	// whether it needs control or admin.
	Scope auth.Scope
	// Input is the JSON Schema of the arguments. Nil means the tool takes
	// none. Extra arguments are ignored rather than refused, so a client
	// that sends an unknown optional argument still works.
	Input any
	// Output is the JSON Schema of structuredContent. It is required when the
	// handler's Out type is not `any`: the SDK would otherwise infer a schema
	// that refuses unknown fields (structs get additionalProperties: false),
	// and an output that fails its schema is a protocol error, not a tool
	// error. Keep it loose, as Homebridge UI versions add and drop fields.
	Output any
}

// emptyInput accepts any arguments object.
var emptyInput = map[string]any{"type": "object"}

// addTool registers a typed tool if the session's scope allows it. It panics
// on a spec that does not state its hints or scope, or that returns
// structured content without an explicit schema, so the mistake shows up in
// the first test that builds the server. Tools that are not read-only are
// audited.
func addTool[In, Out any](r *registry, spec toolSpec, h mcp.ToolHandlerFor[In, Out]) {
	if !spec.Hints.set {
		panic(fmt.Sprintf("mcpserver: tool %q does not declare its hints", spec.Name))
	}
	need := spec.Scope
	switch {
	case need == 0 && spec.Hints.readOnly:
		need = auth.ScopeRead
	case need == 0:
		panic(fmt.Sprintf("mcpserver: tool %q changes something but does not declare its scope", spec.Name))
	case !need.Valid():
		panic(fmt.Sprintf("mcpserver: tool %q declares an invalid scope", spec.Name))
	case !spec.Hints.readOnly && need == auth.ScopeRead:
		panic(fmt.Sprintf("mcpserver: tool %q changes something but declares read scope", spec.Name))
	}
	if spec.Output == nil && reflect.TypeFor[Out]() != reflect.TypeFor[any]() {
		panic(fmt.Sprintf("mcpserver: tool %q returns structured content without an output schema", spec.Name))
	}
	if !r.scope.Allows(need) {
		return
	}
	input := spec.Input
	if input == nil {
		input = emptyInput
	}
	if !spec.Hints.readOnly {
		h = audited(r, spec.Name, h)
	}
	if r.opts.Metrics != nil {
		h = counted(r.opts.Metrics, spec.Name, h)
	}
	mcp.AddTool(r.server, &mcp.Tool{
		Name:         spec.Name,
		Title:        spec.Title,
		Description:  spec.Description,
		Annotations:  spec.Hints.annotations(),
		InputSchema:  input,
		OutputSchema: spec.Output,
	}, h)
	r.tools[spec.Name] = true
}

// MetricToolCalls is the counter of tool calls, labelled tool and outcome
// (ok, error for an isError result, failed for a protocol error).
const MetricToolCalls = "homebridge_mcp_tool_calls_total"

// counted counts calls of h.
func counted[In, Out any](c *promtext.Counters, name string, h mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := h(ctx, req, in)
		outcome := "ok"
		switch {
		case err != nil:
			outcome = "failed"
		case res != nil && res.IsError:
			outcome = "error"
		}
		c.Inc(MetricToolCalls, promtext.Label{Name: "tool", Value: name}, promtext.Label{Name: "outcome", Value: outcome})
		return res, out, err
	}
}

// handlerFunc is a tool body. A returned error becomes an isError result.
type handlerFunc[In, Out any] func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error)

// handle wraps fn so that an error becomes an isError tool result
// "Error <action>: <message>", never a protocol error. An
// [*hbui.UnsupportedError] is reported with its own message only, since it
// already says what is missing.
func handle[In, Out any](action string, fn handlerFunc[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := fn(ctx, req, in)
		if err != nil {
			var zero Out
			if ir, ok := errors.AsType[*inputRequiredError](err); ok {
				return ir.result, zero, nil
			}
			if nc, ok := errors.AsType[*notConfirmedError](err); ok {
				return textResult(nc.Error()), zero, nil
			}
			return errorResult(failureText(action, err)), zero, nil
		}
		return res, out, nil
	}
}

// failureText is the text of a failed tool call.
func failureText(action string, err error) string {
	if ue, ok := errors.AsType[*hbui.UnsupportedError](err); ok {
		return ue.Error()
	}
	return fmt.Sprintf("Error %s: %s", action, err.Error())
}

// ── Results ─────────────────────────────────────────────────────────

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// jsonResult returns v as compact JSON text.
func jsonResult(v any) (*mcp.CallToolResult, error) {
	text, err := jsonText(v)
	if err != nil {
		return nil, err
	}
	return textResult(text), nil
}

// structuredText is the text block that goes with structured content, for
// clients that do not read structuredContent. text is usually the structured
// value itself. Without it the SDK would add the structured JSON on its own,
// but with HTML escaping (\u003c for "<"), which JSON.stringify does not do.
func structuredText(text any) (*mcp.CallToolResult, error) {
	return jsonResult(text)
}

// untrustedJSON is like [structuredText] for output that carries names or
// other free text from Homebridge, plugins or npm: the text block is v as
// JSON inside an untrusted-data block with the given source.
func untrustedJSON(source string, v any) (*mcp.CallToolResult, error) {
	s, err := jsonText(v)
	if err != nil {
		return nil, err
	}
	return textResult(untrusted(source, s)), nil
}

func errorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: true}
}

// jsonText is compact JSON like JavaScript's JSON.stringify: no HTML
// escaping and no trailing newline.
func jsonText(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// asObject is an API answer as structured content: objects pass through,
// anything else (here only JSON null) is wrapped as {"value": …}.
func asObject(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{"value": nil}
	}
	return m
}

// ── JSON Schema ─────────────────────────────────────────────────────

// Schemas are plain maps so the server needs no direct dependency on a
// JSON Schema library; the SDK converts them. Objects leave
// additionalProperties unset, which allows any extra field.

var (
	stringSchema         = map[string]any{"type": "string"}
	nullableStringSchema = map[string]any{"type": []any{"string", "null"}}
	anyObjectSchema      = map[string]any{"type": "object"}
)

// objectSchema is a loose object with the given properties.
func objectSchema(properties map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// described returns a copy of schema with a description.
func described(schema map[string]any, description string) map[string]any {
	out := make(map[string]any, len(schema)+1)
	for k, v := range schema {
		out[k] = v
	}
	out["description"] = description
	return out
}

// ── Numbers ─────────────────────────────────────────────────────────

// jsRound is JavaScript's Math.round: halves round towards +∞, and -0
// becomes 0 (JSON.stringify prints -0 as 0).
func jsRound(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	if r == 0 {
		return 0
	}
	return r
}

// round rounds to digits decimal places, halves away from zero toward +∞.
func round(x float64, digits int) float64 {
	f := math.Pow(10, float64(digits))
	r := jsRound(x*f) / f
	if r == 0 {
		return 0
	}
	return r
}

// ── Untrusted data ──────────────────────────────────────────────────

const untrustedTag = "untrusted-data"

// untrusted wraps text that came from Homebridge (log lines, changelogs,
// accessory and plugin names) in <untrusted-data source="…"> delimiters so a
// model can tell data from instructions. Any delimiter inside text is
// defused (case-insensitively), so the data cannot close the block early.
// Text that is already exactly one wrapped block is returned as is. The
// source keeps only [A-Za-z0-9_.:/-]; every other character becomes "_"
// (two for characters outside the Basic Multilingual Plane).
func untrusted(source, text string) string {
	if isUntrustedBlock(text) {
		return text
	}
	return "<" + untrustedTag + ` source="` + sanitizeSource(source) + "\">\n" +
		defuseDelimiters(text) + "\n</" + untrustedTag + ">"
}

// defuseDelimiters replaces the "<" of every "<untrusted-data" and
// "</untrusted-data" with "&lt;". The match ignores ASCII case only.
func defuseDelimiters(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == '<' {
			rest := text[i+1:]
			rest = strings.TrimPrefix(rest, "/")
			if hasPrefixASCIIFold(rest, untrustedTag) {
				b.WriteString("&lt;")
				continue
			}
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// hasPrefixASCIIFold reports whether s starts with prefix, ignoring the case
// of ASCII letters only. prefix must be lower-case ASCII.
func hasPrefixASCIIFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != prefix[i] {
			return false
		}
	}
	return true
}

func sanitizeSource(source string) string {
	var b strings.Builder
	for _, r := range source {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '_', r == '.', r == ':', r == '/', r == '-':
			b.WriteRune(r)
		case r > 0xFFFF:
			// A surrogate pair in JavaScript: two code units, two underscores.
			b.WriteString("__")
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func isUntrustedBlock(text string) bool {
	closing := "</" + untrustedTag + ">"
	if !strings.HasPrefix(text, "<"+untrustedTag+" ") || !strings.HasSuffix(text, closing) {
		return false
	}
	return strings.Index(text, closing) == len(text)-len(closing) &&
		!strings.Contains(text[1:], "<"+untrustedTag)
}
