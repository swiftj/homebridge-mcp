package mcpserver

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/audit"
	"github.com/swiftj/homebridge-mcp/internal/auth"
)

// memorySink is an audit.Sink that keeps entries in memory.
type memorySink struct {
	mu      sync.Mutex
	entries []audit.Entry
	err     error
}

func (m *memorySink) Record(_ context.Context, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, e)
	return m.err
}

func (m *memorySink) all() []audit.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.entries)
}

type lockArgs struct {
	Name   string `json:"name"`
	PIN    string `json:"pin,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
	Fail   bool   `json:"fail,omitempty"`
}

// policyServer builds a server with a read tool, a control tool that asks
// for confirmation, and an admin tool, for the given options.
func policyServer(opts Options) (*mcp.Server, *int) {
	s := mcp.NewServer(&mcp.Implementation{Name: Name, Version: "test"}, nil)
	r := newRegistry(s, opts)
	ran := new(int)
	addTool(r, toolSpec{Name: "read_thing", Hints: readOnly},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return textResult("read"), nil, nil
		})
	addTool(r, toolSpec{
		Name:  "unlock_thing",
		Hints: writes(writeEffect{Destructive: true}),
		Scope: auth.ScopeControl,
	}, handle("unlocking", func(ctx context.Context, req *mcp.CallToolRequest, in lockArgs) (*mcp.CallToolResult, any, error) {
		if in.DryRun {
			return textResult("would unlock " + in.Name), nil, nil
		}
		if err := r.confirm(ctx, req, "Unlock "+in.Name); err != nil {
			return nil, nil, err
		}
		if in.Fail {
			return nil, nil, errors.New("the lock did not answer")
		}
		*ran++
		return textResult("unlocked " + in.Name), nil, nil
	}))
	addTool(r, toolSpec{Name: "restart_thing", Hints: writes(writeEffect{}), Scope: auth.ScopeAdmin},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return textResult("restarted"), nil, nil
		})
	return s, ran
}

// connectPolicy connects a client to s; elicit, when not nil, answers
// confirmation requests.
func connectPolicy(t *testing.T, s *mcp.Server, elicit func(*mcp.ElicitRequest) string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	var copts *mcp.ClientOptions
	if elicit != nil {
		copts = &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: elicit(req)}, nil
		}}
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "policy-client", Version: "9"}, copts).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

func TestScopeFiltersTools(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
		want []string
	}{
		{"read", Options{Principal: auth.Principal{Name: "r", Scope: auth.ScopeRead}}, []string{"read_thing"}},
		{"control", Options{Principal: auth.Principal{Name: "c", Scope: auth.ScopeControl}}, []string{"read_thing", "unlock_thing"}},
		{"admin", Options{Principal: auth.Principal{Name: "a", Scope: auth.ScopeAdmin}}, []string{"read_thing", "restart_thing", "unlock_thing"}},
		{"read-only admin", Options{Principal: auth.Principal{Name: "a", Scope: auth.ScopeAdmin}, ReadOnly: true}, []string{"read_thing"}},
		{"no principal", Options{}, []string{"read_thing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := policyServer(tc.opts)
			if got := toolNames(t, connectPolicy(t, s, nil)); !slices.Equal(got, tc.want) {
				t.Errorf("tools = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBuiltToolsFollowScope(t *testing.T) {
	// Every tool built so far is read-only, so a read session sees them all.
	const builtTools = 25
	read := Options{Principal: auth.Principal{Name: "r", Scope: auth.ScopeRead}}
	serverT, clientT := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := New("test", &fakeHomebridge{}, read).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	got := toolNames(t, cs)
	if len(got) != builtTools {
		t.Errorf("read session tools = %v, want all %d read tools", got, builtTools)
	}
	for _, name := range got {
		if strings.HasPrefix(name, "set_") {
			t.Errorf("read session sees write tool %s", name)
		}
	}
	control := connectAs(t, &fakeHomebridge{}, auth.Principal{Name: "c", Scope: auth.ScopeControl}, nil)
	if got := toolNames(t, control); len(got) != builtTools+2 {
		t.Errorf("control session tools = %v, want %d", got, builtTools+2)
	}
	admin := connectAs(t, &fakeHomebridge{}, auth.Principal{Name: "a", Scope: auth.ScopeAdmin}, nil)
	if got := toolNames(t, admin); len(got) != builtTools+18 {
		t.Errorf("admin session tools = %v, want %d", got, builtTools+18)
	}
}

func TestAddToolRequiresScopeForWrites(t *testing.T) {
	r := newRegistry(mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil), adminOptions)
	h := func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return nil, nil, nil
	}
	mustPanic(t, "write without scope", func() { addTool(r, toolSpec{Name: "w", Hints: writes(writeEffect{})}, h) })
	mustPanic(t, "write with read scope", func() {
		addTool(r, toolSpec{Name: "w", Hints: writes(writeEffect{}), Scope: auth.ScopeRead}, h)
	})
	mustPanic(t, "invalid scope", func() { addTool(r, toolSpec{Name: "w", Hints: readOnly, Scope: 9}, h) })
}

func controlOptions(sink audit.Sink) Options {
	return Options{
		Principal:   auth.Principal{Name: "laptop", Scope: auth.ScopeControl},
		Elicitation: true,
		Audit:       sink,
	}
}

func TestConfirmationAccepted(t *testing.T) {
	sink := &memorySink{}
	s, ran := policyServer(controlOptions(sink))
	var asked string
	cs := connectPolicy(t, s, func(req *mcp.ElicitRequest) string {
		asked = req.Params.Message
		return "accept"
	})
	res := call(t, cs, "unlock_thing", map[string]any{"name": "Front Door"})
	if res.IsError || text(res) != "unlocked Front Door" || *ran != 1 {
		t.Fatalf("result %q isError=%v ran=%d", text(res), res.IsError, *ran)
	}
	if asked != "Confirm: Unlock Front Door" {
		t.Errorf("question = %q", asked)
	}
	e := sink.all()
	if len(e) != 1 || !e[0].OK || e[0].NotConfirmed || e[0].Tool != "unlock_thing" {
		t.Fatalf("audit = %+v", e)
	}
	if e[0].Principal != "laptop" || e[0].Scope != "control" || e[0].Client != "policy-client/9" {
		t.Errorf("audit identity = %+v", e[0])
	}
	if e[0].Args["name"] != "Front Door" {
		t.Errorf("audit args = %v", e[0].Args)
	}
	if e[0].Time.IsZero() {
		t.Error("audit time not set")
	}
}

func TestConfirmationDeclinedOrCancelled(t *testing.T) {
	for _, action := range []string{"decline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			sink := &memorySink{}
			s, ran := policyServer(controlOptions(sink))
			cs := connectPolicy(t, s, func(*mcp.ElicitRequest) string { return action })
			res := call(t, cs, "unlock_thing", map[string]any{"name": "Front Door"})
			if res.IsError || !strings.HasPrefix(text(res), "Not run:") || *ran != 0 {
				t.Fatalf("result %q isError=%v ran=%d", text(res), res.IsError, *ran)
			}
			e := sink.all()
			if len(e) != 1 || e[0].OK || !e[0].NotConfirmed {
				t.Fatalf("audit = %+v", e)
			}
		})
	}
}

func TestConfirmationSkipped(t *testing.T) {
	t.Run("client without elicitation", func(t *testing.T) {
		s, ran := policyServer(controlOptions(nil))
		res := call(t, connectPolicy(t, s, nil), "unlock_thing", map[string]any{"name": "Gate"})
		if res.IsError || *ran != 1 {
			t.Fatalf("result %q ran=%d", text(res), *ran)
		}
	})
	t.Run("elicitation off", func(t *testing.T) {
		opts := controlOptions(nil)
		opts.Elicitation = false
		s, ran := policyServer(opts)
		cs := connectPolicy(t, s, func(*mcp.ElicitRequest) string {
			t.Error("asked for confirmation with elicitation off")
			return "decline"
		})
		if res := call(t, cs, "unlock_thing", map[string]any{"name": "Gate"}); res.IsError || *ran != 1 {
			t.Fatalf("result %q ran=%d", text(res), *ran)
		}
	})
	t.Run("dry run", func(t *testing.T) {
		s, ran := policyServer(controlOptions(nil))
		cs := connectPolicy(t, s, func(*mcp.ElicitRequest) string {
			t.Error("asked for confirmation on a dry run")
			return "decline"
		})
		res := call(t, cs, "unlock_thing", map[string]any{"name": "Gate", "dryRun": true})
		if res.IsError || text(res) != "would unlock Gate" || *ran != 0 {
			t.Fatalf("result %q ran=%d", text(res), *ran)
		}
	})
}

func TestAuditRecordsFailures(t *testing.T) {
	sink := &memorySink{}
	s, _ := policyServer(controlOptions(sink))
	cs := connectPolicy(t, s, func(*mcp.ElicitRequest) string { return "accept" })
	res := call(t, cs, "unlock_thing", map[string]any{"name": "Gate", "fail": true})
	if !res.IsError {
		t.Fatalf("want an error result, got %q", text(res))
	}
	e := sink.all()
	if len(e) != 1 || e[0].OK || e[0].Error != "Error unlocking: the lock did not answer" {
		t.Fatalf("audit = %+v", e)
	}
}

func TestAuditSkipsReadTools(t *testing.T) {
	sink := &memorySink{}
	s, _ := policyServer(controlOptions(sink))
	call(t, connectPolicy(t, s, nil), "read_thing", nil)
	if e := sink.all(); len(e) != 0 {
		t.Fatalf("read tool audited: %+v", e)
	}
}

func TestAuditFailureDoesNotFailCall(t *testing.T) {
	sink := &memorySink{err: errors.New("disk full")}
	s, ran := policyServer(controlOptions(sink))
	res := call(t, connectPolicy(t, s, nil), "unlock_thing", map[string]any{"name": "Gate"})
	if res.IsError || *ran != 1 {
		t.Fatalf("result %q ran=%d", text(res), *ran)
	}
}

func TestSecretsAllowed(t *testing.T) {
	admin := auth.Principal{Name: "a", Scope: auth.ScopeAdmin}
	control := auth.Principal{Name: "c", Scope: auth.ScopeControl}
	for _, tc := range []struct {
		opts Options
		want bool
	}{
		{Options{Principal: admin, AllowSecrets: true}, true},
		{Options{Principal: admin}, false},
		{Options{Principal: admin, AllowSecrets: true, ReadOnly: true}, false},
		{Options{Principal: control, AllowSecrets: true}, false},
	} {
		if got := newRegistry(nil, tc.opts).secretsAllowed(); got != tc.want {
			t.Errorf("%+v: secretsAllowed = %v, want %v", tc.opts, got, tc.want)
		}
	}
}

// rawClient connects a client that declares elicitation but handles
// input-required results itself, so a test can send any answer.
func rawClient(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "raw", Version: "1"}, &mcp.ClientOptions{
		ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			t.Error("the client middleware was not disabled")
			return &mcp.ElicitResult{Action: "decline"}, nil
		},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	}).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callParams(t *testing.T, cs *mcp.ClientSession, p *mcp.CallToolParams) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), p)
	if err != nil {
		t.Fatalf("call %s: %v", p.Name, err)
	}
	return res
}

func TestConfirmationAnswerMustMatchRequest(t *testing.T) {
	sink := &memorySink{}
	s, ran := policyServer(controlOptions(sink))
	cs := rawClient(t, s)
	accept := mcp.InputResponseMap{confirmInputID: &mcp.ElicitResult{Action: "accept"}}

	// An answer sent up front, without the server's request state, is not
	// taken as confirmation.
	res := callParams(t, cs, &mcp.CallToolParams{
		Name: "unlock_thing", Arguments: map[string]any{"name": "Front Door"}, InputResponses: accept,
	})
	if !res.NeedsInput() || *ran != 0 {
		t.Fatalf("forged answer accepted: needsInput=%v ran=%d %q", res.NeedsInput(), *ran, text(res))
	}
	state := res.RequestState
	if q, ok := res.InputRequests[confirmInputID].(*mcp.ElicitParams); !ok || q.Message != "Confirm: Unlock Front Door" {
		t.Fatalf("input requests = %#v", res.InputRequests)
	}

	// The state for "Front Door" does not confirm a different door.
	res = callParams(t, cs, &mcp.CallToolParams{
		Name: "unlock_thing", Arguments: map[string]any{"name": "Back Door"}, InputResponses: accept, RequestState: state,
	})
	if !res.NeedsInput() || *ran != 0 {
		t.Fatalf("answer carried over to another action: ran=%d %q", *ran, text(res))
	}

	// The matching state and answer run the tool once, and only that call is
	// audited.
	res = callParams(t, cs, &mcp.CallToolParams{
		Name: "unlock_thing", Arguments: map[string]any{"name": "Front Door"}, InputResponses: accept, RequestState: state,
	})
	if res.NeedsInput() || res.IsError || *ran != 1 {
		t.Fatalf("confirmed call: needsInput=%v ran=%d %q", res.NeedsInput(), *ran, text(res))
	}
	if e := sink.all(); len(e) != 1 || !e[0].OK {
		t.Fatalf("audit = %+v", e)
	}
}

func TestConfirmationStateExpires(t *testing.T) {
	r := newRegistry(nil, controlOptions(nil))
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	state := r.confirmState("unlock_thing", "Unlock Gate", now.Add(confirmTTL))
	if !r.validConfirmState(state, "unlock_thing", "Unlock Gate") {
		t.Fatal("fresh state refused")
	}
	other := newRegistry(nil, Options{Principal: auth.Principal{Name: "someone-else", Scope: auth.ScopeControl}})
	other.now = r.now
	if other.validConfirmState(state, "unlock_thing", "Unlock Gate") {
		t.Error("state accepted for another principal")
	}
	now = now.Add(confirmTTL + time.Second)
	if r.validConfirmState(state, "unlock_thing", "Unlock Gate") {
		t.Error("expired state accepted")
	}
	for _, bad := range []string{"", "x", "1.", "abc.def"} {
		if r.validConfirmState(bad, "unlock_thing", "Unlock Gate") {
			t.Errorf("state %q accepted", bad)
		}
	}
}

func TestConfirmationOnOlderProtocol(t *testing.T) {
	// Before multi-round-trip, the SDK asks the client directly and calls
	// the handler again with the answer.
	for _, action := range []string{"accept", "decline"} {
		t.Run(action, func(t *testing.T) {
			sink := &memorySink{}
			s, ran := policyServer(controlOptions(sink))
			ctx := context.Background()
			serverT, clientT := mcp.NewInMemoryTransports()
			ss, err := s.Connect(ctx, serverT, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			asked := 0
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "old", Version: "1"}, &mcp.ClientOptions{
				ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked++
					return &mcp.ElicitResult{Action: action}, nil
				},
			}).Connect(ctx, clientT, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			res := call(t, cs, "unlock_thing", map[string]any{"name": "Gate"})
			wantRan := 0
			if action == "accept" {
				wantRan = 1
			}
			if asked != 1 || *ran != wantRan || res.IsError {
				t.Fatalf("asked=%d ran=%d isError=%v %q", asked, *ran, res.IsError, text(res))
			}
			if e := sink.all(); len(e) != 1 || e[0].NotConfirmed == (action == "accept") {
				t.Fatalf("audit = %+v", e)
			}
		})
	}
}
