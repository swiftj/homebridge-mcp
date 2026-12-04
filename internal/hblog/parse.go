package hblog

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Level is the severity of a log entry.
type Level string

// Log levels, from most to least severe.
const (
	LevelError Level = "error"
	LevelWarn  Level = "warn"
	LevelInfo  Level = "info"
	LevelDebug Level = "debug"
)

// levelRank orders the levels: error > warn > info > debug.
var levelRank = map[Level]int{LevelDebug: 0, LevelInfo: 1, LevelWarn: 2, LevelError: 3}

// AtLeast reports whether l is at least as severe as minimum (error > warn >
// info > debug). An unknown l is never at least anything; an unknown minimum
// is treated as debug, so it lets every known level through.
func AtLeast(l, minimum Level) bool {
	r, ok := levelRank[l]
	if !ok {
		return false
	}
	return r >= levelRank[minimum]
}

// ParseLevel reads a level name: error, warn, info or debug, in any case and
// with surrounding spaces ignored.
func ParseLevel(s string) (Level, error) {
	l := Level(strings.ToLower(strings.TrimSpace(s)))
	if _, ok := levelRank[l]; !ok {
		return "", fmt.Errorf("unknown log level %q: use error, warn, info or debug", s)
	}
	return l, nil
}

// Entry is one parsed log line.
type Entry struct {
	// Text is the line without ANSI escape codes.
	Text string
	// Time is the line's timestamp, or the one inherited from the line above
	// for stack traces and wrapped output. It is zero when unknown.
	Time time.Time
	// Level is read from the line's colour, else from its words, else
	// inherited from the line above.
	Level Level
	// Prefix is the plugin or platform prefix, e.g. "Hue" from "[Hue]", or
	// "" when there is none.
	Prefix string
}

// colourCodes matches ANSI SGR (colour) sequences and captures their codes.
var colourCodes = regexp.MustCompile(`\x1b\[([0-9;]*)m`)

// logLine matches the "[<date>] [<prefix>] " start of a Homebridge log line.
var logLine = regexp.MustCompile(`^\[([^\]]{6,40})\]\s+(?:\[([^\]]+)\]\s*)?`)

var (
	errorWords = regexp.MustCompile(`(?i)\b(?:error|exception|fatal|failed|unhandled)\b|\[E\]`)
	warnWords  = regexp.MustCompile(`(?i)\b(?:warn|warning|deprecated)\b|\[W\]`)
	debugWords = regexp.MustCompile(`(?i)\[debug\]|\bdebug:`)
)

// levelFromColour returns the level shown by the colour codes Homebridge's
// logger writes (red for errors, yellow for warnings, grey or dim for debug),
// and false when raw shows none of them.
func levelFromColour(raw string) (Level, bool) {
	codes := map[string]bool{}
	for _, m := range colourCodes.FindAllStringSubmatch(raw, -1) {
		for _, c := range strings.Split(m[1], ";") {
			codes[c] = true
		}
	}
	switch {
	case codes["31"] || codes["91"]:
		return LevelError, true
	case codes["33"] || codes["93"]:
		return LevelWarn, true
	case codes["90"] || codes["2"]:
		return LevelDebug, true
	}
	return "", false
}

// levelFromText returns the level suggested by the words of a message, for
// logs written without colour.
func levelFromText(message string) Level {
	switch {
	case errorWords.MatchString(message):
		return LevelError
	case warnWords.MatchString(message):
		return LevelWarn
	case debugWords.MatchString(message):
		return LevelDebug
	}
	return LevelInfo
}

var (
	// isoStamp is 2026-10-04 20:00:00 (also with T or a comma, seconds optional).
	isoStamp = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})[ T,]+(\d{1,2}):(\d{2})(?::(\d{2}))?`)
	// localStamp is 10/4/2026, 8:00:00 PM or 4.10.2026, 20:00:00. The
	// reference requires the same separator twice with a backreference; here
	// the two separators are alternatives: groups 2 (slash) and 3 (dot).
	localStamp = regexp.MustCompile(`^(\d{1,2})(?:/(\d{1,2})/|\.(\d{1,2})\.)(\d{2,4}),?\s+(\d{1,2}):(\d{2})(?::(\d{2}))?\s*([AaPp][Mm])?`)
)

// fallbackLayouts stand in for the reference's last resort, JavaScript's
// Date.parse, for stamps with an explicit zone.
var fallbackLayouts = []string{
	time.RFC3339Nano,
	time.RFC1123Z,
	time.RFC1123,
	time.RFC850,
	time.UnixDate,
	time.RubyDate,
	"Mon Jan 2 2006 15:04:05 GMT-0700", // Date.prototype.toString without the zone name
}

// parseTimestamp reads a Homebridge log timestamp in loc: 10/4/2026, 8:00:00 PM
// (en-US), 04/10/2026, 20:00:00 (day first when the first number cannot be a
// month), 4.10.2026, 20:00:00 (German) or 2026-10-04 20:00:00 (ISO-ish).
func parseTimestamp(s string, loc *time.Location) (time.Time, bool) {
	if m := isoStamp.FindStringSubmatch(s); m != nil {
		n := atoiAll(m[1:])
		return time.Date(n[0], time.Month(n[1]), n[2], n[3], n[4], n[5], 0, loc), true
	}
	if m := localStamp.FindStringSubmatch(s); m != nil {
		first, _ := strconv.Atoi(m[1])
		second, dotted := m[2], false
		if second == "" {
			second, dotted = m[3], true
		}
		day, _ := strconv.Atoi(second)
		month := first
		if dotted || month > 12 {
			day, month = month, day
		}
		year, _ := strconv.Atoi(m[4])
		if len(m[4]) == 2 {
			year += 2000
		}
		hour, _ := strconv.Atoi(m[5])
		minute, _ := strconv.Atoi(m[6])
		sec, _ := strconv.Atoi(m[7]) // "" reads as 0
		if ampm := m[8]; ampm != "" {
			hour %= 12
			if ampm[0] == 'p' || ampm[0] == 'P' {
				hour += 12
			}
		} else {
			hour %= 24
		}
		return time.Date(year, time.Month(month), day, hour, minute, sec, 0, loc), true
	}
	for _, layout := range fallbackLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(loc), true
		}
	}
	return time.Time{}, false
}

// atoiAll converts each string to an int; empty strings become 0.
func atoiAll(ss []string) []int {
	out := make([]int, len(ss))
	for i, s := range ss {
		out[i], _ = strconv.Atoi(s)
	}
	return out
}

// ParseLines parses raw, possibly coloured, Homebridge log lines of the form
// "[<date>] [<prefix>] <message>". Timestamps are read in loc, the Homebridge
// server's time zone (time.Local when nil). The level comes from the line's
// colour, else from its words. A line without a readable timestamp (a stack
// trace or wrapped output) inherits time, prefix and level from the line
// above, but keeps its own level when it shows a colour. Text is ANSI-stripped.
func ParseLines(raw []string, loc *time.Location) []Entry {
	if loc == nil {
		loc = time.Local
	}
	out := make([]Entry, 0, len(raw))
	last := Entry{Level: LevelInfo}
	for _, line := range raw {
		text := StripANSI(line)
		if m := logLine.FindStringSubmatchIndex(text); m != nil {
			if t, ok := parseTimestamp(text[m[2]:m[3]], loc); ok {
				prefix := ""
				if m[4] >= 0 {
					prefix = text[m[4]:m[5]]
				}
				level, ok := levelFromColour(line)
				if !ok {
					level = levelFromText(text[m[1]:])
				}
				last = Entry{Time: t, Level: level, Prefix: prefix}
				out = append(out, Entry{Text: text, Time: t, Level: level, Prefix: prefix})
				continue
			}
		}
		e := last
		e.Text = text
		if strings.TrimSpace(text) != "" {
			if own, ok := levelFromColour(line); ok {
				e.Level = own
			}
		}
		out = append(out, e)
	}
	return out
}

// relativeBound is a duration back from now: 30m, 1h, 2d, 1.5w, "2 h ago".
var relativeBound = regexp.MustCompile(`(?i)^\s*(\d+(?:\.\d+)?)\s*([smhdw])\s*(?:ago)?\s*$`)

// unitDuration is the length of each relativeBound unit.
var unitDuration = map[byte]time.Duration{
	's': time.Second,
	'm': time.Minute,
	'h': time.Hour,
	'd': 24 * time.Hour,
	'w': 7 * 24 * time.Hour,
}

// absoluteLayouts are the ISO forms ParseTimeBound accepts. Those without a
// zone are read in the caller's location.
var absoluteLayouts = []struct {
	layout string
	zoned  bool
}{
	{time.RFC3339Nano, true},
	{"2006-01-02T15:04Z07:00", true},
	{"2006-01-02T15:04:05.999999999", false},
	{"2006-01-02T15:04", false},
	{"2006-01-02 15:04:05.999999999", false},
	{"2006-01-02 15:04", false},
	{"2006-01-02", false},
}

// ParseTimeBound reads a since/until bound: an ISO date or date-time
// (2026-10-04, 2026-10-04T18:00, 2026-10-04T18:00:00Z), or a duration back
// from now such as 30m, 1h, 2d or 1w, optionally followed by "ago". Units are
// s, m, h, d and w. Dates and times without a zone are read in loc, the
// Homebridge server's time zone (time.Local when nil).
func ParseTimeBound(input string, now time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	if m := relativeBound.FindStringSubmatch(input); m != nil {
		n, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			unit := unitDuration[strings.ToLower(m[2])[0]]
			return now.Add(-time.Duration(n * float64(unit))), nil
		}
	}
	s := strings.TrimSpace(input)
	for _, l := range absoluteLayouts {
		if l.zoned {
			if t, err := time.Parse(l.layout, s); err == nil {
				return t, nil
			}
			continue
		}
		if t, err := time.ParseInLocation(l.layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("Cannot read the time %q: use an ISO date like 2026-10-04T18:00 or a duration like 30m, 1h, 2d.", input) //nolint:staticcheck // ST1005: message text kept identical to the reference server
}
