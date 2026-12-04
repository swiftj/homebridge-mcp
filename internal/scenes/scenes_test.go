package scenes

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// acts builds n distinct valid actions.
func acts(n int) []Action {
	out := make([]Action, n)
	for i := range out {
		out[i] = Action{UniqueID: fmt.Sprintf("uid-%d", i), CharacteristicType: "On", Value: i%2 == 0}
	}
	return out
}

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "scenes.json")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s, path
}

func mustSave(t *testing.T, s *Store, name string, a []Action) Scene {
	t.Helper()
	sc, _, err := s.Save(name, a)
	if err != nil {
		t.Fatalf("Save(%q): %v", name, err)
	}
	return sc
}

func TestSlug(t *testing.T) {
	long := strings.Repeat("abcdefghi ", 10) // 100 characters
	tests := []struct{ name, want string }{
		{"Movie Night", "movie-night"},
		{"  Good  Morning!! ", "good-morning"},
		{"Café au lait", "caf-au-lait"},
		{"日本", "scene"},
		{"", "scene"},
		{"---", "scene"},
		{"Movie Night 2", "movie-night-2"},
		{"Movie Night 1", "movie-night1"},
		{"Party 2024", "party2024"},
		{"Room 007", "room007"},
		{"2024", "2024"},
		{"A-1-0", "a-10"},
		{"A 0 0", "a00"},
		{strings.Repeat("x", 60), strings.Repeat("x", 48)},
	}
	for _, tt := range tests {
		if got := Slug(tt.name); got != tt.want {
			t.Errorf("Slug(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
	got := Slug(long)
	if len(got) > maxSlugLen || strings.HasSuffix(got, "-") || !strings.HasPrefix(got, "abcdefghi-abcdefghi") {
		t.Errorf("Slug(long) = %q (%d chars)", got, len(got))
	}
	if got != "abcdefghi-abcdefghi-abcdefghi-abcdefghi" {
		t.Errorf("Slug(long) = %q, want a cut at a '-' boundary", got)
	}
	// Every slug is a valid id.
	for _, name := range []string{"Movie Night", long, "Party 2024", "x 1", "a 0 0", "x 999", "x 1000", "日本", "Hall-Way 3", strings.Repeat("ab ", 30) + "5"} {
		if s := Slug(name); !ValidID(s) {
			t.Errorf("Slug(%q) = %q is not a valid id", name, s)
		}
	}
}

func TestValidID(t *testing.T) {
	tests := []struct {
		id   string
		want bool
	}{
		{"movie-night", true},
		{"movie-night-2", true},
		{"movie-night-999", true},
		{"scene", true},
		{"2024", true},
		{strings.Repeat("a", 48), true},
		{strings.Repeat("a", 48) + "-12", true},
		{"", false},
		{"Movie", false},
		{"a/b", false},
		{"-x", false},
		{"x-", false},
		{"x--y", false},
		{"movie-night-1", false},
		{"movie-night-0", false},
		{"movie-night-02", false},
		{"movie-night-1000", false},
		{strings.Repeat("a", 49), false},
		{strings.Repeat("a", 49) + "-2", false},
		{"café", false},
	}
	for _, tt := range tests {
		if got := ValidID(tt.id); got != tt.want {
			t.Errorf("ValidID(%q) = %v, want %v", tt.id, got, tt.want)
		}
	}
}

func TestCleanName(t *testing.T) {
	if got, err := CleanName("  Movie Night \t"); err != nil || got != "Movie Night" {
		t.Errorf("CleanName = %q, %v", got, err)
	}
	if _, err := CleanName(strings.Repeat("é", MaxNameLen)); err != nil {
		t.Errorf("64 characters refused: %v", err)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", MaxNameLen+1), "a\x00b", "a\nb", "\xff"} {
		if _, err := CleanName(bad); err == nil {
			t.Errorf("CleanName(%q) accepted", bad)
		}
	}
}

func TestValidateActions(t *testing.T) {
	long := strings.Repeat("x", maxKeyLen+1)
	tests := []struct {
		name    string
		actions []Action
		ok      bool
	}{
		{"one", acts(1), true},
		{"max", acts(MaxActions), true},
		{"none", nil, false},
		{"too many", acts(MaxActions + 1), false},
		{"empty uid", []Action{{"", "On", true}}, false},
		{"empty type", []Action{{"u", "", true}}, false},
		{"long uid", []Action{{long, "On", true}}, false},
		{"long type", []Action{{"u", long, true}}, false},
		{"control uid", []Action{{"u\n", "On", true}}, false},
		{"duplicate ignoring case", []Action{{"ABC", "On", true}, {"abc", "on", false}}, false},
		{"same uid other type", []Action{{"abc", "On", true}, {"abc", "Brightness", 5}}, true},
		{"string max", []Action{{"u", "Name", strings.Repeat("s", MaxStringValue)}}, true},
		{"string too long", []Action{{"u", "Name", strings.Repeat("s", MaxStringValue+1)}}, false},
		{"int", []Action{{"u", "Brightness", 50}}, true},
		{"int64", []Action{{"u", "Brightness", int64(50)}}, true},
		{"float32", []Action{{"u", "Brightness", float32(0.5)}}, true},
		{"json.Number", []Action{{"u", "Brightness", json.Number("12.5")}}, true},
		{"bad json.Number", []Action{{"u", "Brightness", json.Number("x")}}, false},
		{"nil", []Action{{"u", "On", nil}}, false},
		{"map", []Action{{"u", "On", map[string]any{"a": 1}}}, false},
		{"slice", []Action{{"u", "On", []any{1}}}, false},
		{"NaN", []Action{{"u", "On", math.NaN()}}, false},
		{"Inf", []Action{{"u", "On", math.Inf(1)}}, false},
		{"huge json.Number", []Action{{"u", "On", json.Number("1e400")}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateActions(tt.actions)
			if (err == nil) != tt.ok {
				t.Errorf("ValidateActions: err = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

func TestSame(t *testing.T) {
	a := &Scene{ID: "x", Name: "X", Actions: []Action{{"u", "Brightness", 1}}}
	b := &Scene{ID: "x", Name: "X", Actions: []Action{{"u", "Brightness", 1.0}}, LastRun: &LastRun{OK: true}}
	c := &Scene{ID: "x", Name: "X", Actions: []Action{{"u", "Brightness", json.Number("1.0")}}}
	if !Same(a, b) || !Same(a, c) || !Same(nil, nil) {
		t.Error("Same: equal scenes differ")
	}
	d := &Scene{ID: "x", Name: "X", Actions: []Action{{"u", "Brightness", 2}}}
	e := &Scene{ID: "x", Name: "x", Actions: []Action{{"u", "Brightness", 1}}}
	f := &Scene{ID: "x", Name: "X", Actions: []Action{{"u", "Brightness", "1"}}}
	for _, other := range []*Scene{d, e, f, nil} {
		if Same(a, other) {
			t.Errorf("Same(a, %+v) = true", other)
		}
	}
}

func TestEncodeDecode(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 30, 0, 123, time.FixedZone("X", 3600))
	in := &Scene{
		ID:   "movie-night",
		Name: "Movie Night",
		Actions: []Action{
			{"u1", "On", true},
			{"u2", "Brightness", 30},
			{"u3", "Name", "lamp"},
			{"u4", "Hue", json.Number("12.5")},
		},
		LastRun: &LastRun{At: at, OK: true, Trigger: TriggerManual},
	}
	data := Encode(in)
	if !strings.Contains(string(data), `"schedules":[]`) {
		t.Errorf("Encode: no empty schedules: %s", data)
	}
	out, err := Decode(data)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !Same(in, out) {
		t.Errorf("round trip changed the scene: %+v", out)
	}
	if !out.LastRun.At.Equal(at) || out.LastRun.Trigger != TriggerManual || !out.LastRun.OK {
		t.Errorf("LastRun = %+v", out.LastRun)
	}
	if out.Actions[1].Value != 30.0 || out.Actions[3].Value != 12.5 {
		t.Errorf("values not float64: %#v", out.Actions)
	}
	// Decode(Encode(x)) is stable.
	again, err := Decode(Encode(out))
	if err != nil || !reflect.DeepEqual(again, out) {
		t.Errorf("second round trip: %+v, %v", again, err)
	}

	if sc, err := Decode([]byte("null")); sc != nil || err != nil {
		t.Errorf("Decode(null) = %v, %v", sc, err)
	}
	if string(Encode(nil)) != "null" {
		t.Errorf("Encode(nil) = %s", Encode(nil))
	}
	for _, bad := range []string{
		`{`,
		`{"id":"Bad","name":"x","actions":[{"uniqueId":"u","characteristicType":"On","value":true}]}`,
		`{"id":"x","name":" x","actions":[{"uniqueId":"u","characteristicType":"On","value":true}]}`,
		`{"id":"x","name":"x","actions":[]}`,
		`{"id":"x","name":"x","actions":[{"uniqueId":"u","characteristicType":"On","value":null}]}`,
		`{"id":"x","name":"x","actions":[{"uniqueId":"u","characteristicType":"On","value":{}}]}`,
		`{"id":"x","name":"x","actions":[{"uniqueId":"u","characteristicType":"On","value":true}]} x`,
	} {
		if _, err := Decode([]byte(bad)); err == nil {
			t.Errorf("Decode(%s) accepted", bad)
		}
	}
}

func TestOpenMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	path := filepath.Join(dir, "scenes.json")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if l := s.List(); len(l) != 0 {
		t.Errorf("List = %v", l)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != dirMode {
		t.Errorf("directory: %v, %v", fi, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("file written at open: %v", err)
	}
	if _, err := Open("relative/scenes.json"); err == nil {
		t.Error("relative path accepted")
	}
}

func TestSaveListFindGet(t *testing.T) {
	s, path := openTemp(t)
	mn := mustSave(t, s, "  Movie Night ", []Action{{"u1", "On", true}, {"u2", "Brightness", 40}})
	if mn.ID != "movie-night" || mn.Name != "Movie Night" || mn.LastRun != nil || mn.Schedules == nil || len(mn.Schedules) != 0 {
		t.Errorf("saved = %+v", mn)
	}
	if mn.Actions[1].Value != 40.0 {
		t.Errorf("value not normalised: %#v", mn.Actions[1].Value)
	}
	mustSave(t, s, "away", acts(2))
	mustSave(t, s, "Bedtime", acts(3))

	var names []string
	for _, sc := range s.List() {
		names = append(names, sc.Name)
		if sc.Schedules == nil {
			t.Errorf("%s: nil schedules", sc.ID)
		}
	}
	if want := []string{"away", "Bedtime", "Movie Night"}; !reflect.DeepEqual(names, want) {
		t.Errorf("List names = %v, want %v", names, want)
	}

	for _, ref := range []string{"movie-night", "MOVIE-NIGHT", " movie night ", "Movie Night"} {
		if sc, ok := s.Find(ref); !ok || sc.ID != "movie-night" {
			t.Errorf("Find(%q) = %v, %v", ref, sc.ID, ok)
		}
	}
	for _, ref := range []string{"", "movie", "nope"} {
		if _, ok := s.Find(ref); ok {
			t.Errorf("Find(%q) found something", ref)
		}
	}
	if sc, ok := s.Get("movie-night"); !ok || !Same(&sc, &mn) {
		t.Errorf("Get = %+v, %v", sc, ok)
	}
	if _, ok := s.Get("Movie-Night"); ok {
		t.Error("Get is not exact")
	}

	// Copies: mutating what was returned changes nothing.
	got, _ := s.Get("movie-night")
	got.Actions[0].Value = false
	got.Name = "changed"
	l := s.List()
	l[2].Actions[0].UniqueID = "zzz"
	if again, _ := s.Get("movie-night"); !Same(&again, &mn) {
		t.Errorf("store changed through a copy: %+v", again)
	}

	// The file.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), "}\n") || !strings.Contains(string(data), "\n  \"scenes\": [") {
		t.Errorf("file not pretty-printed with a trailing newline:\n%s", data)
	}
	var f struct {
		Version int               `json:"version"`
		Scenes  []json.RawMessage `json:"scenes"`
	}
	if err := json.Unmarshal(data, &f); err != nil || f.Version != 1 || len(f.Scenes) != 3 {
		t.Fatalf("file: %+v, %v", f, err)
	}
	if !strings.Contains(string(f.Scenes[0]), `"name": "away"`) || !strings.Contains(string(f.Scenes[0]), `"schedules": []`) {
		t.Errorf("first scene in file: %s", f.Scenes[0])
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != fileMode {
		t.Errorf("file mode %v", fi.Mode().Perm())
	}
}

func TestSaveUniqueIDsAndReplace(t *testing.T) {
	s, _ := openTemp(t)
	a := mustSave(t, s, "Movie Night", acts(1))
	b := mustSave(t, s, "movie-night", acts(2))
	if a.ID != "movie-night" || b.ID != "movie-night-2" {
		t.Fatalf("ids %q, %q", a.ID, b.ID)
	}
	if err := s.SetLastRun(a.ID, LastRun{At: time.Now(), OK: true, Trigger: TriggerManual}); err != nil {
		t.Fatal(err)
	}
	c, prev, err := s.Save("MOVIE NIGHT", acts(3))
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "movie-night" || c.Name != "MOVIE NIGHT" || len(c.Actions) != 3 || c.LastRun != nil {
		t.Errorf("replaced = %+v", c)
	}
	if prev == nil || prev.Name != "Movie Night" || len(prev.Actions) != 1 || prev.LastRun == nil {
		t.Errorf("previous = %+v", prev)
	}
	if len(s.List()) != 2 {
		t.Errorf("List has %d scenes", len(s.List()))
	}
	// A third scene with the same slug gets -3.
	d := mustSave(t, s, "Movie: Night", acts(1))
	if d.ID != "movie-night-3" {
		t.Errorf("third id %q", d.ID)
	}
	// Bad input changes nothing.
	if _, _, err := s.Save(" ", acts(1)); err == nil {
		t.Error("empty name accepted")
	}
	if _, _, err := s.Save("x", nil); err == nil {
		t.Error("no actions accepted")
	}
}

func TestSaveFull(t *testing.T) {
	s, _ := openTemp(t)
	for i := range MaxScenes {
		mustSave(t, s, fmt.Sprintf("scene %d", i), acts(1))
	}
	if _, _, err := s.Save("one more", acts(1)); !errors.Is(err, ErrFull) {
		t.Errorf("Save on a full store: %v", err)
	}
	// Replacing still works.
	if _, prev, err := s.Save("SCENE 5", acts(2)); err != nil || prev == nil {
		t.Errorf("replace on a full store: %v", err)
	}
}

func TestPut(t *testing.T) {
	s, _ := openTemp(t)
	a := mustSave(t, s, "Movie Night", acts(2))
	run := LastRun{At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), OK: false, Trigger: TriggerManual}
	if err := s.SetLastRun(a.ID, run); err != nil {
		t.Fatal(err)
	}
	old, _ := s.Get(a.ID)
	if _, err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	// Undo: re-add with the old id and LastRun.
	old.Schedules = nil
	if err := s.Put(old); err != nil {
		t.Fatalf("Put: %v", err)
	}
	back, ok := s.Get(a.ID)
	if !ok || !Same(&back, &old) || back.LastRun == nil || *back.LastRun != run || back.Schedules == nil {
		t.Errorf("after Put: %+v", back)
	}
	// Replace by id, renaming.
	old.Name = "Film Night"
	if err := s.Put(old); err != nil {
		t.Fatal(err)
	}
	if sc, _ := s.Get(a.ID); sc.Name != "Film Night" || len(s.List()) != 1 {
		t.Errorf("replace by id: %+v", s.List())
	}

	b := mustSave(t, s, "Away", acts(1))
	clash := b
	clash.ID = "other"
	clash.Name = "film night"
	if err := s.Put(clash); err == nil {
		t.Error("Put with a name used by another id accepted")
	}
	for _, bad := range []Scene{
		{ID: "Bad", Name: "x", Actions: acts(1)},
		{ID: "x", Name: " x ", Actions: acts(1)},
		{ID: "x", Name: "x"},
		{ID: "x", Name: "x", Actions: []Action{{"u", "On", nil}}},
	} {
		if err := s.Put(bad); err == nil {
			t.Errorf("Put(%+v) accepted", bad)
		}
	}
	if len(s.List()) != 2 {
		t.Errorf("rejected Put changed the store: %d scenes", len(s.List()))
	}
}

func TestPutFull(t *testing.T) {
	s, _ := openTemp(t)
	for i := range MaxScenes {
		mustSave(t, s, fmt.Sprintf("scene %d", i), acts(1))
	}
	err := s.Put(Scene{ID: "extra", Name: "Extra", Actions: acts(1)})
	if !errors.Is(err, ErrFull) {
		t.Errorf("Put on a full store: %v", err)
	}
	// Replacing an existing id is still allowed.
	sc, _ := s.Get("scene-5")
	sc.Actions = acts(3)
	if err := s.Put(sc); err != nil {
		t.Errorf("Put replacing on a full store: %v", err)
	}
}

func TestDeleteAndSetLastRun(t *testing.T) {
	s, _ := openTemp(t)
	a := mustSave(t, s, "Movie Night", acts(1))
	if err := s.SetLastRun("nope", LastRun{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetLastRun unknown: %v", err)
	}
	at := time.Now() // carries a monotonic reading and a local zone
	if err := s.SetLastRun(a.ID, LastRun{At: at, OK: true, Trigger: TriggerManual}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(a.ID)
	if got.LastRun == nil || !got.LastRun.At.Equal(at) || !got.LastRun.OK || got.LastRun.Trigger != TriggerManual {
		t.Errorf("LastRun = %+v", got.LastRun)
	}
	got.LastRun.OK = false
	if again, _ := s.Get(a.ID); !again.LastRun.OK {
		t.Error("LastRun shared with a copy")
	}
	del, err := s.Delete(a.ID)
	if err != nil || del.ID != a.ID || del.LastRun == nil {
		t.Errorf("Delete = %+v, %v", del, err)
	}
	if _, err := s.Delete(a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete: %v", err)
	}
	if err := s.SetLastRun(a.ID, LastRun{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetLastRun after delete: %v", err)
	}
}

func TestPersistence(t *testing.T) {
	s, path := openTemp(t)
	mustSave(t, s, "Movie Night", []Action{
		{"u1", "On", true},
		{"u2", "Brightness", 40},
		{"u3", "Hue", float32(0.1)},
		{"u4", "ColorTemperature", int64(300)},
		{"u5", "Name", "Lamp ü"},
		{"u6", "Saturation", json.Number("12.25")},
	})
	mustSave(t, s, "movie-night", acts(2))
	mustSave(t, s, "Away", acts(5))
	if err := s.SetLastRun("movie-night", LastRun{At: time.Now(), OK: true, Trigger: TriggerManual}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Scene{ID: "undo-1x", Name: "Restored", Actions: acts(1),
		LastRun: &LastRun{At: time.Date(2026, 3, 4, 5, 6, 7, 8, time.FixedZone("Y", -7200)), Trigger: "manual"}}); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if a, b := s.List(), r.List(); !reflect.DeepEqual(a, b) {
		t.Errorf("reopened store differs:\n%+v\n%+v", a, b)
	}
}

func TestOpenRefusesDamagedFiles(t *testing.T) {
	valid := `{"id":"a","name":"A","actions":[{"uniqueId":"u","characteristicType":"On","value":true}],"schedules":[],"lastRun":null}`
	tests := map[string]string{
		"bad json":        `{"version":1,"scenes":[`,
		"empty":           ``,
		"version 2":       `{"version":2,"scenes":[]}`,
		"no version":      `{"scenes":[]}`,
		"duplicate ids":   `{"version":1,"scenes":[` + valid + `,` + strings.Replace(valid, `"A"`, `"B"`, 1) + `]}`,
		"duplicate names": `{"version":1,"scenes":[` + valid + `,` + strings.Replace(valid, `"id":"a"`, `"id":"b"`, 1) + `]}`,
		"invalid action":  `{"version":1,"scenes":[` + strings.Replace(valid, `true`, `[1]`, 1) + `]}`,
		"invalid id":      `{"version":1,"scenes":[` + strings.Replace(valid, `"id":"a"`, `"id":"A B"`, 1) + `]}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "scenes.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(path); err == nil {
				t.Error("Open accepted a damaged file")
			}
		})
	}
	t.Run("valid", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "scenes.json")
		content := `{"version":1,"scenes":[` + valid + `]}`
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path)
		if err != nil || len(s.List()) != 1 {
			t.Errorf("Open valid: %v", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "real.json")
		if err := os.WriteFile(target, []byte(`{"version":1,"scenes":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "scenes.json")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil {
			t.Error("Open accepted a symbolic link")
		}
	})
	t.Run("directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "scenes.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err == nil {
			t.Error("Open accepted a directory")
		}
	})
	t.Run("oversize", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "scenes.json")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxFileSize + 1); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "larger") {
			t.Errorf("Open oversize: %v", err)
		}
	})
}

func TestOpenNarrowsMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scenes.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"scenes":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
}

func TestFailedWriteLeavesStoreUnchanged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	s, path := openTemp(t)
	a := mustSave(t, s, "Movie Night", acts(2))
	before := s.List()
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if _, _, err := s.Save("Away", acts(1)); err == nil {
		t.Error("Save succeeded in a read-only directory")
	}
	if _, _, err := s.Save("movie night", acts(4)); err == nil {
		t.Error("replacing Save succeeded in a read-only directory")
	}
	if err := s.Put(Scene{ID: "x", Name: "X", Actions: acts(1)}); err == nil {
		t.Error("Put succeeded in a read-only directory")
	}
	if _, err := s.Delete(a.ID); err == nil {
		t.Error("Delete succeeded in a read-only directory")
	}
	if err := s.SetLastRun(a.ID, LastRun{At: time.Now(), OK: true}); err == nil {
		t.Error("SetLastRun succeeded in a read-only directory")
	}
	if after := s.List(); !reflect.DeepEqual(before, after) {
		t.Errorf("store changed after failed writes:\n%+v\n%+v", before, after)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil || !reflect.DeepEqual(r.List(), before) {
		t.Errorf("file changed after failed writes: %v", err)
	}
}

func TestConcurrentUse(t *testing.T) {
	s, path := openTemp(t)
	const workers, rounds = 8, 10
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range rounds {
				sc, _, err := s.Save(fmt.Sprintf("worker %d scene %d", w, i%3), acts(1+i%4))
				if err != nil {
					t.Errorf("Save: %v", err)
					return
				}
				if err := s.SetLastRun(sc.ID, LastRun{At: time.Now(), OK: true, Trigger: TriggerManual}); err != nil {
					t.Errorf("SetLastRun: %v", err)
				}
				for _, x := range s.List() {
					x.Actions[0].Value = "mutated"
				}
				_, _ = s.Find(sc.Name)
			}
		})
	}
	wg.Wait()
	if n := len(s.List()); n != workers*3 {
		t.Errorf("%d scenes, want %d", n, workers*3)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.List(), s.List()) {
		t.Error("file differs from memory after concurrent use")
	}
}
