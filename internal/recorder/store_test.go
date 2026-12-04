package recorder

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// day0 is midnight UTC of the test day.
var day0 = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

// fixedNow returns a Now func that always returns t.
func fixedNow(t time.Time) func() time.Time { return func() time.Time { return t } }

func newStore(t *testing.T, now time.Time) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "history"), StoreOptions{Now: fixedNow(now)})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func appendAll(t *testing.T, s *Store, recs ...Record) {
	t.Helper()
	if err := s.Append(recs...); err != nil {
		t.Fatal(err)
	}
}

func scanAll(t *testing.T, s Scanner, from, to time.Time) []Record {
	t.Helper()
	var out []Record
	if err := s.Scan(from, to, func(r Record) bool { out = append(out, r); return true }); err != nil {
		t.Fatal(err)
	}
	return out
}

func val(t time.Time, id, typ string, v any) Record {
	return Record{Time: t, Kind: KindValue, ID: id, Type: typ, Value: v}
}

func TestAppendScanAcrossDays(t *testing.T) {
	now := day0.Add(10 * time.Hour)
	s := newStore(t, now)
	recs := []Record{
		val(day0.Add(-time.Second), "a", "On", true),
		val(day0, "a", "On", false),
		val(day0.Add(12*time.Hour), "a", "Brightness", 42.5),
		val(day0.Add(24*time.Hour), "a", "Brightness", 50.0),
		{Kind: KindEvent, Event: EventRecorderStart}, // zero time: now
	}
	appendAll(t, s, recs...)

	for _, name := range []string{"2026-12-03.jsonl", "2026-12-04.jsonl", "2026-12-05.jsonl"} {
		fi, err := os.Stat(filepath.Join(s.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", name, fi.Mode().Perm())
		}
	}
	if fi, err := os.Stat(s.dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode: %v %v", fi.Mode().Perm(), err)
	}

	// [day0, day0+24h): the edges are from inclusive, to exclusive.
	got := scanAll(t, s, day0, day0.Add(24*time.Hour))
	if len(got) != 3 {
		t.Fatalf("got %d records: %+v", len(got), got)
	}
	if got[0].Value != false || !got[0].Time.Equal(day0) {
		t.Errorf("first: %+v", got[0])
	}
	if got[1].Value != 42.5 || got[1].Type != "Brightness" {
		t.Errorf("second: %+v", got[1])
	}
	if got[2].Event != EventRecorderStart || !got[2].Time.Equal(now) {
		t.Errorf("third: %+v", got[2])
	}

	all := scanAll(t, s, day0.Add(-48*time.Hour), day0.Add(48*time.Hour))
	if len(all) != 5 || all[0].Value != true {
		t.Fatalf("all: %+v", all)
	}

	// Stop early.
	n := 0
	if err := s.Scan(day0.Add(-48*time.Hour), day0.Add(48*time.Hour), func(Record) bool { n++; return n < 2 }); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("stop: %d calls", n)
	}

	// An empty or reversed window.
	if got := scanAll(t, s, day0, day0); len(got) != 0 {
		t.Errorf("empty window: %v", got)
	}
}

func TestScanSkipsTornAndBadLines(t *testing.T) {
	s := newStore(t, day0.Add(time.Hour))
	appendAll(t, s, val(day0.Add(time.Minute), "a", "x", 1.0))
	path := filepath.Join(s.dir, "2026-12-04.jsonl")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	// A bad line, an over-long line (more than the read buffer) and a torn
	// last line.
	long := `{"t":"2026-12-04T00:03:00Z","k":"log","d":{"text":"` + strings.Repeat("x", 200<<10) + `"}}`
	if _, err := f.WriteString("not json\n" + long + "\n" + `{"t":"2026-12-04T00:02:00Z","k":"va`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	if got := scanAll(t, s, day0, day0.Add(time.Hour)); len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	// The next append starts on a new line, so it survives the torn one.
	appendAll(t, s, val(day0.Add(5*time.Minute), "a", "x", 2.0))
	got := scanAll(t, s, day0, day0.Add(time.Hour))
	if len(got) != 2 || got[1].Value != 2.0 {
		t.Fatalf("after append: %+v", got)
	}
}

func TestScanDeliversOutOfOrder(t *testing.T) {
	s := newStore(t, day0.Add(time.Hour))
	appendAll(t, s, val(day0.Add(10*time.Minute), "a", "x", 1.0), val(day0.Add(5*time.Minute), "a", "x", 2.0))
	got := scanAll(t, s, day0, day0.Add(time.Hour))
	if len(got) != 2 || got[1].Value != 2.0 {
		t.Fatalf("got %+v", got)
	}
}

func TestAppendRefusesLongLines(t *testing.T) {
	s := newStore(t, day0.Add(time.Hour))
	big := Record{Time: day0, Kind: KindLog, Data: map[string]any{"text": strings.Repeat("y", 70<<10)}}
	err := s.Append(val(day0, "a", "x", 1.0), big, val(day0.Add(time.Second), "a", "x", 2.0))
	if err == nil || !strings.Contains(err.Error(), "record 1") {
		t.Fatalf("err = %v", err)
	}
	if got := scanAll(t, s, day0, day0.Add(time.Hour)); len(got) != 2 {
		t.Fatalf("got %d records", len(got))
	}
}

func TestPrune(t *testing.T) {
	now := day0.Add(10 * time.Hour) // 2026-12-04 10:00
	dir := filepath.Join(t.TempDir(), "h")
	s, err := OpenStore(dir, StoreOptions{Days: 2, Now: fixedNow(now)})
	if err != nil {
		t.Fatal(err)
	}
	if s.Days() != 2 {
		t.Fatalf("Days = %d", s.Days())
	}
	for d := -3; d <= 0; d++ {
		appendAll(t, s, val(day0.Add(time.Duration(d)*24*time.Hour+time.Hour), "a", "x", 1.0))
	}
	for _, name := range []string{"notes.txt", "2026-11-01.json", "2026-13-01.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Prune(); err != nil {
		t.Fatal(err)
	}
	// Cutoff 2026-12-02 10:00: 12-01 (ends 12-02 00:00) goes, 12-02 stays.
	var names []string
	des, _ := os.ReadDir(dir)
	for _, de := range des {
		names = append(names, de.Name())
	}
	want := "2026-11-01.json 2026-12-02.jsonl 2026-12-03.jsonl 2026-12-04.jsonl 2026-13-01.jsonl notes.txt"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("after prune: %s", got)
	}

	def := newStore(t, now)
	if def.Days() != 7 {
		t.Errorf("default Days = %d", def.Days())
	}
}

func TestOpenStoreRefuses(t *testing.T) {
	if _, err := OpenStore("relative/history", StoreOptions{}); err == nil {
		t.Error("relative path accepted")
	}
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(link, StoreOptions{}); err == nil {
		t.Error("symlink accepted")
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(file, StoreOptions{}); err == nil {
		t.Error("file accepted")
	}
	// A wide existing directory is narrowed; a nested one is created.
	wide := filepath.Join(base, "wide")
	if err := os.Mkdir(wide, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(wide, StoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(wide); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if _, err := OpenStore(filepath.Join(base, "a", "b", "c"), StoreOptions{}); err != nil {
		t.Fatal(err)
	}
	// A day file that is a symlink is neither written nor read.
	s, err := OpenStore(real, StoreOptions{Now: fixedNow(day0)})
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target")
	if err := os.WriteFile(target, []byte(`{"t":"2026-12-04T00:00:00Z","k":"value","id":"a","c":"x","v":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(real, "2026-12-04.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(val(day0, "a", "x", 2.0)); err == nil {
		t.Error("append through a symlink")
	}
	if got := scanAll(t, s, day0, day0.Add(time.Hour)); len(got) != 0 {
		t.Errorf("read through a symlink: %v", got)
	}
}

func TestConcurrentAppend(t *testing.T) {
	s := newStore(t, day0.Add(time.Hour))
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 100 {
				if err := s.Append(val(day0.Add(time.Duration(i)*time.Second), fmt.Sprint(g), "x", float64(i))); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if got := scanAll(t, s, day0, day0.Add(time.Hour)); len(got) != 800 {
		t.Fatalf("got %d records", len(got))
	}
}

// TestScanMemoryBounded writes 7 days of 50k records and checks that a scan
// of all of them does not hold the files in memory.
func TestScanMemoryBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("writes about 50 MB")
	}
	const days, perDay = 7, 50_000
	now := day0.Add(12 * time.Hour)
	s := newStore(t, now)
	id := strings.Repeat("0123456789abcdef", 4)
	batch := make([]Record, 0, 5000)
	for d := range days {
		start := day0.Add(time.Duration(d-days+1) * 24 * time.Hour)
		step := 24 * time.Hour / perDay
		for i := range perDay {
			batch = append(batch, val(start.Add(time.Duration(i)*step), id, "CurrentTemperature", float64(i%300)/10))
			if len(batch) == cap(batch) {
				appendAll(t, s, batch...)
				batch = batch[:0]
			}
		}
	}
	appendAll(t, s, batch...)

	var total int64
	files, _ := s.dayFiles()
	for _, f := range files {
		fi, err := os.Stat(filepath.Join(s.dir, f.name))
		if err != nil {
			t.Fatal(err)
		}
		total += fi.Size()
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	base, peak := ms.HeapAlloc, ms.HeapAlloc
	n := 0
	err := s.Scan(day0.Add(-8*24*time.Hour), day0.Add(48*time.Hour), func(Record) bool {
		n++
		if n%10_000 == 0 {
			runtime.ReadMemStats(&ms)
			peak = max(peak, ms.HeapAlloc)
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != days*perDay {
		t.Fatalf("scanned %d records", n)
	}
	grew := int64(peak) - int64(base)
	t.Logf("files %d MB, heap growth during scan %d KB", total>>20, grew>>10)
	if grew > 16<<20 || grew > total/2 {
		t.Errorf("heap grew by %d bytes scanning %d bytes of files", grew, total)
	}
}
