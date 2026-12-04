package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a settable time source for Options.Now.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var t0 = time.Date(2026, 12, 4, 4, 0, 29, 0, time.UTC)

func openTest(t *testing.T, dir string, opts Options) *Runner {
	t.Helper()
	r, err := Open(dir, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { r.Close(time.Second) })
	return r
}

func newRunner(t *testing.T) (*Runner, *clock, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "jobs")
	c := &clock{t: t0}
	return openTest(t, dir, Options{Now: c.Now}), c, dir
}

func start(t *testing.T, r *Runner, spec Spec, fn Func) Job {
	t.Helper()
	j, err := r.Start(spec, fn)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return j
}

// waitLimit bounds wait. It only catches a stuck job: wait returns as soon
// as the job finishes. It is generous because the race detector on a small
// CI runner is several times slower than a laptop.
const waitLimit = 30 * time.Second

// wait waits for a job to finish, failing the test after waitLimit.
func wait(t *testing.T, r *Runner, id string) Job {
	t.Helper()
	j, err := r.Wait(context.Background(), id, waitLimit)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !j.Finished() {
		t.Fatalf("job %s still running", id)
	}
	return j
}

func readRecord(t *testing.T, dir, id string) Job {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	var j Job
	if err := json.Unmarshal(data, &j); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	return j
}

func TestOpenDirectory(t *testing.T) {
	if _, err := Open("relative/dir", Options{}); err == nil {
		t.Error("relative dir accepted")
	}
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file, Options{}); err == nil {
		t.Error("file accepted as directory")
	}
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link, Options{}); err == nil {
		t.Error("symlink accepted")
	}
	wide := filepath.Join(base, "wide")
	if err := os.Mkdir(wide, 0o755); err != nil {
		t.Fatal(err)
	}
	openTest(t, wide, Options{})
	fi, err := os.Stat(wide)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, want 0700", fi.Mode().Perm())
	}
	created := filepath.Join(base, "a", "b", "jobs")
	openTest(t, created, Options{})
	if fi, err := os.Stat(created); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("created dir: %v %v", fi, err)
	}
}

func TestStartSucceeds(t *testing.T) {
	r, _, dir := newRunner(t)
	release := make(chan struct{})
	j := start(t, r, Spec{Kind: KindPluginInstall, Args: map[string]any{"name": "homebridge-hue"}, By: "alice"}, func(ctx context.Context, run *Run) error {
		<-release
		run.Logf("installed %s", "homebridge-hue")
		run.Set("version", "1.2.3")
		run.SetChangeID("20261204-040029-abcd")
		run.SetNote("restart Homebridge")
		return nil
	})
	if !idPattern.MatchString(j.ID) || !strings.HasPrefix(j.ID, "20261204-040029-") {
		t.Errorf("id %q", j.ID)
	}
	if j.Status != StatusRunning || j.Finished() || j.FinishedAt != nil {
		t.Errorf("started job: %+v", j)
	}
	// The record is on disk before Start returns.
	rec := readRecord(t, dir, j.ID)
	if rec.Status != StatusRunning || rec.By != "alice" || rec.Args["name"] != "homebridge-hue" {
		t.Errorf("record on start: %+v", rec)
	}
	fi, err := os.Stat(filepath.Join(dir, j.ID+".json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("record mode: %v %v", fi, err)
	}
	if got, ok := r.Running(); ok {
		t.Errorf("non-exclusive job reported as Running: %+v", got)
	}
	close(release)
	done := wait(t, r, j.ID)
	if done.Status != StatusSucceeded || done.Error != "" || done.FinishedAt == nil {
		t.Errorf("finished: %+v", done)
	}
	if done.Result["version"] != "1.2.3" || done.ChangeID != "20261204-040029-abcd" || done.Note != "restart Homebridge" {
		t.Errorf("result fields: %+v", done)
	}
	if done.Output != "[homebridge-mcp] installed homebridge-hue\n" {
		t.Errorf("output %q", done.Output)
	}
	rec = readRecord(t, dir, j.ID)
	if rec.Status != StatusSucceeded || rec.Output != done.Output || rec.Note != done.Note {
		t.Errorf("final record: %+v", rec)
	}
}

func TestOutcomes(t *testing.T) {
	r, _, _ := newRunner(t)
	tests := []struct {
		name       string
		fn         Func
		wantStatus Status
		wantError  string
	}{
		{"fail", func(context.Context, *Run) error { return errors.New("npm exited 1") }, StatusFailed, "npm exited 1"},
		{"fail masked", func(context.Context, *Run) error { return errors.New("bad password=hunter22") }, StatusFailed, "bad password=__REDACTED__"},
		{"rolled back with error", func(_ context.Context, run *Run) error {
			run.RolledBack("restored 1.0.0")
			return errors.New("health check failed")
		}, StatusRolledBack, "restored 1.0.0"},
		{"rolled back with nil", func(_ context.Context, run *Run) error {
			run.RolledBack("restored 1.0.0")
			return nil
		}, StatusRolledBack, "restored 1.0.0"},
		{"panic", func(context.Context, *Run) error { panic("boom") }, StatusFailed, "internal error: boom"},
		{"panic after rollback", func(_ context.Context, run *Run) error {
			run.RolledBack("x")
			panic("boom")
		}, StatusFailed, "internal error: boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := start(t, r, Spec{Kind: KindPluginUpdate}, tt.fn)
			got := wait(t, r, j.ID)
			if got.Status != tt.wantStatus || got.Error != tt.wantError {
				t.Errorf("got %s %q, want %s %q", got.Status, got.Error, tt.wantStatus, tt.wantError)
			}
		})
	}
}

func TestBusy(t *testing.T) {
	r, _, _ := newRunner(t)
	release := make(chan struct{})
	first := start(t, r, Spec{Kind: KindPluginInstall, Exclusive: true}, func(_ context.Context, run *Run) error {
		_, _ = run.Write([]byte("working"))
		<-release
		return nil
	})
	running, ok := r.Running()
	if !ok || running.ID != first.ID {
		t.Fatalf("Running: %+v %v", running, ok)
	}
	_, err := r.Start(Spec{Kind: KindPluginUpdate, Exclusive: true}, func(context.Context, *Run) error { return nil })
	var busy *BusyError
	if !errors.As(err, &busy) {
		t.Fatalf("second exclusive Start: %v", err)
	}
	if busy.Running.ID != first.ID || busy.Running.Kind != KindPluginInstall || !strings.Contains(busy.Error(), first.ID) {
		t.Errorf("busy error: %+v %q", busy.Running, busy.Error())
	}
	// A non-exclusive job still runs.
	other := start(t, r, Spec{Kind: KindBackupRestore}, func(context.Context, *Run) error { return nil })
	wait(t, r, other.ID)

	close(release)
	wait(t, r, first.ID)
	if _, ok := r.Running(); ok {
		t.Error("Running after the exclusive job ended")
	}
	next := start(t, r, Spec{Kind: KindPluginUpdate, Exclusive: true}, func(context.Context, *Run) error { return nil })
	wait(t, r, next.ID)
}

func TestNonExclusiveConcurrent(t *testing.T) {
	r, _, _ := newRunner(t)
	const n = 5
	var started sync.WaitGroup
	started.Add(n)
	release := make(chan struct{})
	ids := make([]string, n)
	for i := range n {
		ids[i] = start(t, r, Spec{Kind: KindBackupRestore}, func(_ context.Context, run *Run) error {
			started.Done()
			<-release
			run.Logf("job %d", i)
			return nil
		}).ID
	}
	started.Wait() // all run at once
	jobs, total, err := r.List(0, StatusRunning)
	if err != nil || total != n || len(jobs) != n {
		t.Fatalf("running list: %d %d %v", len(jobs), total, err)
	}
	close(release)
	for i, id := range ids {
		j := wait(t, r, id)
		if j.Status != StatusSucceeded || j.Output != fmt.Sprintf("[homebridge-mcp] job %d\n", i) {
			t.Errorf("job %d: %+v", i, j)
		}
	}
}

func TestWait(t *testing.T) {
	r, _, _ := newRunner(t)
	release := make(chan struct{})
	j := start(t, r, Spec{Kind: KindPluginInstall}, func(context.Context, *Run) error {
		<-release
		return nil
	})

	// Timeout: the running record comes back.
	got, err := r.Wait(context.Background(), j.ID, 20*time.Millisecond)
	if err != nil || got.Status != StatusRunning {
		t.Errorf("after timeout: %+v %v", got, err)
	}
	// Zero wait returns at once.
	if got, err := r.Wait(context.Background(), j.ID, 0); err != nil || got.Status != StatusRunning {
		t.Errorf("zero wait: %+v %v", got, err)
	}
	// Context end is not an error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err = r.Wait(ctx, j.ID, time.Hour)
	if err != nil || got.Status != StatusRunning {
		t.Errorf("after ctx end: %+v %v", got, err)
	}
	// Finish while waiting.
	res := make(chan Job, 1)
	go func() {
		j, _ := r.Wait(context.Background(), j.ID, time.Hour)
		res <- j
	}()
	close(release)
	select {
	case got = <-res:
		if got.Status != StatusSucceeded {
			t.Errorf("after finish: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return when the job finished")
	}
	// A finished job returns at once.
	if got, err := r.Wait(context.Background(), j.ID, time.Hour); err != nil || got.Status != StatusSucceeded {
		t.Errorf("finished: %+v %v", got, err)
	}
	if _, err := r.Wait(context.Background(), "20261204-040029-zzzz", time.Second); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
	if _, err := r.Wait(context.Background(), "../x", time.Second); !errors.Is(err, ErrNotFound) {
		t.Errorf("bad id: %v", err)
	}
}

// runOutput runs a job that writes each chunk, and returns its output.
func runOutput(t *testing.T, r *Runner, chunks ...string) Job {
	t.Helper()
	j := start(t, r, Spec{Kind: KindPluginInstall}, func(_ context.Context, run *Run) error {
		for _, c := range chunks {
			if n, err := run.Write([]byte(c)); n != len(c) || err != nil {
				return fmt.Errorf("Write: %d %w", n, err)
			}
		}
		return nil
	})
	return wait(t, r, j.ID)
}

func TestOutputNormalisation(t *testing.T) {
	r, _, _ := newRunner(t)
	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{"crlf", []string{"a\r\nb\r\n"}, "a\nb\n"},
		{"crlf split", []string{"a\r", "\nb"}, "a\nb\n"},
		{"lone cr", []string{"10%\r20%\rdone\n"}, "10%\n20%\ndone\n"},
		{"lone cr at end", []string{"a\r"}, "a\n"},
		{"cr then cr", []string{"a\r", "\r", "b"}, "a\n\nb\n"},
		{"ansi", []string{"\x1b[32mgreen\x1b[0m\n"}, "green\n"},
		{"ansi split", []string{"\x1b[3", "2mgreen\n"}, "green\n"},
		{"partial flushed at end", []string{"no newline"}, "no newline\n"},
		{"secret", []string{"login password=hunter22 ok\n"}, "login password=__REDACTED__ ok\n"},
		{"secret split", []string{"login pass", "word=hun", "ter22 ok\n"}, "login password=__REDACTED__ ok\n"},
		{"empty", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runOutput(t, r, tt.chunks...)
			if got.Output != tt.want {
				t.Errorf("output %q, want %q", got.Output, tt.want)
			}
		})
	}
}

func TestPartialLineVisible(t *testing.T) {
	r, _, _ := newRunner(t)
	wrote := make(chan struct{})
	release := make(chan struct{})
	j := start(t, r, Spec{Kind: KindPluginInstall}, func(_ context.Context, run *Run) error {
		_, _ = run.Write([]byte("line one\nprogress token=abc"))
		close(wrote)
		<-release
		_, _ = run.Write([]byte("def done\n"))
		return nil
	})
	<-wrote
	got, err := r.Get(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Output != "line one\nprogress token=__REDACTED__" {
		t.Errorf("running output %q", got.Output)
	}
	close(release)
	done := wait(t, r, j.ID)
	if done.Output != "line one\nprogress token=__REDACTED__ done\n" {
		t.Errorf("final output %q", done.Output)
	}
	if strings.Contains(done.Output, "abc") {
		t.Errorf("secret leaked: %q", done.Output)
	}
}

func TestLogfEndsPartialLine(t *testing.T) {
	r, _, _ := newRunner(t)
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		_, _ = run.Write([]byte("npm progress"))
		run.Logf("Restarting %s\n", "Homebridge")
		return nil
	})
	if got := wait(t, r, j.ID).Output; got != "npm progress\n[homebridge-mcp] Restarting Homebridge\n" {
		t.Errorf("output %q", got)
	}
}

func TestOutputTruncation(t *testing.T) {
	r, _, _ := newRunner(t)
	line := strings.Repeat("x", 99) + "\n" // 100 bytes
	const lines = 3 * MaxOutput / 100
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		for i := range lines {
			_, _ = fmt.Fprintf(run, "%06d%s", i, line)
		}
		return nil
	})
	got := wait(t, r, j.ID)
	if !got.OutputTruncated {
		t.Error("OutputTruncated not set")
	}
	if len(got.Output) > MaxOutput || len(got.Output) < MaxOutput-200 {
		t.Errorf("output length %d", len(got.Output))
	}
	if !strings.HasSuffix(got.Output, fmt.Sprintf("%06d%s", lines-1, line)) {
		t.Errorf("last line missing: %q", got.Output[len(got.Output)-120:])
	}
	// Cut at a line start: every line is whole.
	for l := range strings.SplitSeq(strings.TrimSuffix(got.Output, "\n"), "\n") {
		if len(l) != 105 {
			t.Fatalf("partial line %q", l)
		}
	}

	// A short output is not truncated.
	if got := runOutput(t, r, "a\n"); got.OutputTruncated {
		t.Error("short output marked truncated")
	}
}

func TestTrimOutputNoNewline(t *testing.T) {
	b := []byte(strings.Repeat("y", MaxOutput+10))
	kept, cut := trimOutput(b)
	if !cut || len(kept) != MaxOutput {
		t.Errorf("kept %d cut %v", len(kept), cut)
	}
}

func TestPersistOutputWhileRunning(t *testing.T) {
	r, _, dir := newRunner(t)
	r.persistEvery = 10 * time.Millisecond
	release := make(chan struct{})
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		_, _ = run.Write([]byte("hello\n"))
		<-release
		return nil
	})
	defer close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec := readRecord(t, dir, j.ID)
		if rec.Output == "hello\n" && rec.Status == StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("output not persisted: %+v", rec)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSetPersists(t *testing.T) {
	r, _, dir := newRunner(t)
	set := make(chan struct{})
	release := make(chan struct{})
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		run.Set("preflight", map[string]any{"verdict": "ok"})
		close(set)
		<-release
		return nil
	})
	<-set
	rec := readRecord(t, dir, j.ID)
	if v, _ := rec.Result["preflight"].(map[string]any); v["verdict"] != "ok" {
		t.Errorf("result on disk: %+v", rec.Result)
	}
	// Copies do not share state.
	got, _ := r.Get(j.ID)
	got.Result["preflight"].(map[string]any)["verdict"] = "changed"
	again, _ := r.Get(j.ID)
	if again.Result["preflight"].(map[string]any)["verdict"] != "ok" {
		t.Error("Get returned shared state")
	}
	close(release)
	wait(t, r, j.ID)
}

func TestWriteFailureDoesNotStopJob(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs directory permissions to apply")
	}
	r, _, dir := newRunner(t)
	broken := make(chan struct{})
	set := make(chan struct{})
	fixed := make(chan struct{})
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		<-broken
		run.Set("a", 1) // the write fails: the directory is read-only
		_, _ = run.Write([]byte("more\n"))
		close(set)
		<-fixed
		return nil
	})
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	close(broken)
	<-set
	if rec := readRecord(t, dir, j.ID); rec.Result != nil {
		t.Errorf("write succeeded in a read-only directory: %+v", rec)
	}
	got, err := r.Get(j.ID)
	if err != nil || got.Result["a"] != float64(1) {
		t.Errorf("in-memory state: %+v %v", got, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	close(fixed)
	wait(t, r, j.ID)
	rec := readRecord(t, dir, j.ID)
	if rec.Status != StatusSucceeded || rec.Result["a"] != float64(1) {
		t.Errorf("final record: %+v", rec)
	}
}

func TestStartWriteFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs directory permissions to apply")
	}
	r, _, dir := newRunner(t)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	ran := make(chan struct{}, 1)
	if _, err := r.Start(Spec{}, func(context.Context, *Run) error { ran <- struct{}{}; return nil }); err == nil {
		t.Fatal("Start succeeded without a record")
	}
	select {
	case <-ran:
		t.Error("fn ran after a failed Start")
	default:
	}
	if jobs, total, _ := r.List(0, ""); total != 0 || len(jobs) != 0 {
		t.Errorf("listed: %d", total)
	}
}

func TestReload(t *testing.T) {
	r, c, dir := newRunner(t)
	j := start(t, r, Spec{Kind: KindPluginUninstall, Args: map[string]any{"name": "p"}, By: "bob"}, func(_ context.Context, run *Run) error {
		run.Logf("removed")
		run.Set("removed", true)
		return nil
	})
	want := wait(t, r, j.ID)
	r.Close(time.Second)
	if _, err := r.Start(Spec{}, func(context.Context, *Run) error { return nil }); err == nil {
		t.Error("Start after Close succeeded")
	}
	r.Close(time.Second) // idempotent

	r2 := openTest(t, dir, Options{Now: c.Now})
	got, err := r2.Get(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != want.Status || got.Output != want.Output || got.By != "bob" || got.Result["removed"] != true ||
		!got.StartedAt.Equal(want.StartedAt) || got.FinishedAt == nil || !got.FinishedAt.Equal(*want.FinishedAt) {
		t.Errorf("reloaded %+v\nwant %+v", got, want)
	}
}

func TestOpenMarksRunningFailed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jobs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "20261204-030000-abcd"
	rec := Job{ID: id, Kind: KindPluginInstall, Status: StatusRunning, StartedAt: t0.Add(-time.Hour), Output: "half\n"}
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	// Junk that must be skipped.
	_ = os.WriteFile(filepath.Join(dir, "20261204-030000-zzzz.json"), []byte("{not json"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "notes.json"), []byte("{}"), 0o600)
	other, _ := json.Marshal(Job{ID: "20261204-030000-0000", StartedAt: t0, Status: StatusSucceeded})
	_ = os.WriteFile(filepath.Join(dir, "20261204-030000-1111.json"), other, 0o600) // id mismatch

	c := &clock{t: t0}
	r := openTest(t, dir, Options{Now: c.Now})
	got, err := r.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusFailed || got.Error != stoppedReason || got.FinishedAt == nil || !got.FinishedAt.Equal(t0) || got.Output != "half\n" {
		t.Errorf("got %+v", got)
	}
	if disk := readRecord(t, dir, id); disk.Status != StatusFailed || disk.Error != stoppedReason {
		t.Errorf("on disk %+v", disk)
	}
	if _, total, _ := r.List(0, ""); total != 1 {
		t.Errorf("total %d, want 1", total)
	}
}

func TestPrune(t *testing.T) {
	r, c, dir := newRunner(t)
	old := start(t, r, Spec{}, func(context.Context, *Run) error { return nil })
	wait(t, r, old.ID)

	c.Add(6 * 24 * time.Hour)
	recent := start(t, r, Spec{}, func(context.Context, *Run) error { return nil })
	wait(t, r, recent.ID)

	release := make(chan struct{})
	running := start(t, r, Spec{}, func(context.Context, *Run) error { <-release; return nil })

	// A job ending prunes: old is 8 days old, recent 2.
	c.Add(2 * 24 * time.Hour)
	ender := start(t, r, Spec{}, func(context.Context, *Run) error { return nil })
	wait(t, r, ender.ID)
	if _, err := r.Get(old.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("old job: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, old.ID+".json")); !os.IsNotExist(err) {
		t.Errorf("old record still on disk: %v", err)
	}
	if _, err := r.Get(recent.ID); err != nil {
		t.Errorf("recent job: %v", err)
	}
	// Running jobs are never pruned, however old.
	c.Add(30 * 24 * time.Hour)
	ender2 := start(t, r, Spec{}, func(context.Context, *Run) error { return nil })
	wait(t, r, ender2.ID)
	if _, err := r.Get(running.ID); err != nil {
		t.Errorf("running job pruned: %v", err)
	}
	close(release)
	wait(t, r, running.ID)

	// Open prunes too.
	r.Close(time.Second)
	c.Add(8 * 24 * time.Hour)
	r2 := openTest(t, dir, Options{Now: c.Now})
	if _, total, _ := r2.List(0, ""); total != 0 {
		t.Errorf("after reopen %d jobs left", total)
	}
	// KeepDays option.
	c2 := &clock{t: t0}
	dir2 := filepath.Join(t.TempDir(), "jobs")
	r3 := openTest(t, dir2, Options{Now: c2.Now, KeepDays: 1})
	a := start(t, r3, Spec{}, func(context.Context, *Run) error { return nil })
	wait(t, r3, a.ID)
	c2.Add(25 * time.Hour)
	b := start(t, r3, Spec{}, func(context.Context, *Run) error { return nil })
	wait(t, r3, b.ID)
	if _, err := r3.Get(a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("KeepDays 1: %v", err)
	}
}

func TestList(t *testing.T) {
	r, c, _ := newRunner(t)
	var ids []string
	for i := range 4 {
		fail := i%2 == 1
		j := start(t, r, Spec{Kind: KindPluginInstall}, func(_ context.Context, run *Run) error {
			run.Logf("output %d", i)
			if fail {
				return errors.New("failed")
			}
			return nil
		})
		wait(t, r, j.ID)
		ids = append(ids, j.ID)
		c.Add(time.Second)
	}
	release := make(chan struct{})
	defer close(release)
	live := start(t, r, Spec{Kind: KindPluginUpdate}, func(_ context.Context, run *Run) error {
		_, _ = run.Write([]byte("live output"))
		<-release
		return nil
	})
	ids = append(ids, live.ID)

	jobs, total, err := r.List(0, "")
	if err != nil || total != 5 || len(jobs) != 5 {
		t.Fatalf("list all: %d %d %v", len(jobs), total, err)
	}
	for i, j := range jobs {
		if j.ID != ids[len(ids)-1-i] {
			t.Errorf("position %d: %s, want %s", i, j.ID, ids[len(ids)-1-i])
		}
		if j.Output != "" {
			t.Errorf("listed output %q", j.Output)
		}
	}
	jobs, total, _ = r.List(2, "")
	if total != 5 || len(jobs) != 2 || jobs[0].ID != live.ID {
		t.Errorf("limit: %d %d", len(jobs), total)
	}
	jobs, total, _ = r.List(1, StatusFailed)
	if total != 2 || len(jobs) != 1 || jobs[0].ID != ids[3] {
		t.Errorf("failed filter: %d %d", len(jobs), total)
	}
	jobs, total, _ = r.List(0, StatusRunning)
	if total != 1 || jobs[0].ID != live.ID || jobs[0].Status != StatusRunning {
		t.Errorf("running filter: %+v %d", jobs, total)
	}
	if _, total, _ = r.List(0, StatusRolledBack); total != 0 {
		t.Errorf("rolled_back total %d", total)
	}

	// Same second: ordered by id.
	c2 := &clock{t: t0}
	r2 := openTest(t, filepath.Join(t.TempDir(), "jobs"), Options{Now: c2.Now})
	for range 5 {
		wait(t, r2, start(t, r2, Spec{}, func(context.Context, *Run) error { return nil }).ID)
	}
	jobs, _, _ = r2.List(0, "")
	for i := 1; i < len(jobs); i++ {
		if jobs[i-1].ID < jobs[i].ID {
			t.Errorf("not ordered by id: %s before %s", jobs[i-1].ID, jobs[i].ID)
		}
	}
}

func TestGetNotFound(t *testing.T) {
	r, _, _ := newRunner(t)
	for _, id := range []string{"", "../etc/passwd", "20261204-040029-ABCD", "20261204-040029-abcd.json", "x"} {
		if _, err := r.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q): %v", id, err)
		}
	}
	if _, err := r.Get("20261204-040029-abcd"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}

func TestCloseCancelsAndMarksStuck(t *testing.T) {
	r, _, dir := newRunner(t)
	cancelled := make(chan struct{})
	cooperative := start(t, r, Spec{Exclusive: true}, func(ctx context.Context, run *Run) error {
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	})
	stuck := make(chan struct{})
	defer close(stuck)
	stubborn := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		<-stuck
		run.Set("late", true) // ignored: the job was already ended by Close
		return nil
	})

	r.Close(50 * time.Millisecond)
	select {
	case <-cancelled:
	default:
		t.Error("job context not cancelled by Close")
	}
	got, err := r.Get(cooperative.ID)
	if err != nil || got.Status != StatusFailed || got.Error != context.Canceled.Error() {
		t.Errorf("cooperative job: %+v %v", got, err)
	}
	got, err = r.Get(stubborn.ID)
	if err != nil || got.Status != StatusFailed || got.Error != stoppedReason {
		t.Errorf("stuck job: %+v %v", got, err)
	}
	if rec := readRecord(t, dir, stubborn.ID); rec.Status != StatusFailed || rec.Error != stoppedReason {
		t.Errorf("stuck record: %+v", rec)
	}
	if _, ok := r.Running(); ok {
		t.Error("Running after Close")
	}
	// Waiters on a stuck job are released.
	if got, _ := r.Wait(context.Background(), stubborn.ID, time.Hour); !got.Finished() {
		t.Error("Wait on a closed job still running")
	}
	var closedErr error
	if _, closedErr = r.Start(Spec{}, func(context.Context, *Run) error { return nil }); closedErr == nil {
		t.Error("Start after Close succeeded")
	}
}

func TestRunID(t *testing.T) {
	r, _, _ := newRunner(t)
	ids := make(chan string, 1)
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		ids <- run.ID()
		return nil
	})
	wait(t, r, j.ID)
	if got := <-ids; got != j.ID {
		t.Errorf("Run.ID %q, want %q", got, j.ID)
	}
}

func TestSetUnencodable(t *testing.T) {
	r, _, _ := newRunner(t)
	j := start(t, r, Spec{}, func(_ context.Context, run *Run) error {
		run.Set("ch", make(chan int))
		return nil
	})
	got := wait(t, r, j.ID)
	if got.Status != StatusSucceeded {
		t.Errorf("status %s", got.Status)
	}
	if s, _ := got.Result["ch"].(string); !strings.Contains(s, "cannot be recorded") {
		t.Errorf("result %+v", got.Result)
	}
	if _, err := r.Start(Spec{Args: map[string]any{"ch": make(chan int)}}, func(context.Context, *Run) error { return nil }); err == nil {
		t.Error("unencodable args accepted")
	}
}
