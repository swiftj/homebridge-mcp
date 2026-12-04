package hblog

import (
	"strings"
	"testing"
	"time"
)

// berlin is a fixed zone standing in for the Homebridge server's local time,
// so the tests do not depend on the machine running them.
var berlin = time.FixedZone("CET", 3600)

func TestParseTimestamp(t *testing.T) {
	at := func(y int, mo time.Month, d, h, mi, s int) time.Time {
		return time.Date(y, mo, d, h, mi, s, 0, berlin)
	}
	tests := []struct {
		name string
		in   string
		want time.Time
		ok   bool
	}{
		{"en-US PM", "10/4/2026, 8:00:00 PM", at(2026, 10, 4, 20, 0, 0), true},
		{"en-US AM", "10/4/2026, 8:05:09 AM", at(2026, 10, 4, 8, 5, 9), true},
		{"en-US 12 AM is midnight", "1/2/2026, 12:30:00 AM", at(2026, 1, 2, 0, 30, 0), true},
		{"en-US 12 PM is noon", "1/2/2026, 12:30:00 PM", at(2026, 1, 2, 12, 30, 0), true},
		{"lowercase pm no space", "1/2/2026, 1:00:00pm", at(2026, 1, 2, 13, 0, 0), true},
		{"month first when ambiguous", "04/10/2026, 20:00:00", at(2026, 4, 10, 20, 0, 0), true},
		{"day first when first > 12", "14/10/2026, 20:00:00", at(2026, 10, 14, 20, 0, 0), true},
		{"german dotted", "4.10.2026, 20:00:00", at(2026, 10, 4, 20, 0, 0), true},
		{"german dotted no comma", "04.10.2026 20:00:00", at(2026, 10, 4, 20, 0, 0), true},
		{"two-digit year", "10/4/26, 8:00 PM", at(2026, 10, 4, 20, 0, 0), true},
		{"no seconds", "10/4/2026, 20:15", at(2026, 10, 4, 20, 15, 0), true},
		{"iso space", "2026-10-04 20:00:00", at(2026, 10, 4, 20, 0, 0), true},
		{"iso T", "2026-10-04T20:00:01", at(2026, 10, 4, 20, 0, 1), true},
		{"iso comma no seconds", "2026-10-04, 20:00", at(2026, 10, 4, 20, 0, 0), true},
		{"fallback zoned", "Sun, 04 Oct 2026 18:00:00 +0000", time.Date(2026, 10, 4, 18, 0, 0, 0, time.UTC), true},
		{"mixed separators rejected", "10/4.2026, 20:00:00", time.Time{}, false},
		{"garbage", "not a date", time.Time{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseTimestamp(tt.in, berlin)
			if ok != tt.ok || !got.Equal(tt.want) {
				t.Errorf("parseTimestamp(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.ok)
			}
			if ok && got.Location() != berlin {
				t.Errorf("parseTimestamp(%q) location = %v, want %v", tt.in, got.Location(), berlin)
			}
		})
	}
}

func TestParseLinesLevels(t *testing.T) {
	tests := []struct {
		name string
		line string
		want Level
	}{
		{"red", "[10/4/2026, 8:00:00 PM] [Hue] \x1b[31mbridge offline\x1b[39m", LevelError},
		{"bright red", "[10/4/2026, 8:00:00 PM] \x1b[91mboom\x1b[39m", LevelError},
		{"yellow", "[10/4/2026, 8:00:00 PM] [Hue] \x1b[33mslow\x1b[39m", LevelWarn},
		{"combined codes", "[10/4/2026, 8:00:00 PM] \x1b[1;93mslow\x1b[0m", LevelWarn},
		{"grey", "[10/4/2026, 8:00:00 PM] [Hue] \x1b[90mpoll\x1b[39m", LevelDebug},
		{"dim", "[10/4/2026, 8:00:00 PM] \x1b[2mpoll\x1b[22m", LevelDebug},
		{"colour beats words", "[10/4/2026, 8:00:00 PM] \x1b[33mrequest failed, retrying\x1b[39m", LevelWarn},
		{"cyan prefix is not a level", "[10/4/2026, 8:00:00 PM] \x1b[36m[Hue]\x1b[39m started", LevelInfo},
		{"word error", "[10/4/2026, 8:00:00 PM] [Hue] Error: socket hang up", LevelError},
		{"word failed", "[10/4/2026, 8:00:00 PM] [Hue] request failed", LevelError},
		{"word exception", "[10/4/2026, 8:00:00 PM] Unhandled exception", LevelError},
		{"marker E", "[10/4/2026, 8:00:00 PM] [Hue] [e] something", LevelError},
		{"word warning", "[10/4/2026, 8:00:00 PM] [Hue] Warning: slow", LevelWarn},
		{"word deprecated", "[10/4/2026, 8:00:00 PM] option is deprecated", LevelWarn},
		{"marker W", "[10/4/2026, 8:00:00 PM] [Hue] [W] something", LevelWarn},
		{"word debug", "[10/4/2026, 8:00:00 PM] [Hue] debug: polling", LevelDebug},
		{"marker debug", "[10/4/2026, 8:00:00 PM] [Hue] [DEBUG] polling", LevelDebug},
		{"errors is not error", "[10/4/2026, 8:00:00 PM] no errors found", LevelInfo},
		{"info", "[10/4/2026, 8:00:00 PM] [Hue] Light on", LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseLines([]string{tt.line}, berlin)
			if len(got) != 1 || got[0].Level != tt.want {
				t.Errorf("level of %q = %+v, want %s", tt.line, got, tt.want)
			}
		})
	}
}

func TestParseLines(t *testing.T) {
	t1 := time.Date(2026, 10, 4, 20, 0, 0, 0, berlin)
	t2 := time.Date(2026, 10, 4, 20, 0, 5, 0, berlin)
	raw := []string{
		"orphan before any timestamp",
		"[10/4/2026, 8:00:00 PM] [Hue] \x1b[31mError: request failed\x1b[39m",
		"    at Socket.emit (node:events:1)",
		"",
		"\x1b[33m    a coloured continuation\x1b[39m",
		"[10/4/2026, 8:00:05 PM] Homebridge started",
		"[not a timestamp] [Hue] wrapped text",
	}
	want := []Entry{
		{Text: "orphan before any timestamp", Level: LevelInfo},
		{Text: "[10/4/2026, 8:00:00 PM] [Hue] Error: request failed", Time: t1, Level: LevelError, Prefix: "Hue"},
		{Text: "    at Socket.emit (node:events:1)", Time: t1, Level: LevelError, Prefix: "Hue"},
		{Text: "", Time: t1, Level: LevelError, Prefix: "Hue"},
		{Text: "    a coloured continuation", Time: t1, Level: LevelWarn, Prefix: "Hue"},
		{Text: "[10/4/2026, 8:00:05 PM] Homebridge started", Time: t2, Level: LevelInfo},
		{Text: "[not a timestamp] [Hue] wrapped text", Time: t2, Level: LevelInfo},
	}
	got := ParseLines(raw, berlin)
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Text != w.Text || !g.Time.Equal(w.Time) || g.Level != w.Level || g.Prefix != w.Prefix {
			t.Errorf("entry %d:\n got  %+v\n want %+v", i, g, w)
		}
	}
	// A coloured continuation changes only its own level, not the next line's.
	more := ParseLines([]string{raw[1], raw[4], raw[2]}, berlin)
	if more[2].Level != LevelError {
		t.Errorf("line after coloured continuation has level %s, want error", more[2].Level)
	}
}

func TestParseLinesNilLocation(t *testing.T) {
	got := ParseLines([]string{"[2026-10-04 20:00:00] hi"}, nil)
	if want := time.Date(2026, 10, 4, 20, 0, 0, 0, time.Local); !got[0].Time.Equal(want) {
		t.Errorf("time = %v, want %v", got[0].Time, want)
	}
}

func TestParseLinesFromLines(t *testing.T) {
	text := "partial line\r\n[10/4/2026, 8:00:00 PM] [Hue] on\r\n[10/4/2026, 8:00:01 PM] [Hue] off\r\n"
	got := ParseLines(Lines(text, true), berlin)
	if len(got) != 2 || got[0].Text != "[10/4/2026, 8:00:00 PM] [Hue] on" || got[1].Prefix != "Hue" {
		t.Errorf("got %+v", got)
	}
}

func TestLevels(t *testing.T) {
	order := []Level{LevelDebug, LevelInfo, LevelWarn, LevelError}
	for i, l := range order {
		for j, minimum := range order {
			if got, want := AtLeast(l, minimum), i >= j; got != want {
				t.Errorf("AtLeast(%s, %s) = %v, want %v", l, minimum, got, want)
			}
		}
	}
	if AtLeast("bogus", LevelDebug) {
		t.Error("unknown level passed a debug minimum")
	}
	if !AtLeast(LevelDebug, "bogus") {
		t.Error("unknown minimum should let debug through")
	}

	parse := []struct {
		in      string
		want    Level
		wantErr bool
	}{
		{"error", LevelError, false},
		{"WARN", LevelWarn, false},
		{" Info ", LevelInfo, false},
		{"debug", LevelDebug, false},
		{"warning", "", true},
		{"", "", true},
	}
	for _, tt := range parse {
		got, err := ParseLevel(tt.in)
		if got != tt.want || (err != nil) != tt.wantErr {
			t.Errorf("ParseLevel(%q) = %q, %v; want %q, err %v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestParseTimeBound(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 0, 0, 0, time.UTC)
	tests := []struct {
		in   string
		want time.Time
	}{
		{"30s", now.Add(-30 * time.Second)},
		{"30m", now.Add(-30 * time.Minute)},
		{"1h", now.Add(-time.Hour)},
		{"2d", now.Add(-48 * time.Hour)},
		{"1w", now.Add(-7 * 24 * time.Hour)},
		{"1.5h", now.Add(-90 * time.Minute)},
		{" 2 H ago ", now.Add(-2 * time.Hour)},
		{"10mago", now.Add(-10 * time.Minute)},
		{"2026-10-04T18:00:00Z", time.Date(2026, 10, 4, 18, 0, 0, 0, time.UTC)},
		{"2026-10-04T18:00:00.5+02:00", time.Date(2026, 10, 4, 16, 0, 0, 500_000_000, time.UTC)},
		{"2026-10-04T18:00Z", time.Date(2026, 10, 4, 18, 0, 0, 0, time.UTC)},
		{"2026-10-04T18:00:00", time.Date(2026, 10, 4, 18, 0, 0, 0, berlin)},
		{"2026-10-04T18:00", time.Date(2026, 10, 4, 18, 0, 0, 0, berlin)},
		{"2026-10-04 18:00:30", time.Date(2026, 10, 4, 18, 0, 30, 0, berlin)},
		{"2026-10-04 18:00", time.Date(2026, 10, 4, 18, 0, 0, 0, berlin)},
		{"2026-10-04", time.Date(2026, 10, 4, 0, 0, 0, 0, berlin)},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseTimeBound(tt.in, now, berlin)
			if err != nil || !got.Equal(tt.want) {
				t.Errorf("ParseTimeBound(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestParseTimeBoundErrors(t *testing.T) {
	now := time.Date(2026, 10, 4, 18, 0, 0, 0, time.UTC)
	for _, in := range []string{"", "yesterday", "5y", "-1h", "1h30m", "2026-13-01", "10/4/2026"} {
		t.Run(in, func(t *testing.T) {
			_, err := ParseTimeBound(in, now, berlin)
			if err == nil {
				t.Fatalf("ParseTimeBound(%q) succeeded", in)
			}
			want := `unrecognised time "` + in + `": give an ISO 8601 time such as 2026-10-04T18:00, or how long ago, such as 45m, 6h or 3d`
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
			if !strings.Contains(err.Error(), "45m, 6h or 3d") {
				t.Errorf("error lacks examples: %q", err)
			}
		})
	}
}
