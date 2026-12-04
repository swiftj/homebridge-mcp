package loginsights

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
)

func TestSignature(t *testing.T) {
	tests := []struct {
		name, plugin, text, want string
	}{
		{"empty", "", "", ""},
		{"empty with plugin", "Hue", "", "[Hue]"},
		{"only prefixes", "Hue", "[12/4/2026, 9:00:00 AM] [Hue]   ", "[Hue]"},
		{"timestamp and plugin", "Hue", "[12/4/2026, 9:00:00 AM] [Hue] Bridge not reachable", "[Hue] Bridge not reachable"},
		{"plugin prefix ignoring case", "hue", "[12/4/2026, 9:00:00 AM] [Hue] Bridge not reachable", "[hue] Bridge not reachable"},
		{"plugin first, no timestamp", "Hue", "[Hue] Bridge not reachable", "[Hue] Bridge not reachable"},
		{"plugin with digits, no timestamp", "Hue2", "[Hue2] lost", "[Hue2] lost"},
		{"timestamp only", "", "[12/4/2026, 9:00:00 AM] Homebridge is stopping", "Homebridge is stopping"},
		{"iso timestamp", "", "[2026-12-04 09:00:00] Homebridge is stopping", "Homebridge is stopping"},
		{"leading group without digit kept", "", "[Ring] something", "[Ring] something"},
		{"other bracket group kept", "Hue", "[12/4/2026, 9:00:00 AM] [Hue] [Kitchen] off", "[Hue] [Kitchen] off"},
		{"plugin group later removed", "Hue", "[12/4/2026, 9:00:00 AM] child [Hue] stopped", "[Hue] child stopped"},
		{"timeout ms", "Hue", "[Hue] Request timed out after 5000ms", "[Hue] Request timed out after <n>"},
		{"seconds decimal", "", "Took 1.25s to respond", "Took <n> to respond"},
		{"percent", "", "Battery at 15%", "Battery at <n>"},
		{"degrees", "", "Temperature 21.5°C out of range", "Temperature <n> out of range"},
		{"negative and exponent", "", "value -3.5e-2 invalid, +4 too", "value <n> invalid, <n> too"},
		{"range", "", "expected 1-5", "expected <n>-<n>"},
		{"time of day", "", "at 12:30:45", "at <n>:<n>:<n>"},
		{"version triple", "", "requires 1.8.0", "requires <n>.<n>"},
		{"words with digits kept", "", "mp3 ipv6 homebridge-hue2 v2 H264 x_1", "mp3 ipv6 homebridge-hue2 v2 H264 x_1"},
		{"plugin name hyphen number", "", "homebridge-2 failed", "homebridge-<n> failed"},
		{"unicode letter before digits", "", "Küche2 ok, Küche 3", "Küche2 ok, Küche <n>"},
		{"econnrefused", "Shelly", "[12/4/2026, 9:00:00 AM] [Shelly] Error: connect ECONNREFUSED 192.168.1.20:80", "[Shelly] Error: connect ECONNREFUSED <ip>"},
		{"ipv4 no port", "", "ping 10.0.0.1 failed", "ping <ip> failed"},
		{"ipv6 compressed", "", "bound to fe80::1ff:fe23:4567:890a on eth0", "bound to <ip> on eth0"},
		{"ipv6 loopback", "", "listening on ::1 port", "listening on <ip> port"},
		{"ipv6 bracketed with port", "", "connect to [2001:db8::1]:8581 refused", "connect to <ip> refused"},
		{"ipv6 full", "", "addr 2001:0db8:0000:0000:0000:ff00:0042:8329 down", "addr <ip> down"},
		{"ipv4 mapped", "", "from ::ffff:192.168.1.5 rejected", "from <ip> rejected"},
		{"cpp scope not ip", "", "Foo::add called", "Foo::add called"},
		{"mac", "", "Device 0E:11:22:33:44:55 not responding", "Device <id> not responding"},
		{"mac hyphens", "", "Device 0e-11-22-33-44-55 gone", "Device <id> gone"},
		{"homekit username", "", "Bridge CC:22:3D:E3:CE:30 published", "Bridge <id> published"},
		{"uuid", "", "Accessory 6ba7b810-9dad-11d1-80b4-00c04fd430c8 missing", "Accessory <id> missing"},
		{"hex token", "", "Session deadbeef12345678 expired", "Session <hex> expired"},
		{"hex 0x", "", "Status 0x1F returned", "Status <hex> returned"},
		{"hex letters only kept", "", "word acceededfaced stays", "word acceededfaced stays"},
		{"long decimal is a number", "", "count 12345678 too high", "count <n> too high"},
		{"double quoted", "", `Accessory "Living Room Lamp" not found`, "Accessory <str> not found"},
		{"single quoted", "", "Cannot find 'Kitchen 2' accessory", "Cannot find <str> accessory"},
		{"backquoted", "", "Unknown key `brightness` in config", "Unknown key <str> in config"},
		{"curly quoted", "", "Szene “Abend” fehlgeschlagen", "Szene <str> fehlgeschlagen"},
		{"apostrophes kept", "", "Can't reach the users' bridge 2 times", "Can't reach the users' bridge <n> times"},
		{"apostrophe then quote", "", "Can't find 'Lamp 1' now", "Can't find <str> now"},
		{"unclosed quote kept", "", `Unexpected token " in JSON at position 12`, `Unexpected token " in JSON at position <n>`},
		{"quotes before urls", "", `fetch "http://10.0.0.2/api" failed`, "fetch <str> failed"},
		{"json", "", `body {"on":true,"bri":254}`, "body {<str>:true,<str>:<n>}"},
		{"url with query", "", "GET http://192.168.1.10:8080/api/v1/lights?id=3&token=__REDACTED__ failed with 500", "GET <url> failed with <n>"},
		{"url trailing period", "", "Could not reach https://example.com/a.", "Could not reach <url>."},
		{"url in parens", "", "(see https://example.com/x)", "(see <url>)"},
		{"url with parens inside", "", "see https://en.example.org/wiki/Foo_(bar) now", "see <url> now"},
		{"email", "", "Login failed for jane.doe+hb@example.co.uk now", "Login failed for <email> now"},
		{"redacted bare", "", "password=__REDACTED__ rejected", "password=__REDACTED__ rejected"},
		{"redacted quoted kept", "", `{"password": "__REDACTED__", "user": "admin"}`, `{<str>: "__REDACTED__", <str>: <str>}`},
		{"redacted bearer", "", "Authorization: Bearer __REDACTED__ (401)", "Authorization: Bearer __REDACTED__ (<n>)"},
		{"whitespace collapsed", "", "  a \t\n b   c  ", "a b c"},
		{"stack trace", "", "    at Socket.emit (node:events:517:28)", "at Socket.emit (node:events:<n>:<n>)"},
		{"stack trace path", "", "at Object.<anonymous> (/var/lib/homebridge/node_modules/homebridge-hue/lib/HueBridge.js:142:13)", "at Object.<anonymous> (/var/lib/homebridge/node_modules/homebridge-hue/lib/HueBridge.js:<n>:<n>)"},
		{"emoji kept", "", "⚠️ Gerät 3 antwortet nicht 🔥", "⚠️ Gerät <n> antwortet nicht 🔥"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Signature(tt.plugin, tt.text); got != tt.want {
				t.Errorf("Signature(%q, %q)\n got %q\nwant %q", tt.plugin, tt.text, got, tt.want)
			}
		})
	}
}

func TestSignatureGroupsRepeats(t *testing.T) {
	groups := [][]string{
		{
			"[12/4/2026, 9:00:00 AM] [Hue] Request to 192.168.1.20:80 timed out after 5000ms",
			"[12/4/2026, 11:42:07 PM] [Hue] Request to 192.168.1.21:443 timed out after 12000ms",
		},
		{
			`[12/4/2026, 9:00:00 AM] [Hue] Device 0E:11:22:33:44:55 "Hall" not responding`,
			`[12/5/2026, 1:00:00 AM] [Hue] Device AA:BB:CC:DD:EE:FF "Bedroom Lamp" not responding`,
		},
	}
	for _, g := range groups {
		if a, b := Signature("Hue", g[0]), Signature("Hue", g[1]); a != b {
			t.Errorf("signatures differ:\n%q\n%q", a, b)
		}
	}
	if Signature("Hue", groups[0][0]) == Signature("Hue", groups[1][0]) {
		t.Error("different problems share a signature")
	}
	if Signature("Hue", "x") == Signature("Nest", "x") {
		t.Error("different plugins share a signature")
	}
}

func TestSignatureKeepsMaskedSecrets(t *testing.T) {
	for _, raw := range []string{
		`login with {"username":"admin","password":"hunter2"} failed`,
		"token=abc123def456 rejected",
		"Authorization: Bearer abcdefghijklmnop",
	} {
		masked := hblog.MaskSecrets(raw)
		got := Signature("", masked)
		if !strings.Contains(got, hblog.Redacted) {
			t.Errorf("Signature(%q) = %q, lost %s", masked, got, hblog.Redacted)
		}
		for _, secret := range []string{"hunter2", "abc123def456", "abcdefghijklmnop"} {
			if strings.Contains(got, secret) {
				t.Errorf("Signature(%q) = %q, leaks %q", masked, got, secret)
			}
		}
	}
}

func TestSignatureLength(t *testing.T) {
	long := strings.Repeat("é", 400) // 800 bytes
	got := Signature("Hue", long)
	msg := strings.TrimPrefix(got, "[Hue] ")
	if len(msg) > 300 || !utf8.ValidString(got) {
		t.Fatalf("message is %d bytes, valid UTF-8 %v", len(msg), utf8.ValidString(got))
	}
	if len(msg) != 300 {
		t.Errorf("message is %d bytes, want 300", len(msg))
	}

	// Odd byte budget: a 3-byte rune straddling the 300-byte limit.
	got = Signature("", "a"+strings.Repeat("€", 200))
	if len(got) != 298 || !utf8.ValidString(got) {
		t.Errorf("cut to %d bytes, valid %v; want 298", len(got), utf8.ValidString(got))
	}

	// No trailing space after the cut.
	got = Signature("", strings.Repeat("ab ", 200))
	if strings.HasSuffix(got, " ") || len(got) > 300 {
		t.Errorf("got %d bytes with trailing space %v", len(got), strings.HasSuffix(got, " "))
	}

	// A very long line with many unclosed quotes stays fast and correct.
	huge := strings.Repeat(`x " 'y `, 50000)
	start := time.Now()
	got = Signature("", huge)
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	if len(got) > 300 {
		t.Errorf("got %d bytes", len(got))
	}
}

func TestSignatureInvalidUTF8(t *testing.T) {
	got := Signature("", "bad \xff\xfe byte 42")
	if !strings.HasSuffix(got, "byte <n>") {
		t.Errorf("got %q", got)
	}
}

var base = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

func at(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }

func line(min int, level, plugin, text string) Line {
	return Line{Time: at(min), Level: level, Plugin: plugin, Text: text}
}

func TestAnalyzeGroups(t *testing.T) {
	current := []Line{
		line(1, LevelWarn, "Hue", "[12/4/2026, 9:01:00 AM] [Hue] timeout after 100ms"),
		line(5, LevelError, "Hue", "[12/4/2026, 9:05:00 AM] [Hue] timeout after 300ms"),
		line(3, LevelWarn, "Hue", "[12/4/2026, 9:03:00 AM] [Hue] timeout after 200ms"),
		line(2, LevelWarn, "", "low disk 5%"),
	}
	got := Analyze(current, nil, Options{})
	want := []Group{
		{
			Signature: "[Hue] timeout after <n>", Plugin: "Hue", Level: LevelError,
			Count: 3, Trend: TrendNew, FirstSeen: at(1), LastSeen: at(5),
			Example: "[12/4/2026, 9:05:00 AM] [Hue] timeout after 300ms",
		},
		{
			Signature: "low disk <n>", Plugin: "", Level: LevelWarn,
			Count: 1, Trend: TrendNew, FirstSeen: at(2), LastSeen: at(2),
			Example: "low disk 5%",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Analyze =\n%+v\nwant\n%+v", got, want)
	}
}

func TestAnalyzeEmpty(t *testing.T) {
	got := Analyze(nil, nil, Options{})
	if got == nil || len(got) != 0 {
		t.Errorf("Analyze(nil, nil) = %#v, want empty non-nil", got)
	}
}

func TestAnalyzeSameTimeLaterIsNewer(t *testing.T) {
	got := Analyze([]Line{
		line(1, LevelWarn, "Hue", "a 1"),
		line(1, LevelWarn, "Hue", "a 2"),
	}, nil, Options{})
	if len(got) != 1 || got[0].Example != "a 2" {
		t.Errorf("got %+v", got)
	}
}

func repeat(n, min int, level, plugin, text string) []Line {
	out := make([]Line, n)
	for i := range out {
		out[i] = line(min, level, plugin, text)
	}
	return out
}

func TestAnalyzeTrends(t *testing.T) {
	tests := []struct {
		cur, prev int
		want      string
	}{
		{1, 0, TrendNew},
		{0, 1, TrendGone},
		{3, 1, TrendSteady}, // ratio 3, difference only 2
		{4, 1, TrendRising},
		{6, 4, TrendSteady}, // 6 >= 6 but difference 2
		{9, 6, TrendRising}, // 9 >= 9, difference 3
		{8, 6, TrendSteady}, // 8 < 9
		{1, 4, TrendFalling},
		{4, 6, TrendSteady}, // 4 <= 4 but difference 2
		{6, 9, TrendFalling},
		{7, 9, TrendSteady}, // 7 > 6
		{5, 5, TrendSteady},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d_vs_%d", tt.cur, tt.prev), func(t *testing.T) {
			got := Analyze(repeat(tt.cur, 10, LevelWarn, "X", "msg"), repeat(tt.prev, 1, LevelWarn, "X", "msg"), Options{})
			if len(got) != 1 {
				t.Fatalf("got %d groups", len(got))
			}
			g := got[0]
			if g.Trend != tt.want || g.Count != tt.cur || g.PreviousCount != tt.prev {
				t.Errorf("got trend %s count %d previous %d, want %s", g.Trend, g.Count, g.PreviousCount, tt.want)
			}
		})
	}
}

func TestAnalyzeGone(t *testing.T) {
	previous := []Line{
		line(1, LevelWarn, "A", "first"),
		line(4, LevelError, "A", "first"),
		line(2, LevelWarn, "A", "second 1"),
	}
	got := Analyze(nil, previous, Options{})
	want := []Group{
		{
			Signature: "[A] first", Plugin: "A", Level: LevelError, PreviousCount: 2,
			Trend: TrendGone, FirstSeen: at(1), LastSeen: at(4), Example: "first",
		},
		{
			Signature: "[A] second <n>", Plugin: "A", Level: LevelWarn, PreviousCount: 1,
			Trend: TrendGone, FirstSeen: at(2), LastSeen: at(2), Example: "second 1",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Analyze =\n%+v\nwant\n%+v", got, want)
	}
}

func TestAnalyzeOrdering(t *testing.T) {
	var current, previous []Line
	current = append(current, repeat(2, 5, LevelWarn, "", "b")...)
	current = append(current, repeat(2, 5, LevelWarn, "", "a")...) // same count and time as b: by signature
	current = append(current, repeat(2, 9, LevelWarn, "", "c")...) // same count, newer
	current = append(current, repeat(3, 1, LevelWarn, "", "d")...) // highest count
	previous = append(previous, repeat(1, 1, LevelWarn, "", "y")...)
	previous = append(previous, repeat(1, 1, LevelWarn, "", "x")...)
	previous = append(previous, repeat(5, 1, LevelWarn, "", "z")...)
	previous = append(previous, repeat(1, 1, LevelWarn, "", "a")...)

	got := Analyze(current, previous, Options{})
	var sigs []string
	for _, g := range got {
		sigs = append(sigs, g.Signature+":"+g.Trend)
	}
	want := []string{"d:new", "c:new", "a:steady", "b:new", "z:gone", "x:gone", "y:gone"}
	if !reflect.DeepEqual(sigs, want) {
		t.Errorf("order %v, want %v", sigs, want)
	}

	// Deterministic across runs (map iteration order).
	for range 20 {
		if again := Analyze(current, previous, Options{}); !reflect.DeepEqual(again, got) {
			t.Fatal("Analyze is not deterministic")
		}
	}
}

func TestAnalyzeFilters(t *testing.T) {
	current := []Line{
		line(1, LevelWarn, "Hue", "hue warn"),
		line(2, LevelError, "Hue", "hue error"),
		line(3, LevelError, "homebridge-HUE-sync", "sync error"),
		line(4, LevelError, "Nest", "nest error"),
		line(5, "info", "Hue", "hue info"),
		line(6, "", "Hue", "hue no level"),
		line(7, "ERROR", "Hue", "hue wrong case level"),
	}
	previous := []Line{
		line(1, LevelWarn, "Hue", "old hue warn"),
		line(1, LevelError, "Nest", "old nest error"),
	}
	sigs := func(gs []Group) []string {
		var out []string
		for _, g := range gs {
			out = append(out, g.Signature)
		}
		return out
	}

	got := sigs(Analyze(current, previous, Options{Plugin: "hue"}))
	want := []string{"[homebridge-HUE-sync] sync error", "[Hue] hue error", "[Hue] hue warn", "[Hue] old hue warn"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plugin filter: %v, want %v", got, want)
	}

	got = sigs(Analyze(current, previous, Options{Level: LevelError}))
	want = []string{"[Nest] nest error", "[homebridge-HUE-sync] sync error", "[Hue] hue error", "[Nest] old nest error"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("level filter: %v, want %v", got, want)
	}

	got = sigs(Analyze(current, nil, Options{Level: "bogus"}))
	if len(got) != 4 {
		t.Errorf("unknown option level: %v, want warn and error lines", got)
	}

	got = sigs(Analyze(current, previous, Options{Level: LevelError, Plugin: "NEST"}))
	want = []string{"[Nest] nest error", "[Nest] old nest error"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("both filters: %v, want %v", got, want)
	}
}

func TestAnalyzeLimit(t *testing.T) {
	var current, previous []Line
	for i := range 150 {
		current = append(current, line(i, LevelWarn, "", fmt.Sprintf("current problem %c%c", 'a'+i/26, 'a'+i%26)))
		previous = append(previous, line(i, LevelWarn, "", fmt.Sprintf("old problem %c%c", 'a'+i/26, 'a'+i%26)))
	}
	tests := []struct {
		limit, want int
	}{
		{0, 20}, {-5, 20}, {1, 1}, {20, 20}, {100, 100}, {101, 100}, {1000, 100},
	}
	for _, tt := range tests {
		if got := Analyze(current, previous, Options{Limit: tt.limit}); len(got) != tt.want {
			t.Errorf("Limit %d: %d groups, want %d", tt.limit, len(got), tt.want)
		}
	}

	// Gone groups come after the others and count towards the limit.
	got := Analyze(current[:3], previous[:5], Options{Limit: 5})
	var trends []string
	for _, g := range got {
		trends = append(trends, g.Trend)
	}
	want := []string{TrendNew, TrendNew, TrendNew, TrendGone, TrendGone}
	if !reflect.DeepEqual(trends, want) {
		t.Errorf("trends %v, want %v", trends, want)
	}
}

func FuzzSignature(f *testing.F) {
	for _, s := range []string{
		"", "[12/4/2026, 9:00:00 AM] [Hue] timeout 5000ms", `"a" 'b' ` + "`c`", "::1 fe80::1 1.2.3.4:5",
		"http://x/y?z=1.", "\xff'\"", "a'b'c 'd",
	} {
		f.Add("Hue", s)
	}
	f.Fuzz(func(t *testing.T, plugin, text string) {
		got := Signature(plugin, text)
		msg := got
		if plugin != "" {
			msg = strings.TrimPrefix(strings.TrimPrefix(got, "["+plugin+"]"), " ")
		}
		if len(msg) > 300 {
			t.Errorf("message is %d bytes", len(msg))
		}
		if utf8.ValidString(plugin) && utf8.ValidString(text) && !utf8.ValidString(got) {
			t.Errorf("invalid UTF-8 from valid input: %q", got)
		}
		if Signature(plugin, text) != got {
			t.Error("not deterministic")
		}
	})
}
