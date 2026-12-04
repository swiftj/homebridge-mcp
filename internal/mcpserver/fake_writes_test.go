package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/changes"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// fakeOp is one phase 5 write the fake received.
type fakeOp struct {
	Method string
	Args   []any
}

// op records a write and returns opErr[method].
func (f *fakeHomebridge) op(method string, args ...any) error {
	f.record(method)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ops = append(f.ops, fakeOp{method, args})
	return f.opErr[method]
}

// writeOps returns the writes received so far.
func (f *fakeHomebridge) writeOps() []fakeOp {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ops)
}

func notFound(method, path string) error {
	return &hbui.APIError{Status: 404, Method: method, Path: path, Body: `{"message":"Not Found","statusCode":404}`}
}

func (f *fakeHomebridge) SaveConfig(_ context.Context, config []byte) (json.RawMessage, error) {
	if err := f.op("SaveConfig", string(config)); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.config != nil {
		id := fmt.Sprint(1_800_000_000_000 + len(f.configBackups))
		if f.backupContent == nil {
			f.backupContent = map[string]json.RawMessage{}
		}
		f.backupContent[id] = f.config
		f.configBackups = append([]hbui.ConfigBackup{{ID: id, Timestamp: time.UnixMilli(1_800_000_000_000).UTC().Format(time.RFC3339), File: "config.json." + id}}, f.configBackups...)
	}
	f.config = slices.Clone(json.RawMessage(config))
	return f.affected, nil
}

func (f *fakeHomebridge) ConfigBackup(_ context.Context, backupID string) (json.RawMessage, error) {
	f.setArg("ConfigBackup", backupID)
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.backupContent[backupID]
	if !ok {
		return nil, notFound("GET", "/api/config-editor/backups/"+backupID)
	}
	return b, nil
}

func (f *fakeHomebridge) SetPluginEnabled(_ context.Context, name string, enabled bool) error {
	return f.op("SetPluginEnabled", name, enabled)
}

func (f *fakeHomebridge) PluginAlias(_ context.Context, name string) (hbui.PluginAlias, error) {
	f.setArg("PluginAlias", name)
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.aliases[name]
	if !ok {
		return hbui.PluginAlias{}, notFound("GET", "/api/plugins/alias/"+name)
	}
	return a, nil
}

func (f *fakeHomebridge) RestartHomebridge(context.Context) (map[string]any, error) {
	if err := f.op("RestartHomebridge"); err != nil {
		return nil, err
	}
	if f.restartAnswer == nil {
		return map[string]any{"ok": true, "command": "SIGTERM", "restartingUI": false}, nil
	}
	return f.restartAnswer, nil
}

func (f *fakeHomebridge) ChildBridge(_ context.Context, action hbui.ChildBridgeAction, deviceID string) error {
	return f.op("ChildBridge", string(action), deviceID)
}

func (f *fakeHomebridge) RemoveCachedAccessory(_ context.Context, uuid, cacheFile string) error {
	if err := f.op("RemoveCachedAccessory", uuid, cacheFile); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cached = slices.DeleteFunc(slices.Clone(f.cached), func(m map[string]any) bool {
		return m["UUID"] == uuid && (cacheFile == "" || m["$cacheFile"] == cacheFile)
	})
	return nil
}

func (f *fakeHomebridge) ResetCachedAccessories(context.Context) error {
	if err := f.op("ResetCachedAccessories"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cached = nil
	return nil
}

func (f *fakeHomebridge) CreateInstanceBackup(context.Context) error {
	if err := f.op("CreateInstanceBackup"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ms := int64(1_900_000_000_000 + len(f.backups))
	f.backups = append(f.backups, map[string]any{
		"id": fmt.Sprintf("inst.%d", ms), "instanceId": "inst",
		"timestamp": time.UnixMilli(ms).UTC().Format(time.RFC3339),
		"fileName":  fmt.Sprintf("homebridge-backup-0E1122334455.%d.tar.gz", ms),
		"size":      "1.25",
	})
	return nil
}

// memoryChanges is an in-memory ChangeLog with the same contract as
// changes.Store, for tests.
type memoryChanges struct {
	mu      sync.Mutex
	entries []changes.Entry // oldest first
	undo    map[string]*changes.Undo
	err     error // Record fails with it when set
}

func (m *memoryChanges) Record(e changes.Entry, u *changes.Undo) (changes.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return changes.Entry{}, m.err
	}
	e.ID = fmt.Sprintf("20261204-000000-%04d", len(m.entries)+1)
	if e.Time.IsZero() {
		e.Time = time.Date(2026, 12, 4, 0, 0, len(m.entries), 0, time.UTC)
	}
	if u == nil {
		e.Undoable = false
	} else {
		if m.undo == nil {
			m.undo = map[string]*changes.Undo{}
		}
		m.undo[e.ID] = &changes.Undo{Before: slices.Clone(u.Before), After: slices.Clone(u.After)}
	}
	m.entries = append(m.entries, e)
	return e, nil
}

func (m *memoryChanges) List(q changes.Query) ([]changes.Entry, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []changes.Entry
	for i := len(m.entries) - 1; i >= 0; i-- {
		e := m.entries[i]
		if (q.Tool == "" || e.Tool == q.Tool) && !e.Time.Before(q.Since) {
			out = append(out, e)
		}
	}
	total := len(out)
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, total, nil
}

func (m *memoryChanges) Get(id string) (changes.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		if e.ID == id {
			return e, nil
		}
	}
	return changes.Entry{}, changes.ErrNotFound
}

func (m *memoryChanges) UndoData(id string) (*changes.Undo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.undo[id]
	if !ok {
		return nil, changes.ErrNotFound
	}
	return &changes.Undo{Before: slices.Clone(u.Before), After: slices.Clone(u.After)}, nil
}

func (m *memoryChanges) MarkUndone(id, undoneBy string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, e := range m.entries {
		if e.ID == id {
			if e.UndoneBy != "" {
				return fmt.Errorf("change %s is already undone by %s", id, e.UndoneBy)
			}
			m.entries[i].UndoneBy = undoneBy
			return nil
		}
	}
	return changes.ErrNotFound
}

func (m *memoryChanges) all() []changes.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.entries)
}
