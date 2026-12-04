package hbui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sioFake is a minimal Engine.IO v4 long-polling server with socket.io v5
// namespaces, enough for the operations' tests. Every session's CONNECT
// is accepted; each event with an ack id is passed to onEvent in a
// goroutine of its own, which answers through the session.
type sioFake struct {
	t *testing.T

	mu       sync.Mutex
	next     int
	sessions map[string]*sioSession
	// tokens is the handshake token of every CONNECT, in order.
	tokens []string
	// emitted is every event the client sent, as "ns name args-json".
	emitted []string

	onEvent func(s *sioSession, ns, name string, id int, args []json.RawMessage)
}

type sioSession struct {
	mu     sync.Mutex
	out    []string
	wake   chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (s *sioSession) push(pkts ...string) {
	s.mu.Lock()
	s.out = append(s.out, pkts...)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// stdout queues a "stdout" event with text on ns.
func (s *sioSession) stdout(ns, text string) {
	b, _ := json.Marshal([]any{"stdout", text})
	s.push("42" + ns + "," + string(b))
}

// ack queues the acknowledgement id with the raw JSON argument arg.
func (s *sioSession) ack(ns string, id int, arg string) {
	s.push("43" + ns + "," + strconv.Itoa(id) + "[" + arg + "]")
}

func (s *sioSession) end() { s.once.Do(func() { close(s.closed) }) }

func (f *sioFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("EIO") != "4" || q.Get("transport") != "polling" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	sid := q.Get("sid")
	if sid == "" {
		f.mu.Lock()
		f.next++
		sid = fmt.Sprintf("sid-%d", f.next)
		f.sessions[sid] = &sioSession{wake: make(chan struct{}, 1), closed: make(chan struct{})}
		f.mu.Unlock()
		open, _ := json.Marshal(map[string]any{"sid": sid, "upgrades": []string{}, "pingInterval": 100, "pingTimeout": 1000, "maxPayload": 1000000})
		_, _ = io.WriteString(w, "0"+string(open))
		return
	}
	f.mu.Lock()
	s := f.sessions[sid]
	f.mu.Unlock()
	if s == nil {
		http.Error(w, `{"code":1,"message":"Session ID unknown"}`, http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(r.Body)
		for _, pkt := range strings.Split(string(body), "\x1e") {
			f.packet(s, pkt)
		}
		_, _ = io.WriteString(w, "ok")
		return
	}
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if len(s.out) > 0 {
			payload := strings.Join(s.out, "\x1e")
			s.out = nil
			s.mu.Unlock()
			_, _ = io.WriteString(w, payload)
			return
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-timer.C:
			_, _ = io.WriteString(w, "2")
			return
		case <-s.closed:
			_, _ = io.WriteString(w, "1")
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (f *sioFake) packet(s *sioSession, pkt string) {
	if pkt == "1" {
		s.end()
		return
	}
	if len(pkt) < 2 || pkt[0] != '4' {
		return // pong
	}
	typ, rest := pkt[1], pkt[2:]
	ns, data, _ := strings.Cut(rest, ",")
	switch typ {
	case '0':
		var auth struct{ Token string }
		_ = json.Unmarshal([]byte(data), &auth)
		f.mu.Lock()
		f.tokens = append(f.tokens, auth.Token)
		f.mu.Unlock()
		s.push("40" + ns + `,{"sid":"sock"}`)
	case '2':
		j := 0
		for j < len(data) && data[j] >= '0' && data[j] <= '9' {
			j++
		}
		id := -1
		if j > 0 {
			id, _ = strconv.Atoi(data[:j])
		}
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(data[j:]), &arr); err != nil || len(arr) == 0 {
			f.t.Errorf("bad event %q", pkt)
			return
		}
		var name string
		_ = json.Unmarshal(arr[0], &name)
		args, _ := json.Marshal(arr[1:])
		f.mu.Lock()
		f.emitted = append(f.emitted, ns+" "+name+" "+string(args))
		f.mu.Unlock()
		if id >= 0 && f.onEvent != nil {
			go f.onEvent(s, ns, name, id, arr[1:])
		}
	}
}

func (f *sioFake) seen() (tokens, emitted []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tokens...), append([]string(nil), f.emitted...)
}

// opClient serves the REST answers (behind the fake UI's login) and the
// socket.io fake at /socket.io/.
func opClient(t *testing.T, answers map[string]writeAnswer, onEvent func(*sioSession, string, string, int, []json.RawMessage)) (*Client, *writeRecorder, *sioFake, *fakeUI) {
	t.Helper()
	wr := &writeRecorder{answers: answers}
	ui := &fakeUI{t: t, valid: map[string]bool{}, routes: wr}
	sf := &sioFake{t: t, sessions: map[string]*sioSession{}, onEvent: onEvent}
	mux := http.NewServeMux()
	mux.Handle("/socket.io/", sf)
	mux.Handle("/", ui)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() {
		sf.mu.Lock()
		for _, s := range sf.sessions {
			s.end()
		}
		sf.mu.Unlock()
		srv.Close()
	})
	return loginClient(t, srv), wr, sf, ui
}

func opCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// succeed answers every event with output in two batches, a non-string
// stdout argument (ignored), an unrelated event, then true.
func succeed(s *sioSession, ns, _ string, id int, _ []json.RawMessage) {
	s.stdout(ns, "line 1\r\n")
	time.Sleep(20 * time.Millisecond)
	s.stdout(ns, "line 2\r\n")
	s.push("42" + ns + `,["stdout",5]`)
	s.push("42" + ns + `,["other","not output"]`)
	s.stdout(ns, "done\r\n")
	s.ack(ns, id, "true")
}

func TestPluginOperationSuccess(t *testing.T) {
	c, wr, sf, _ := opClient(t, nil, succeed)
	var out bytes.Buffer
	if err := c.PluginOperation(opCtx(t), PluginInstall, "@scope/homebridge-foo", "1.2.3-beta.1+b", &out); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "line 1\r\nline 2\r\ndone\r\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	tokens, emitted := sf.seen()
	if len(tokens) != 1 || tokens[0] != "tok1" {
		t.Errorf("handshake tokens = %q, want [tok1]", tokens)
	}
	want := `/plugins install [{"name":"@scope/homebridge-foo","version":"1.2.3-beta.1+b","termCols":120,"termRows":40}]`
	if len(emitted) != 1 || emitted[0] != want {
		t.Errorf("emitted = %q, want %q", emitted, want)
	}
	wantNone(t, wr)
}

func TestPluginOperationPayloads(t *testing.T) {
	for _, tc := range []struct{ op, version, want string }{
		{PluginUninstall, "", `/plugins uninstall [{"name":"homebridge-foo","termCols":120,"termRows":40}]`},
		{PluginUpdate, "", `/plugins update [{"name":"homebridge-foo","termCols":120,"termRows":40}]`},
		{PluginInstall, "latest", `/plugins install [{"name":"homebridge-foo","version":"latest","termCols":120,"termRows":40}]`},
	} {
		t.Run(tc.op+tc.version, func(t *testing.T) {
			c, _, sf, _ := opClient(t, nil, func(s *sioSession, ns, _ string, id int, _ []json.RawMessage) { s.ack(ns, id, "true") })
			if err := c.PluginOperation(opCtx(t), tc.op, "homebridge-foo", tc.version, nil); err != nil {
				t.Fatal(err)
			}
			if _, emitted := sf.seen(); len(emitted) != 1 || emitted[0] != tc.want {
				t.Errorf("emitted = %q, want %q", emitted, tc.want)
			}
		})
	}
}

func TestPluginOperationFailureAck(t *testing.T) {
	for _, tc := range []struct{ name, ack, want string }{
		{"message", `{"error":{"message":"inner"},"message":"\u001b[31mnpm failed for tok1\u001b[0m"}`, "npm failed for " + redacted},
		{"error message", `{"error":{"message":"install failed with ` + testPassword + `"}}`, "install failed with " + redacted},
		{"raw", `{"code":` + strings.Repeat("1", 300) + `}`, `{"code":` + strings.Repeat("1", 192) + "…"},
		{"false", `false`, "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _, _ := opClient(t, nil, func(s *sioSession, ns, _ string, id int, _ []json.RawMessage) {
				s.stdout(ns, "\x1b[31mERROR\x1b[0m\r\n")
				s.ack(ns, id, tc.ack)
			})
			var out bytes.Buffer
			err := c.PluginOperation(opCtx(t), PluginUpdate, "homebridge-foo", "", &out)
			oe, ok := errors.AsType[*OperationError](err)
			if !ok {
				t.Fatalf("err = %v, want *OperationError", err)
			}
			if oe.Op != PluginUpdate || oe.Message != tc.want {
				t.Errorf("OperationError = %+v, want message %q", oe, tc.want)
			}
			if out.String() != "\x1b[31mERROR\x1b[0m\r\n" {
				t.Errorf("output = %q", out.String())
			}
		})
	}
}

func TestPluginOperationConnectionLost(t *testing.T) {
	c, _, _, _ := opClient(t, nil, func(s *sioSession, ns, _ string, _ int, _ []json.RawMessage) {
		s.stdout(ns, "installing\r\n")
		time.Sleep(20 * time.Millisecond)
		s.end()
	})
	var out bytes.Buffer
	err := c.PluginOperation(opCtx(t), PluginInstall, "homebridge-foo", "", &out)
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("err = %v, want ErrOutcomeUnknown", err)
	}
	if out.String() != "installing\r\n" {
		t.Errorf("output = %q", out.String())
	}
}

func TestPluginOperationContextCancelled(t *testing.T) {
	started := make(chan struct{})
	c, _, _, _ := opClient(t, nil, func(*sioSession, string, string, int, []json.RawMessage) { close(started) })
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	done := make(chan error, 1)
	go func() { done <- c.PluginOperation(ctx, PluginInstall, "homebridge-foo", "", nil) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrOutcomeUnknown) {
			t.Fatalf("err = %v, want context.Canceled and ErrOutcomeUnknown", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PluginOperation did not return after cancel")
	}
}

func TestPluginOperationInvalidArguments(t *testing.T) {
	for _, tc := range []struct{ op, name, version string }{
		{PluginInstall, "../etc", ""},
		{PluginInstall, "Homebridge-Foo", ""},
		{PluginInstall, "homebridge-foo", "1.0.0 && rm"},
		{PluginInstall, "homebridge-foo", "^1.0.0"},
		{PluginUpdate, "homebridge-foo", strings.Repeat("1", 65)},
		{PluginUninstall, "homebridge-foo", "1.0.0"},
		{"remove", "homebridge-foo", ""},
	} {
		t.Run(tc.op+" "+tc.name+" "+tc.version, func(t *testing.T) {
			c, wr, sf, ui := opClient(t, nil, succeed)
			if err := c.PluginOperation(opCtx(t), tc.op, tc.name, tc.version, nil); err == nil {
				t.Fatal("accepted")
			}
			wantNone(t, wr)
			if tokens, _ := sf.seen(); len(tokens) != 0 || ui.logins.Load() != 0 {
				t.Errorf("contacted the UI: %d sockets, %d logins", len(tokens), ui.logins.Load())
			}
		})
	}
}

const (
	testBackupID    = "homebridge-backup-0E1122334455.1733000000000.tar.gz"
	restoreRoute    = "/api/backup/scheduled-backups/" + testBackupID + "/restore"
	restartRestore  = "/api/backup/restart"
	notFoundBackup  = `{"message":"Backup file not found","error":"Not Found","statusCode":404}`
	restoreConflict = `{"message":"A restore is already in progress","statusCode":409}`
)

func TestRestoreBackup(t *testing.T) {
	var sawPrepared atomic.Bool
	var rec atomic.Pointer[writeRecorder]
	c, wr, sf, _ := opClient(t, map[string]writeAnswer{"POST " + restoreRoute: {status: 201}},
		func(s *sioSession, ns, name string, id int, args []json.RawMessage) {
			if got := rec.Load().take(); len(got) == 1 && got[0].URI == restoreRoute {
				sawPrepared.Store(true)
			}
			succeed(s, ns, name, id, args)
		})
	rec.Store(wr)
	var out bytes.Buffer
	if err := c.RestoreBackup(opCtx(t), testBackupID, &out); err != nil {
		t.Fatal(err)
	}
	if !sawPrepared.Load() {
		t.Error("do-restore was emitted before the restore was prepared")
	}
	if got, want := out.String(), "line 1\r\nline 2\r\ndone\r\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if _, emitted := sf.seen(); len(emitted) != 1 || emitted[0] != "/backup do-restore []" {
		t.Errorf("emitted = %q, want one do-restore with no arguments", emitted)
	}
}

func TestRestoreBackupFailureAck(t *testing.T) {
	c, _, _, _ := opClient(t, map[string]writeAnswer{"POST " + restoreRoute: {status: 201}},
		func(s *sioSession, ns, _ string, id int, _ []json.RawMessage) {
			s.ack(ns, id, `{"error":{},"message":"Restore failed"}`)
		})
	err := c.RestoreBackup(opCtx(t), testBackupID, nil)
	if oe, ok := errors.AsType[*OperationError](err); !ok || oe.Op != "restore" || oe.Message != "Restore failed" {
		t.Fatalf("err = %v, want OperationError restore: Restore failed", err)
	}
}

func TestRestoreBackupPrepareErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers map[string]writeAnswer
		want    string
		status  int
	}{
		{"conflict", map[string]writeAnswer{"POST " + restoreRoute: {status: 409, body: restoreConflict}}, "another restore is being prepared", 409},
		{"not found", map[string]writeAnswer{"POST " + restoreRoute: {status: 404, body: notFoundBackup}}, "no backup with this id", 404},
		{"missing route", nil, "is not available", 0},
		{"server error", map[string]writeAnswer{"POST " + restoreRoute: {status: 500, body: `{"message":"boom"}`}}, "500", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, wr, sf, _ := opClient(t, tc.answers, succeed)
			err := c.RestoreBackup(opCtx(t), testBackupID, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
			if tc.status != 0 {
				wantAPIError(t, err, tc.status)
			} else if _, ok := errors.AsType[*UnsupportedError](err); !ok {
				t.Errorf("err = %T, want *UnsupportedError", err)
			}
			wantOne(t, wr, http.MethodPost, restoreRoute, "")
			if tokens, _ := sf.seen(); len(tokens) != 0 {
				t.Errorf("socket dialled after a failed prepare")
			}
		})
	}
}

func TestRestoreBackupInvalidIDs(t *testing.T) {
	for _, id := range []string{"", ".", "..", "a/b", "a b", "a%2e", "a_b", "../x", strings.Repeat("a", 101)} {
		c, wr, sf, ui := opClient(t, nil, succeed)
		if err := c.RestoreBackup(opCtx(t), id, nil); err == nil {
			t.Errorf("%q accepted", id)
		}
		wantNone(t, wr)
		if tokens, _ := sf.seen(); len(tokens) != 0 || ui.logins.Load() != 0 {
			t.Errorf("%q contacted the UI", id)
		}
	}
}

func TestRestoreBackupConnectionLost(t *testing.T) {
	c, _, _, _ := opClient(t, map[string]writeAnswer{"POST " + restoreRoute: {status: 201}},
		func(s *sioSession, _, _ string, _ int, _ []json.RawMessage) { s.end() })
	if err := c.RestoreBackup(opCtx(t), testBackupID, nil); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("err = %v, want ErrOutcomeUnknown", err)
	}
}

func TestRestartAfterRestore(t *testing.T) {
	c, wr, _, _ := opClient(t, map[string]writeAnswer{"PUT " + restartRestore: {body: `{"status":0}`}}, nil)
	if err := c.RestartAfterRestore(opCtx(t)); err != nil {
		t.Fatal(err)
	}
	wantOne(t, wr, http.MethodPut, restartRestore, "")

	c, _, _, _ = opClient(t, nil, nil)
	if _, ok := errors.AsType[*UnsupportedError](c.RestartAfterRestore(opCtx(t))); !ok {
		t.Error("missing route not reported as UnsupportedError")
	}
}

func TestHomebridgeUpdate(t *testing.T) {
	for _, tc := range []struct{ version, want string }{
		{"2.5.1", `/plugins homebridge-update [{"version":"2.5.1","termCols":120,"termRows":40}]`},
		{"", `/plugins homebridge-update [{"termCols":120,"termRows":40}]`},
	} {
		c, _, sf, _ := opClient(t, nil, succeed)
		var out bytes.Buffer
		if err := c.HomebridgeUpdate(opCtx(t), tc.version, &out); err != nil {
			t.Fatal(err)
		}
		if _, emitted := sf.seen(); len(emitted) != 1 || emitted[0] != tc.want {
			t.Errorf("emitted = %q, want %q", emitted, tc.want)
		}
		if out.Len() == 0 {
			t.Error("no output copied")
		}
	}
	c, _, sf, _ := opClient(t, nil, succeed)
	if err := c.HomebridgeUpdate(opCtx(t), "1.0; rm -rf /", nil); err == nil {
		t.Error("bad version accepted")
	}
	if _, emitted := sf.seen(); len(emitted) != 0 {
		t.Errorf("emitted = %q", emitted)
	}
}
