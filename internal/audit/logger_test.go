package audit

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
)

var base = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

// clock returns a Now func that advances one second per call.
func clock() func() time.Time {
	var mu sync.Mutex
	t := base
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		t = t.Add(time.Second)
		return t
	}
}

func open(t *testing.T, cfg Config) *Logger {
	t.Helper()
	if cfg.Path == "" {
		cfg.Path = filepath.Join(t.TempDir(), FileName)
	}
	if cfg.Now == nil {
		cfg.Now = clock()
	}
	l, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("invalid JSON line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRecordRedactsAndMasks(t *testing.T) {
	l := open(t, Config{})
	in := map[string]any{"name": "Hue", "config": map[string]any{"password": "hunter2"}}
	err := l.Record(context.Background(), Entry{
		Tool: "update_plugin_config", Args: in, OK: false,
		Error: "login failed: token=abc123 rejected", Principal: "laptop", Scope: "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if in["config"].(map[string]any)["password"] != "hunter2" {
		t.Fatal("Record changed the caller's arguments")
	}
	raw, _ := os.ReadFile(l.Path())
	for _, s := range []string{"hunter2", "abc123"} {
		if strings.Contains(string(raw), s) {
			t.Fatalf("secret %q written to the log: %s", s, raw)
		}
	}
	lines := readLines(t, l.Path())
	if len(lines) != 1 {
		t.Fatalf("got %d lines", len(lines))
	}
	m := lines[0]
	if m["ts"] != base.Add(time.Second).Format(time.RFC3339) {
		t.Errorf("ts = %v", m["ts"])
	}
	if m["error"] != "login failed: token="+hblog.Redacted+" rejected" {
		t.Errorf("error = %v", m["error"])
	}
	if m["tool"] != "update_plugin_config" || m["principal"] != "laptop" || m["scope"] != "admin" {
		t.Errorf("fields = %v", m)
	}
}

func TestRecordKeepsTimeInUTC(t *testing.T) {
	l := open(t, Config{})
	loc := time.FixedZone("X", 5*3600)
	at := time.Date(2026, 1, 2, 15, 0, 0, 0, loc)
	if err := l.Record(context.Background(), Entry{Tool: "t", Time: at}); err != nil {
		t.Fatal(err)
	}
	if got := readLines(t, l.Path())[0]["ts"]; got != "2026-01-02T10:00:00Z" {
		t.Fatalf("ts = %v", got)
	}
}

func TestTruncateError(t *testing.T) {
	short := strings.Repeat("é", MaxErrorRunes)
	if TruncateError(short) != short {
		t.Fatal("text at the limit should be unchanged")
	}
	long := strings.Repeat("é", MaxErrorRunes+50)
	got := TruncateError(long)
	if n := utf8.RuneCountInString(got); n != MaxErrorRunes {
		t.Fatalf("got %d runes", n)
	}
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Fatalf("bad truncation: %q", got[len(got)-10:])
	}
}

func TestRecordMasksBeforeTruncating(t *testing.T) {
	l := open(t, Config{})
	msg := strings.Repeat("x", 490) + " password=supersecretvalue"
	if err := l.Record(context.Background(), Entry{Tool: "t", Error: msg}); err != nil {
		t.Fatal(err)
	}
	got := readLines(t, l.Path())[0]["error"].(string)
	if strings.Contains(got, "supersec") {
		t.Fatalf("secret prefix survived truncation: %q", got[480:])
	}
	if utf8.RuneCountInString(got) != MaxErrorRunes {
		t.Fatalf("len = %d", utf8.RuneCountInString(got))
	}
}

func TestRotationKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	l := open(t, Config{Path: path, MaxBytes: 400, Keep: 2})
	const total = 40
	for i := range total {
		if err := l.Record(context.Background(), Entry{Tool: fmt.Sprintf("tool%02d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	names, _ := filepath.Glob(filepath.Join(dir, FileName+"*"))
	if len(names) != 3 {
		t.Fatalf("files = %v, want current + 2", names)
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatal("audit.jsonl.3 should not exist with Keep=2")
	}
	for _, n := range names {
		st, _ := os.Stat(n)
		if st.Size() > 400 {
			t.Errorf("%s is %d bytes, over MaxBytes", n, st.Size())
		}
		if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", n, st.Mode().Perm())
		}
	}
	got, err := Read(path, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || len(got) >= total {
		t.Fatalf("read %d entries", len(got))
	}
	// Newest first, contiguous, ending with the last write.
	for i, e := range got {
		if want := fmt.Sprintf("tool%02d", total-1-i); e.Tool != want {
			t.Fatalf("entry %d = %s, want %s", i, e.Tool, want)
		}
	}
}

func TestOversizedEntryStillWritten(t *testing.T) {
	l := open(t, Config{MaxBytes: 50})
	for range 2 {
		if err := l.Record(context.Background(), Entry{Tool: strings.Repeat("a", 100)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(readLines(t, l.Path())); n != 1 {
		t.Fatalf("current file has %d lines", n)
	}
	if n := len(readLines(t, l.Path()+".1")); n != 1 {
		t.Fatalf("rotated file has %d lines", n)
	}
}

func TestConcurrentRecord(t *testing.T) {
	l := open(t, Config{MaxBytes: 4096, Keep: 50})
	const workers, each = 8, 50
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				e := Entry{Tool: "set_accessory", Principal: fmt.Sprintf("p%d", w),
					Args: map[string]any{"i": i, "token": "x"}}
				if err := l.Record(context.Background(), e); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	count := 0
	names, _ := filepath.Glob(l.Path() + "*")
	for _, n := range names {
		count += len(readLines(t, n))
	}
	if count != workers*each {
		t.Fatalf("got %d lines, want %d", count, workers*each)
	}
}

func TestFileAndDirectoryModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, FileName)
	l := open(t, Config{Path: path})
	if err := l.Record(context.Background(), Entry{Tool: "t"}); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", st.Mode().Perm())
	}
	st, _ = os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", st.Mode().Perm())
	}

	// An existing file with loose permissions is tightened.
	loose := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(loose, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o644); err != nil {
		t.Fatal(err)
	}
	open(t, Config{Path: loose})
	st, _ = os.Stat(loose)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("existing file mode %v", st.Mode().Perm())
	}
}

func TestRecordAfterClose(t *testing.T) {
	l := open(t, Config{})
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Record(context.Background(), Entry{Tool: "t"}); err == nil {
		t.Fatal("Record after Close should fail")
	}
	if err := l.Close(); err != nil {
		t.Fatal("second Close should be a no-op")
	}
}

func TestOpenNeedsPath(t *testing.T) {
	if _, err := Open(Config{}); err == nil {
		t.Fatal("Open without a path should fail")
	}
}
