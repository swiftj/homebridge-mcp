package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// fakeHomebridge implements Homebridge from canned answers. A nil func field
// means "not expected" and fails the call.
type fakeHomebridge struct {
	status        map[string]any
	statusErr     error
	serverInfo    map[string]any
	uiSettings    map[string]any
	uiSettingsErr error
	serverErr     error
	metrics       map[hbui.SystemMetric]string
	metricErrs    map[hbui.SystemMetric]error
	accessories   []hbui.Accessory
	accErr        error
	layout        []hbui.Room
	layoutErr     error
	logTail       hbui.LogTail
	logErr        error
	logMax        int

	// Phase 3 routes. Each answer is returned as is with its error; the
	// argument of the last call is kept in lastArg.
	childBridges    []map[string]any
	childBridgesErr error
	pairing         map[string]any
	pairingErr      error
	cached          []map[string]any
	cachedErr       error
	config          json.RawMessage
	configErr       error
	configBackups   []hbui.ConfigBackup
	configBackupErr error
	backups         []map[string]any
	backupsErr      error
	plugins         []map[string]any
	pluginsErr      error
	search          []map[string]any
	searchErr       error
	lookup          map[string]any
	lookupErr       error
	versions        map[string]any
	versionsErr     error
	schema          json.RawMessage
	schemaErr       error
	changelog       string
	changelogErr    error
	lastArg         string

	// setFunc answers SetCharacteristic; nil fails the call. sets records
	// every write.
	setFunc func(uniqueID, characteristicType string, value any) (hbui.Accessory, error)
	sets    []fakeSet

	// Phase 5 writes (fake_writes_test.go). Every call is appended to ops;
	// opErr[method] makes that method fail without changing anything.
	// SaveConfig keeps the previous config as a config backup and stores the
	// new one in config. schemas and aliases, when not nil, answer per
	// plugin (a missing name is a 404); restartAnswer answers
	// RestartHomebridge; affected answers SaveConfig.
	ops           []fakeOp
	opErr         map[string]error
	schemas       map[string]json.RawMessage
	aliases       map[string]hbui.PluginAlias
	backupContent map[string]json.RawMessage
	restartAnswer map[string]any
	affected      json.RawMessage

	// Phase 8 (fake_jobs_test.go). pluginOp answers PluginOperation (nil
	// succeeds and updates plugins); statusFunc, when set, answers
	// HomebridgeStatus.
	pluginOp   func(op, name, version string, out io.Writer) error
	statusFunc func() map[string]any
	nodeJS     hbui.NodeJSInfo

	mu    sync.Mutex
	calls map[string]int
}

func (f *fakeHomebridge) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[name]++
}

func (f *fakeHomebridge) called(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeHomebridge) HomebridgeStatus(context.Context) (map[string]any, error) {
	f.record("HomebridgeStatus")
	if f.statusFunc != nil {
		return f.statusFunc(), nil
	}
	return f.status, f.statusErr
}

func (f *fakeHomebridge) ServerInformation(context.Context) (map[string]any, error) {
	f.record("ServerInformation")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.serverInfo, f.serverErr
}

func (f *fakeHomebridge) SystemMetric(_ context.Context, m hbui.SystemMetric) (json.RawMessage, error) {
	f.record("SystemMetric:" + string(m))
	if err := f.metricErrs[m]; err != nil {
		return nil, err
	}
	body, ok := f.metrics[m]
	if !ok {
		return nil, errors.New("no canned metric " + string(m))
	}
	return json.RawMessage(body), nil
}

func (f *fakeHomebridge) Accessories(context.Context) ([]hbui.Accessory, error) {
	f.record("Accessories")
	return f.accessories, f.accErr
}

func (f *fakeHomebridge) Accessory(_ context.Context, uniqueID string) (hbui.Accessory, error) {
	f.record("Accessory")
	if f.accErr != nil {
		return hbui.Accessory{}, f.accErr
	}
	for _, a := range f.accessories {
		if a.UniqueID == uniqueID {
			return a, nil
		}
	}
	return hbui.Accessory{}, &hbui.APIError{Status: 404, Method: "GET", Path: "/api/accessories/" + uniqueID, Body: "Accessory not found"}
}

func (f *fakeHomebridge) AccessoryLayout(context.Context) ([]hbui.Room, error) {
	f.record("AccessoryLayout")
	return f.layout, f.layoutErr
}

func (f *fakeHomebridge) LogTail(_ context.Context, maxBytes int, _ bool) (hbui.LogTail, error) {
	f.record("LogTail")
	f.mu.Lock()
	f.logMax = maxBytes
	f.mu.Unlock()
	return f.logTail, f.logErr
}

// adminOptions is a session with every tool.
var adminOptions = Options{Principal: auth.Principal{Name: "test", Scope: auth.ScopeAdmin}}

// connect serves New("test", hb, adminOptions) over the in-memory transport.
func connect(t *testing.T, hb Homebridge) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := New("test", hb, adminOptions).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call calls a tool and fails the test on a protocol error.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: protocol error %v", name, err)
	}
	return res
}

// text is the result's text content joined.
func text(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// structured decodes the structured content into v.
func structured(t *testing.T, res *mcp.CallToolResult, v any) {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool error: %s", text(res))
	}
	if res.StructuredContent == nil {
		t.Fatal("no structuredContent")
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("structured content %s: %v", raw, err)
	}
}

// wantError checks for an isError result with exactly want as text.
func wantError(t *testing.T, res *mcp.CallToolResult, want string) {
	t.Helper()
	if !res.IsError {
		t.Fatalf("want an error result, got %s", text(res))
	}
	if got := text(res); got != want {
		t.Errorf("error text = %q, want %q", got, want)
	}
	if res.StructuredContent != nil {
		t.Errorf("error result carries structuredContent %v", res.StructuredContent)
	}
}

// toolByName lists the tools and returns the named one.
func toolByName(t *testing.T, cs *mcp.ClientSession, name string) *mcp.Tool {
	t.Helper()
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s not listed", name)
	return nil
}

// wantReadOnly checks the read preset and the presence of an output schema.
func wantReadOnly(t *testing.T, tool *mcp.Tool, wantOutputSchema bool) {
	t.Helper()
	a := tool.Annotations
	if a == nil || !a.ReadOnlyHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Errorf("%s annotations = %+v, want readOnlyHint true and openWorldHint false", tool.Name, a)
	}
	if tool.Title == "" {
		t.Errorf("%s has no title", tool.Name)
	}
	if got := tool.OutputSchema != nil; got != wantOutputSchema {
		t.Errorf("%s outputSchema present = %v, want %v", tool.Name, got, wantOutputSchema)
	}
}

func (f *fakeHomebridge) setArg(name, arg string) {
	f.record(name)
	f.mu.Lock()
	f.lastArg = arg
	f.mu.Unlock()
}

func (f *fakeHomebridge) ChildBridges(context.Context) ([]map[string]any, error) {
	f.record("ChildBridges")
	return f.childBridges, f.childBridgesErr
}

func (f *fakeHomebridge) Pairing(context.Context) (map[string]any, error) {
	f.record("Pairing")
	return f.pairing, f.pairingErr
}

func (f *fakeHomebridge) CachedAccessories(context.Context) ([]map[string]any, error) {
	f.record("CachedAccessories")
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.cached...), f.cachedErr
}

func (f *fakeHomebridge) Config(context.Context) (json.RawMessage, error) {
	f.record("Config")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.config, f.configErr
}

func (f *fakeHomebridge) ConfigBackups(context.Context) ([]hbui.ConfigBackup, error) {
	f.record("ConfigBackups")
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hbui.ConfigBackup(nil), f.configBackups...), f.configBackupErr
}

func (f *fakeHomebridge) InstanceBackups(context.Context) ([]map[string]any, error) {
	f.record("InstanceBackups")
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.backups...), f.backupsErr
}

func (f *fakeHomebridge) Plugins(context.Context) ([]map[string]any, error) {
	f.record("Plugins")
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.plugins), f.pluginsErr
}

func (f *fakeHomebridge) SearchPlugins(_ context.Context, query string) ([]map[string]any, error) {
	f.setArg("SearchPlugins", query)
	return f.search, f.searchErr
}

func (f *fakeHomebridge) LookupPlugin(_ context.Context, name string) (map[string]any, error) {
	f.setArg("LookupPlugin", name)
	return f.lookup, f.lookupErr
}

func (f *fakeHomebridge) PluginVersions(_ context.Context, name string) (map[string]any, error) {
	f.setArg("PluginVersions", name)
	return f.versions, f.versionsErr
}

func (f *fakeHomebridge) PluginConfigSchema(_ context.Context, name string) (json.RawMessage, error) {
	f.setArg("PluginConfigSchema", name)
	if f.schemas != nil {
		s, ok := f.schemas[name]
		if !ok {
			return nil, &hbui.APIError{Status: 404, Method: "GET", Path: "/api/plugins/config-schema/" + name, Body: `{"message":"Not Found","statusCode":404}`}
		}
		return s, nil
	}
	return f.schema, f.schemaErr
}

func (f *fakeHomebridge) PluginChangelog(_ context.Context, name string) (string, error) {
	f.setArg("PluginChangelog", name)
	return f.changelog, f.changelogErr
}

type fakeSet struct {
	UniqueID, Type string
	Value          any
}

func (f *fakeHomebridge) SetCharacteristic(_ context.Context, uniqueID, characteristicType string, value any) (hbui.Accessory, error) {
	f.record("SetCharacteristic")
	f.mu.Lock()
	f.sets = append(f.sets, fakeSet{uniqueID, characteristicType, value})
	fn := f.setFunc
	f.mu.Unlock()
	if fn == nil {
		return hbui.Accessory{}, errors.New("fake: SetCharacteristic not expected")
	}
	return fn(uniqueID, characteristicType, value)
}

func (f *fakeHomebridge) writes() []fakeSet {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeSet(nil), f.sets...)
}
