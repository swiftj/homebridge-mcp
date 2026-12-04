package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/configcheck"
	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// The config write pipeline every config tool goes through
// (docs/security.md, Changes are recoverable): read the current config,
// build the proposed one, validate it, show the redacted difference, ask
// for confirmation, write it through the Homebridge UI (which takes a config
// backup first), and record the change with the data to undo it.

// configWriteMu lets one config write run at a time in this process, so
// two sessions cannot interleave a read and a write.
var configWriteMu sync.Mutex

// maxPreviewChanges caps the change list in previews, results and the
// change history.
const maxPreviewChanges = 100

// configPlan is one config write to make.
type configPlan struct {
	tool string
	// summary is the one-line change-history summary; confirm the question
	// asked before writing (without "Confirm: ").
	summary, confirm string
	// beforeRaw is config.json as read; before its parsed form. after is
	// the proposed config with secrets restored.
	beforeRaw []byte
	before    *hbconfig.Object
	after     *hbconfig.Object
	dryRun    bool
	// write performs the change. Nil means SaveConfig with after.
	write func(ctx context.Context) (affected json.RawMessage, err error)
	// undoes is the id of the change this one undoes.
	undoes  string
	details map[string]any
	// updated, when set, is put into the result (redacted) as "updated".
	updated any
}

// configWriteResult is what config writes and their dry runs return.
type configWriteResult struct {
	DryRun           bool                `json:"dryRun"`
	Changed          bool                `json:"changed"`
	Changes          []hbconfig.Change   `json:"changes"`
	ChangesTruncated bool                `json:"changesTruncated"`
	Diff             string              `json:"diff"`
	Validation       *configcheck.Result `json:"validation,omitempty"`
	Updated          any                 `json:"updated,omitempty"`
	ConfigBackupID   string              `json:"configBackupId,omitempty"`
	ChangeID         string              `json:"changeId,omitempty"`
	AffectedBridges  json.RawMessage     `json:"affectedBridges,omitempty"`
	Note             string              `json:"note"`
}

var problemSchema = objectSchema(map[string]any{
	"path": stringSchema, "rule": stringSchema, "message": stringSchema,
})

var validationSchema = objectSchema(map[string]any{
	"valid":     map[string]any{"type": "boolean"},
	"errors":    map[string]any{"type": "array", "items": problemSchema},
	"warnings":  map[string]any{"type": "array", "items": problemSchema},
	"unchecked": map[string]any{"type": "array", "items": stringSchema},
})

var configWriteSchema = objectSchema(map[string]any{
	"dryRun":           map[string]any{"type": "boolean"},
	"changed":          map[string]any{"type": "boolean"},
	"changes":          map[string]any{"type": []any{"array", "null"}, "items": objectSchema(map[string]any{"path": stringSchema, "op": stringSchema})},
	"changesTruncated": map[string]any{"type": "boolean"},
	"diff":             stringSchema,
	"validation":       validationSchema,
	"configBackupId":   stringSchema,
	"changeId":         stringSchema,
	"note":             stringSchema,
})

// configWriter runs config plans for one session.
type configWriter struct {
	r  *registry
	hb Homebridge
}

// current reads and parses config.json.
func (w configWriter) current(ctx context.Context) ([]byte, *hbconfig.Object, error) {
	raw, err := w.hb.Config(ctx)
	if err != nil {
		return nil, nil, uiAdminError(err)
	}
	cfg, err := hbconfig.ParseObject(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("config.json from the Homebridge UI: %w", err)
	}
	return raw, cfg, nil
}

// env gathers what validation needs: the installed plugins with their
// aliases and schemas. When the plugin list cannot be read, plugins are
// not checked and the returned note says why.
func (w configWriter) env(ctx context.Context) (configcheck.Env, string) {
	env := configcheck.Env{ReservedPorts: w.r.opts.ReservedPorts}
	list, err := w.hb.Plugins(ctx)
	if err != nil {
		return env, "Plugin blocks were not checked: the installed plugins could not be listed (" + err.Error() + ")."
	}
	plugins := make([]configcheck.Plugin, 0, len(list))
	for _, p := range list {
		if name, ok := p["name"].(string); ok && hbui.ValidPluginName(name) {
			plugins = append(plugins, configcheck.Plugin{Name: name})
		}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range plugins {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			p := &plugins[i]
			if schema, err := w.hb.PluginConfigSchema(ctx, p.Name); err == nil && len(schema) > 0 && !bytes.Equal(bytes.TrimSpace(schema), []byte("null")) {
				p.Schema = schema
				var head struct {
					PluginAlias string `json:"pluginAlias"`
					PluginType  string `json:"pluginType"`
				}
				if json.Unmarshal(schema, &head) == nil && head.PluginAlias != "" {
					p.Alias, p.Type = head.PluginAlias, head.PluginType
					return
				}
			}
			if a, err := w.hb.PluginAlias(ctx, p.Name); err == nil {
				p.Alias, p.Type = a.PluginAlias, a.PluginType
			}
		})
	}
	wg.Wait()
	env.Plugins = plugins
	return env, ""
}

// newErrors returns the errors of after whose rule occurs more often in
// after than in before: the errors the change introduces. A config that
// already has problems can still be edited, as long as the edit adds none.
func newErrors(before, after configcheck.Result) []configcheck.Problem {
	count := map[string]int{}
	for _, p := range before.Errors {
		count[p.Rule]++
	}
	for _, p := range after.Errors {
		count[p.Rule]--
	}
	var out []configcheck.Problem
	for _, p := range after.Errors {
		if count[p.Rule] < 0 {
			out = append(out, p)
		}
	}
	return out
}

func problemList(ps []configcheck.Problem, max int) string {
	var b strings.Builder
	for i, p := range ps {
		if i == max {
			fmt.Fprintf(&b, "; and %d more", len(ps)-max)
			break
		}
		if i > 0 {
			b.WriteString("; ")
		}
		if p.Path != "" {
			b.WriteString(p.Path + ": ")
		}
		b.WriteString(p.Message)
	}
	return b.String()
}

// validationError refuses a write whose config fails validation.
type validationError struct{ problems []configcheck.Problem }

func (e *validationError) Error() string {
	return "the config would not be valid, so nothing was written: " + problemList(e.problems, 20)
}

// run validates, previews or writes p.
func (w configWriter) run(ctx context.Context, req *mcp.CallToolRequest, p configPlan) (*mcp.CallToolResult, configWriteResult, error) {
	env, envNote := w.env(ctx)
	validation := configcheck.Validate(p.after, env)
	introduced := newErrors(configcheck.Validate(p.before, env), validation)

	redBefore, redAfter := hbconfig.Redact(p.before), hbconfig.Redact(p.after)
	out := configWriteResult{
		DryRun:     p.dryRun,
		Changed:    !hbconfig.Equal(p.before, p.after),
		Validation: &validation,
		Changes:    []hbconfig.Change{},
	}
	if p.updated != nil {
		out.Updated = hbconfig.Redact(p.updated)
	}
	all := hbconfig.Diff(redBefore, redAfter)
	out.Changes, out.ChangesTruncated = all[:min(len(all), maxPreviewChanges)], len(all) > maxPreviewChanges
	if out.Changes == nil {
		out.Changes = []hbconfig.Change{}
	}
	out.Diff = hbconfig.UnifiedDiff(redBefore, redAfter)
	var notes []string
	if out.Changed && len(all) == 0 {
		notes = append(notes, "Only secret values change; they are not shown.")
	}
	if envNote != "" {
		notes = append(notes, envNote)
	}

	switch {
	case !out.Changed:
		out.Note = joinNotes(append([]string{"Nothing to change: the config already looks like this."}, notes...))
		return w.result(out)
	case p.dryRun:
		if len(introduced) > 0 {
			notes = append([]string{"This change would be refused: " + problemList(introduced, 20) + "."}, notes...)
		} else {
			notes = append([]string{"Dry run: nothing was written. Run again without dryRun to write it."}, notes...)
		}
		out.Note = joinNotes(notes)
		return w.result(out)
	case len(introduced) > 0:
		return nil, configWriteResult{}, &validationError{introduced}
	}

	if err := w.r.confirm(ctx, req, p.confirm); err != nil {
		return nil, configWriteResult{}, err
	}

	configWriteMu.Lock()
	defer configWriteMu.Unlock()
	nowRaw, now, err := w.current(ctx)
	if err != nil {
		return nil, configWriteResult{}, err
	}
	if !hbconfig.Equal(now, p.before) {
		return nil, configWriteResult{}, errors.New("config.json changed while this change was being prepared; nothing was written, try again")
	}
	backupsBefore := w.configBackupIDs(ctx)
	write := p.write
	if write == nil {
		body, err := hbconfig.MarshalIndent(p.after, "    ")
		if err != nil {
			return nil, configWriteResult{}, err
		}
		write = func(ctx context.Context) (json.RawMessage, error) { return w.hb.SaveConfig(ctx, body) }
	}
	affected, err := write(ctx)
	if err != nil {
		return nil, configWriteResult{}, uiAdminError(err)
	}
	out.AffectedBridges = affected

	// The Homebridge UI normalises what it writes, so the after state kept
	// for undo is the file as it now stands.
	afterRaw, _, err := w.current(ctx)
	if err != nil {
		w.r.logger.Error("re-reading config after a write failed", "tool", p.tool, "err", err)
		afterRaw, _ = hbconfig.MarshalIndent(p.after, "    ")
	}
	out.ConfigBackupID = w.newConfigBackup(ctx, backupsBefore)
	id, recNote := w.r.recordChange(p.tool, changes.Entry{
		Summary:          p.summary,
		Kind:             changes.KindConfig,
		Undoable:         true,
		Undoes:           p.undoes,
		Changes:          out.Changes,
		ChangesTruncated: out.ChangesTruncated,
		Diff:             out.Diff,
		ConfigBackupID:   out.ConfigBackupID,
		Details:          p.details,
	}, &changes.Undo{Before: nowRaw, After: afterRaw})
	out.ChangeID = id
	if id != "" && p.undoes != "" {
		if err := w.r.opts.Changes.MarkUndone(p.undoes, id); err != nil {
			w.r.logger.Error("marking a change undone failed", "change", p.undoes, "err", err)
		}
	}

	notes = append([]string{"Written. Restart Homebridge (restart_homebridge) for it to load the change."}, notes...)
	if out.ConfigBackupID != "" {
		notes = append(notes, "The Homebridge UI saved the previous config as backup "+out.ConfigBackupID+" (restore_config).")
	}
	if id != "" {
		notes = append(notes, "Undo with undo_change "+id+".")
	}
	if len(validation.Warnings) > 0 {
		notes = append(notes, "Warnings: "+problemList(validation.Warnings, 10)+".")
	}
	if recNote != "" {
		notes = append(notes, recNote)
	}
	out.Note = joinNotes(notes)
	return w.result(out)
}

func (w configWriter) result(out configWriteResult) (*mcp.CallToolResult, configWriteResult, error) {
	res, err := untrustedJSON("config", out)
	return res, out, err
}

// configBackupIDs lists the config backup ids that exist now; nil when
// they cannot be listed.
func (w configWriter) configBackupIDs(ctx context.Context) []string {
	backups, err := w.hb.ConfigBackups(ctx)
	if err != nil {
		return nil
	}
	ids := make([]string, len(backups))
	for i, b := range backups {
		ids[i] = b.ID
	}
	return ids
}

// newConfigBackup returns the newest config backup that was not in
// before: the one the Homebridge UI took for this write. "" when unknown.
func (w configWriter) newConfigBackup(ctx context.Context, before []string) string {
	if before == nil {
		return ""
	}
	best, bestN := "", int64(-1)
	for _, id := range w.configBackupIDs(ctx) {
		if slices.Contains(before, id) {
			continue
		}
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > bestN {
			best, bestN = id, n
		}
	}
	return best
}

func joinNotes(notes []string) string {
	return strings.Join(slices.DeleteFunc(notes, func(s string) bool { return s == "" }), " ")
}
