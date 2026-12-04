package changes

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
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

var t0 = time.Date(2026, 12, 4, 4, 0, 29, 123456789, time.UTC)

func openTest(t *testing.T, dir string, opts Options) *Store {
	t.Helper()
	s, err := Open(dir, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func newStore(t *testing.T) (*Store, *clock, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "changes")
	c := &clock{t: t0}
	return openTest(t, dir, Options{Now: c.Now}), c, dir
}

func record(t *testing.T, s *Store, e Entry, u *Undo) Entry {
	t.Helper()
	got, err := s.Record(e, u)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	return got
}

func ids(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

func TestRecordAndGet(t *testing.T) {
	s, _, dir := newStore(t)
	obj, err := hbconfig.ParseObject([]byte(`{"b":1,"a":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	in := Entry{
		ID:       "ignored",
		Tool:     "update_config",
		By:       "stdio",
		Summary:  "changed bridge",
		Kind:     KindConfig,
		Undoable: true,
		Changes: []hbconfig.Change{
			{Path: "bridge", Op: hbconfig.OpChange, Before: obj, After: "y"},
		},
		Diff:    "- a\n+ b\n",
		Details: map[string]any{"k": "v"},
	}
	got := record(t, s, in, nil)
	if !idPattern.MatchString(got.ID) {
		t.Errorf("ID = %q, not of the Record form", got.ID)
	}
	if want := "20261204-040029-"; got.ID[:len(want)] != want {
		t.Errorf("ID = %q, want prefix %q", got.ID, want)
	}
	if !got.Time.Equal(t0) || got.Time.Location() != time.UTC {
		t.Errorf("Time = %v, want %v UTC", got.Time, t0)
	}
	if got.Undoable {
		t.Error("Undoable = true without undo data")
	}

	e, err := s.Get(got.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if e.ID != got.ID || e.Tool != in.Tool || e.By != in.By || e.Summary != in.Summary ||
		e.Kind != KindConfig || e.Diff != in.Diff || !e.Time.Equal(t0) || e.Undoable {
		t.Errorf("Get = %+v", e)
	}
	if len(e.Changes) != 1 || e.Changes[0].Path != "bridge" {
		t.Fatalf("Changes = %+v", e.Changes)
	}
	if m, ok := e.Changes[0].Before.(map[string]any); !ok || m["a"] != "x" {
		t.Errorf("Changes[0].Before = %#v", e.Changes[0].Before)
	}
	if e.Details["k"] != "v" {
		t.Errorf("Details = %v", e.Details)
	}

	fi, err := os.Stat(filepath.Join(dir, got.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("entry mode = %v, want 0600", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, got.ID+".before.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("undo file without undo data: %v", err)
	}
	if _, err := s.UndoData(got.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("UndoData without undo data = %v, want ErrNotFound", err)
	}
}

func TestRecordKeepsGivenTime(t *testing.T) {
	s, _, _ := newStore(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	got := record(t, s, Entry{Tool: "t", Time: at}, nil)
	if !got.Time.Equal(at) || got.Time.Location() != time.UTC {
		t.Errorf("Time = %v", got.Time)
	}
	if want := "20260102-020405-"; got.ID[:len(want)] != want {
		t.Errorf("ID = %q, want prefix %q", got.ID, want)
	}
}

func TestListOrderingAndFilters(t *testing.T) {
	s, c, _ := newStore(t)
	var want []string // oldest first
	for i := range 6 {
		c.Set(t0.Add(time.Duration(i) * time.Minute))
		tool := "a"
		if i%2 == 1 {
			tool = "b"
		}
		want = append(want, record(t, s, Entry{Tool: tool}, nil).ID)
	}

	all, total, err := s.List(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 6 || len(all) != 6 {
		t.Fatalf("List = %d entries, total %d", len(all), total)
	}
	for i, e := range all {
		if e.ID != want[5-i] {
			t.Errorf("List[%d] = %s, want %s", i, e.ID, want[5-i])
		}
	}

	got, total, _ := s.List(Query{Limit: 2})
	if total != 6 || len(got) != 2 || got[0].ID != want[5] || got[1].ID != want[4] {
		t.Errorf("Limit 2: %v total %d", ids(got), total)
	}

	got, total, _ = s.List(Query{Tool: "b"})
	if total != 3 || len(got) != 3 || got[0].ID != want[5] || got[2].ID != want[1] {
		t.Errorf("Tool b: %v total %d", ids(got), total)
	}

	got, total, _ = s.List(Query{Since: t0.Add(3 * time.Minute)})
	if total != 3 || len(got) != 3 || got[2].ID != want[3] {
		t.Errorf("Since: %v total %d", ids(got), total)
	}

	got, total, _ = s.List(Query{Since: t0.Add(2 * time.Minute), Tool: "a", Limit: 1})
	if total != 2 || len(got) != 1 || got[0].ID != want[4] {
		t.Errorf("combined: %v total %d", ids(got), total)
	}

	got, total, _ = s.List(Query{Tool: "none"})
	if total != 0 || len(got) != 0 {
		t.Errorf("no match: %v total %d", ids(got), total)
	}
}

func TestListSameSecond(t *testing.T) {
	s, c, dir := newStore(t)
	var want []string
	for i := range 50 {
		c.Set(t0.Add(time.Duration(i) * time.Microsecond))
		want = append(want, record(t, s, Entry{Tool: "t"}, nil).ID)
	}
	check := func(s *Store) {
		t.Helper()
		got, total, err := s.List(Query{})
		if err != nil || total != 50 {
			t.Fatalf("List: total %d, %v", total, err)
		}
		for i, e := range got {
			if e.ID != want[49-i] {
				t.Fatalf("List[%d] = %s, want %s", i, e.ID, want[49-i])
			}
		}
	}
	check(s)
	check(openTest(t, dir, Options{Now: c.Now}))

	// A clock that does not move: recording order is kept.
	s2, _, _ := newStore(t)
	var order []string
	for range 10 {
		order = append(order, record(t, s2, Entry{}, nil).ID)
	}
	got, _, _ := s2.List(Query{})
	for i, e := range got {
		if e.ID != order[9-i] {
			t.Fatalf("fixed clock: List = %v, want reverse of %v", ids(got), order)
		}
	}

	// Identical times given by the caller fall back to id order.
	s3, _, _ := newStore(t)
	for range 10 {
		record(t, s3, Entry{Time: t0}, nil)
	}
	got, _, _ = s3.List(Query{})
	for i := 1; i < len(got); i++ {
		if !got[i].Time.Equal(t0) || got[i-1].ID <= got[i].ID {
			t.Errorf("same time not ordered by id descending: %v", ids(got))
			break
		}
	}
}

func TestUndoData(t *testing.T) {
	s, _, dir := newStore(t)
	u := &Undo{
		Before: []byte("{\n  \"bridge\": {\"pin\": \"031-45-154\"}\n}\n"),
		After:  []byte("{\"bridge\":{\"pin\":\"031-45-155\"},\"n\":1.50}"),
	}
	e := record(t, s, Entry{Tool: "t", Kind: KindConfig, Undoable: true}, u)
	if !e.Undoable {
		t.Error("Undoable forced false with undo data")
	}
	got, err := s.UndoData(e.ID)
	if err != nil {
		t.Fatalf("UndoData: %v", err)
	}
	if !bytes.Equal(got.Before, u.Before) || !bytes.Equal(got.After, u.After) {
		t.Errorf("UndoData = %q / %q", got.Before, got.After)
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{".json", ".before.json", ".after.json"} {
			fi, err := os.Stat(filepath.Join(dir, e.ID+name))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("%s mode = %v, want 0600", name, fi.Mode().Perm())
			}
		}
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("directory mode = %v, want 0700", fi.Mode().Perm())
		}
	}

	if err := os.Remove(filepath.Join(dir, e.ID+".after.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UndoData(e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("UndoData with a missing file = %v, want ErrNotFound", err)
	}
	if _, err := s.UndoData("20261204-040029-zzzz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("UndoData unknown = %v, want ErrNotFound", err)
	}
}

func TestMarkUndone(t *testing.T) {
	s, c, dir := newStore(t)
	a := record(t, s, Entry{Tool: "t", Undoable: true}, &Undo{Before: []byte("1"), After: []byte("2")})
	c.Set(t0.Add(time.Second))
	b := record(t, s, Entry{Tool: "undo_change", Undoes: a.ID}, nil)

	if err := s.MarkUndone("20261204-040029-zzzz", b.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v, want ErrNotFound", err)
	}
	if err := s.MarkUndone("../x", b.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("invalid id: %v, want ErrNotFound", err)
	}
	if err := s.MarkUndone(a.ID, "../x"); err == nil {
		t.Error("invalid undoneBy accepted")
	}
	if err := s.MarkUndone(a.ID, b.ID); err != nil {
		t.Fatalf("MarkUndone: %v", err)
	}
	if err := s.MarkUndone(a.ID, b.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("second MarkUndone = %v, want a refusal", err)
	}
	e, err := s.Get(a.ID)
	if err != nil || e.UndoneBy != b.ID || !e.Undoable {
		t.Errorf("Get after MarkUndone = %+v, %v", e, err)
	}
	// On disk too.
	e, err = openTest(t, dir, Options{Now: c.Now}).Get(a.ID)
	if err != nil || e.UndoneBy != b.ID {
		t.Errorf("reopened Get = %+v, %v", e, err)
	}
}

func TestPruning(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "changes")
	c := &clock{t: t0}
	s := openTest(t, dir, Options{Now: c.Now, KeepDays: 10, KeepCount: 3})

	// Two entries that will be old, with undo data.
	undo := &Undo{Before: []byte("b"), After: []byte("a")}
	o0 := record(t, s, Entry{Tool: "t"}, undo)
	c.Set(t0.Add(time.Hour))
	o1 := record(t, s, Entry{Tool: "t"}, undo)

	// 20 days later both are old, but they are among the newest 3: kept.
	c.Set(t0.Add(20 * 24 * time.Hour))
	n1 := record(t, s, Entry{Tool: "t"}, nil)
	if got, total, _ := s.List(Query{}); total != 3 {
		t.Fatalf("total = %d (%v), want 3 (old entries kept within the count)", total, ids(got))
	}

	// One more: o0 now has 3 newer entries and goes, with its undo files.
	n2 := record(t, s, Entry{Tool: "t"}, nil)
	got, total, _ := s.List(Query{})
	want := []string{n2.ID, n1.ID, o1.ID}
	if total != 3 || fmt.Sprint(ids(got)) != fmt.Sprint(want) {
		t.Fatalf("List = %v total %d, want %v", ids(got), total, want)
	}
	if _, err := s.Get(o0.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("pruned Get = %v, want ErrNotFound", err)
	}
	for _, suffix := range []string{".json", ".before.json", ".after.json"} {
		if _, err := os.Stat(filepath.Join(dir, o0.ID+suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("pruned file %s%s still there: %v", o0.ID, suffix, err)
		}
	}
	if _, err := s.UndoData(o1.ID); err != nil {
		t.Errorf("kept entry lost its undo data: %v", err)
	}

	// Recent entries are kept however many there are; o1 goes now.
	for range 10 {
		record(t, s, Entry{Tool: "t"}, nil)
	}
	_, total, _ = s.List(Query{})
	if total != 12 {
		t.Errorf("total = %d, want 12 (recent entries never pruned, old beyond count gone)", total)
	}
	if _, err := s.Get(o1.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("o1 Get = %v, want pruned", err)
	}
}

func TestPruneAtOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "changes")
	c := &clock{t: t0}
	s := openTest(t, dir, Options{Now: c.Now, KeepDays: 1, KeepCount: 1})
	a := record(t, s, Entry{}, &Undo{Before: []byte("b"), After: []byte("a")})
	c.Set(t0.Add(time.Minute))
	b := record(t, s, Entry{}, nil)

	// An orphaned undo file from a crash, old enough to go.
	orphan := filepath.Join(dir, "20261101-000000-abcd.before.json")
	if err := os.WriteFile(orphan, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.Set(t0.Add(3 * 24 * time.Hour))
	s = openTest(t, dir, Options{Now: c.Now, KeepDays: 1, KeepCount: 1})
	if _, err := s.Get(a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(a) after reopen = %v, want pruned", err)
	}
	if _, err := s.Get(b.ID); err != nil {
		t.Errorf("Get(b) = %v, want kept (within count)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, a.ID+".before.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("undo file of a pruned entry left: %v", err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old orphan left: %v", err)
	}
}

func TestCorruptEntrySkipped(t *testing.T) {
	s, c, dir := newStore(t)
	good := record(t, s, Entry{Tool: "t"}, nil)
	for name, data := range map[string]string{
		"20261204-040000-aaaa.json": "{not json",
		"20261204-040000-bbbb.json": `{"id":"20261204-040000-cccc","time":"2026-12-04T04:00:00Z"}`, // id mismatch
		"20261204-040000-dddd.json": `{"id":"20261204-040000-dddd"}`,                               // no time
		"notes.json":                `{}`,
		"20261204-040000-eeee.txt":  "x",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "20261204-040000-ffff.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir, Options{Now: c.Now})
	got, total, err := s.List(Query{})
	if err != nil || total != 1 || len(got) != 1 || got[0].ID != good.ID {
		t.Errorf("List = %v total %d, %v; want only %s", ids(got), total, err, good.ID)
	}
	if _, err := s.Get("20261204-040000-aaaa"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get corrupt = %v, want ErrNotFound", err)
	}
	// A new record never reuses the corrupt file's id.
	c.Set(time.Date(2026, 12, 4, 4, 0, 0, 0, time.UTC))
	for range 20 {
		e := record(t, s, Entry{}, nil)
		if e.ID == "20261204-040000-aaaa" {
			t.Fatal("reused the id of an unreadable entry")
		}
	}
}

func TestInvalidIDs(t *testing.T) {
	s, _, _ := newStore(t)
	for _, id := range []string{
		"", "../x", "..", "/etc/passwd", "20261204-040029-K3F9", "20261204-040029-k3f",
		"20261204-040029-k3f9x", "20261204-040029-k3f9/../../x", "20261204-040029-k3f9.before",
		"20261204-040029-k3f9\n",
	} {
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v, want ErrNotFound", id, err)
		}
		if _, err := s.UndoData(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("UndoData(%q) = %v, want ErrNotFound", id, err)
		}
		if err := s.MarkUndone(id, "20261204-040029-k3f9"); !errors.Is(err, ErrNotFound) {
			t.Errorf("MarkUndone(%q) = %v, want ErrNotFound", id, err)
		}
	}
}

func TestOpenRefuses(t *testing.T) {
	base := t.TempDir()
	if _, err := Open("relative/changes", Options{}); err == nil {
		t.Error("relative path accepted")
	}

	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(file, Options{}); err == nil {
		t.Error("regular file accepted")
	}

	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if _, err := Open(link, Options{}); err == nil {
		t.Error("symlink accepted")
	}
}

func TestOpenCreatesAndNarrows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes")
	}
	base := t.TempDir()
	dir := filepath.Join(base, "data", "changes")
	openTest(t, dir, Options{})
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("created %v", fi.Mode())
	}

	wide := filepath.Join(base, "wide")
	if err := os.Mkdir(wide, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o755); err != nil {
		t.Fatal(err)
	}
	openTest(t, wide, Options{})
	fi, err = os.Stat(wide)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("existing directory mode = %v, want 0700", fi.Mode().Perm())
	}
}

func TestReopen(t *testing.T) {
	s, c, dir := newStore(t)
	var want []string
	for i := range 3 {
		c.Set(t0.Add(time.Duration(i) * time.Second))
		want = append(want, record(t, s, Entry{Tool: fmt.Sprint(i), Summary: "s"}, nil).ID)
	}
	s2 := openTest(t, dir, Options{Now: c.Now})
	got, total, err := s2.List(Query{})
	if err != nil || total != 3 {
		t.Fatalf("List after reopen: %v total %d, %v", ids(got), total, err)
	}
	for i, e := range got {
		if e.ID != want[2-i] || e.Summary != "s" {
			t.Errorf("List[%d] = %+v", i, e)
		}
	}
	c.Set(t0.Add(time.Minute))
	e := record(t, s2, Entry{}, nil)
	if got, _, _ := s2.List(Query{Limit: 1}); len(got) != 1 || got[0].ID != e.ID {
		t.Errorf("newest after reopen = %v, want %s", ids(got), e.ID)
	}
}

func TestConcurrentRecord(t *testing.T) {
	s, _, dir := newStore(t) // every record in the same instant
	const n = 100
	var wg sync.WaitGroup
	results := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var u *Undo
			if i%2 == 0 {
				u = &Undo{Before: []byte(fmt.Sprint("b", i)), After: []byte(fmt.Sprint("a", i))}
			}
			e, err := s.Record(Entry{Tool: fmt.Sprint(i)}, u)
			results[i], errs[i] = e.ID, err
			_, _, _ = s.List(Query{Limit: 5})
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i, id := range results {
		if errs[i] != nil {
			t.Fatalf("Record %d: %v", i, errs[i])
		}
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
	_, total, _ := s.List(Query{})
	if total != n {
		t.Errorf("total = %d, want %d", total, n)
	}
	for i := 0; i < n; i += 2 {
		u, err := s.UndoData(results[i])
		if err != nil || string(u.Before) != fmt.Sprint("b", i) {
			t.Errorf("UndoData %d = %v, %v", i, u, err)
		}
	}
	_, total, _ = openTest(t, dir, Options{}).List(Query{})
	if total != n {
		t.Errorf("reopened total = %d, want %d", total, n)
	}
}
