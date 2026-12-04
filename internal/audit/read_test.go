package audit

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadFiltersAndOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	l := open(t, Config{Path: path, MaxBytes: 300})
	rec := []struct{ tool, principal string }{
		{"set_accessory", "phone"}, {"restart_homebridge", "laptop"}, {"set_accessory", "laptop"},
		{"run_scene", "phone"}, {"set_accessory", "phone"}, {"restart_homebridge", "phone"},
	}
	for _, r := range rec {
		if err := l.Record(context.Background(), Entry{Tool: r.tool, Principal: r.principal, OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatal("test expects at least one rotation")
	}

	all, err := l.Read(Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(rec) {
		t.Fatalf("got %d entries, want %d", len(all), len(rec))
	}
	for i := 1; i < len(all); i++ {
		if !all[i-1].Time.After(all[i].Time) {
			t.Fatalf("not newest first at %d: %v then %v", i, all[i-1].Time, all[i].Time)
		}
	}

	tests := []struct {
		name   string
		filter Filter
		want   []string // tool/principal of results in order
	}{
		{"tool", Filter{Tool: "set_accessory"}, []string{"set_accessory/phone", "set_accessory/laptop", "set_accessory/phone"}},
		{"principal", Filter{Principal: "laptop"}, []string{"set_accessory/laptop", "restart_homebridge/laptop"}},
		{"both", Filter{Tool: "set_accessory", Principal: "phone"}, []string{"set_accessory/phone", "set_accessory/phone"}},
		{"limit", Filter{Limit: 2}, []string{"restart_homebridge/phone", "set_accessory/phone"}},
		// Times are base+1s … base+6s; Since is inclusive.
		{"since", Filter{Since: base.Add(5 * time.Second)}, []string{"restart_homebridge/phone", "set_accessory/phone"}},
		{"none", Filter{Tool: "nope"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Read(path, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, e := range got {
				names = append(names, e.Tool+"/"+e.Principal)
			}
			if len(names) != len(tc.want) {
				t.Fatalf("got %v, want %v", names, tc.want)
			}
			for i := range names {
				if names[i] != tc.want[i] {
					t.Fatalf("got %v, want %v", names, tc.want)
				}
			}
		})
	}
}

func TestReadSkipsMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	data := `{"ts":"2026-12-03T10:00:01Z","tool":"a","ok":true,"principal":"p","scope":"admin"}
not json
{"ts":"2026-12-03T10:00:02Z"
{}

{"ts":"2026-12-03T10:00:03Z","tool":"b","ok":false,"principal":"p","scope":"admin"}
{"ts":"2026-12-03T10:00:04Z","tool":"c"`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Tool != "b" || got[1].Tool != "a" {
		t.Fatalf("got %+v", got)
	}
}

func TestReadMissingLog(t *testing.T) {
	got, err := Read(filepath.Join(t.TempDir(), FileName), Filter{})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}
