// Package loginsights groups Homebridge log warnings and errors by
// signature and compares periods (docs/services.md, Log insights). It is
// pure: callers supply the lines (from the recorder's stored warnings and
// errors and the newest lines of the log).
package loginsights

import (
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
)

// Levels of a Line.
const (
	LevelWarn  = "warn"
	LevelError = "error"
)

// Line is one warning or error line.
type Line struct {
	Time  time.Time
	Level string // LevelWarn or LevelError
	// Plugin is the bracketed prefix ("Hue"), "" when none.
	Plugin string
	// Text is the masked line without colour. It may still start with the
	// "[date, time]" timestamp and "[Plugin]" prefix; Signature removes
	// them.
	Text string
}

// Signature reduces a line to what repeats of the same problem share:
//
//   - A leading "[...]" timestamp and the "[plugin]" prefix are removed
//     (plugin is the prefix as Line.Plugin has it; the removal is of the
//     first bracketed group equal to it, ignoring case).
//   - Then, in order: quoted strings ("…", '…', `…`, “…”) become "<str>";
//     URLs (scheme://…) become "<url>"; e-mail addresses "<email>"; UUIDs
//     and MAC addresses and HomeKit usernames (AA:BB:CC:DD:EE:FF) "<id>";
//     IPv4 and IPv6 addresses (with an optional :port) "<ip>"; hex
//     strings of 8 or more hex digits with at least one digit, and
//     0x-prefixed hex, "<hex>"; numbers (with sign, decimals, exponent,
//     and units glued after them such as "ms" or "%") "<n>"; "[…]" masked
//     credentials as hblog.MaskSecrets leaves them stay as they are.
//   - Runs of whitespace become one space; the result is trimmed and cut
//     to 300 bytes (on a rune boundary).
//
// The signature is prefixed with "[plugin] " when plugin is not "".
// Lines that differ only in the parts replaced give the same signature.
//
// Details the list above leaves open:
//
//   - The leading group is taken as the timestamp only when it is not the
//     plugin prefix and holds a digit.
//   - A single quote opens a string only when the character before it is
//     not a letter or digit, and closes one only when the character after
//     it is not a letter or digit, so apostrophes ("can't", "users'") are
//     left alone. A quote that is never closed is left as it is. A quoted
//     hblog.Redacted is kept, quotes and all.
//   - Trailing punctuation (.,;:!?) and unbalanced closing brackets are
//     not part of a URL.
//   - A run of decimal digits only is a number, not hex; hex needs a
//     letter a-f too.
//   - A number is replaced only when the character before it (or before
//     its sign) is not a letter, digit or underscore: "v2", "mp3", "ipv6"
//     and "hue2" stay; "homebridge-2" becomes "homebridge-<n>". A sign
//     counts only after such a character too, so "1-5" is "<n>-<n>".
//   - When nothing of the message is left, the signature is "[plugin]"
//     (or "" without a plugin).
func Signature(plugin, text string) string {
	msg := stripPrefixes(plugin, text)
	msg = replaceQuoted(msg)
	msg = urlPattern.ReplaceAllStringFunc(msg, replaceURL)
	msg = emailPattern.ReplaceAllLiteralString(msg, "<email>")
	msg = idPattern.ReplaceAllLiteralString(msg, "<id>")
	msg = ipPattern.ReplaceAllLiteralString(msg, "<ip>")
	msg = hexPattern.ReplaceAllStringFunc(msg, replaceHex)
	msg = numberPattern.ReplaceAllString(msg, "${1}<n>")
	msg = strings.Join(strings.Fields(msg), " ")
	msg = strings.TrimSpace(cutBytes(msg, maxSignature))
	if plugin == "" {
		return msg
	}
	if msg == "" {
		return "[" + plugin + "]"
	}
	return "[" + plugin + "] " + msg
}

// maxSignature bounds the message part of a signature, in bytes.
const maxSignature = 300

var (
	// leadingGroup is a "[...]" group at the start of a line.
	leadingGroup = regexp.MustCompile(`^\s*\[([^\]\n]*)\]`)
	// anyGroup is any "[...]" group.
	anyGroup = regexp.MustCompile(`\[([^\]\n]*)\]`)

	urlPattern   = regexp.MustCompile("\\b[A-Za-z][A-Za-z0-9+.-]*://[^\\s\"'<>`]+")
	emailPattern = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)
	// idPattern is a UUID, or a MAC address or HomeKit username (colons or
	// hyphens).
	idPattern = regexp.MustCompile(`\b(?:[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}` +
		`|[0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2}){5}|[0-9A-Fa-f]{2}(?:-[0-9A-Fa-f]{2}){5})\b`)
	// ipPattern is an IPv6 address in brackets with an optional port, a
	// bare IPv6 address (full, or compressed with "::", optionally ending
	// in an IPv4 address), or an IPv4 address with an optional port.
	ipPattern = regexp.MustCompile(`\[` + ipv6 + `\](?::\d{1,5}\b)?` +
		`|\b` + ipv6Full + `|` + ipv6Compressed +
		`|\b` + ipv4 + `\b(?::\d{1,5}\b)?`)
	// hexPattern is 0x-prefixed hex or a run of 8 or more hex digits.
	hexPattern = regexp.MustCompile(`\b0[xX][0-9A-Fa-f]+\b|\b[0-9A-Fa-f]{8,}\b`)
	// numberPattern is a number with its optional sign, decimals,
	// exponent and unit; group 1 is the character before it.
	numberPattern = regexp.MustCompile(`(^|[^\p{L}\p{N}_])[-+]?\d+(?:\.\d+)?(?:[eE][-+]?\d+)?(?:%|°[CFcf]?|[A-Za-zµμ]+)?`)
)

const (
	h4             = `[0-9A-Fa-f]{1,4}`
	ipv4           = `(?:\d{1,3}\.){3}\d{1,3}`
	ipv6Tail       = `(?:(?:` + h4 + `:){0,5}` + ipv4 + `|` + h4 + `(?::` + h4 + `){0,6})`
	ipv6Full       = `(?:` + h4 + `:){7}` + h4 + `\b`
	ipv6Compressed = `(?:\b(?:` + h4 + `:){1,7}:(?:` + ipv6Tail + `\b)?|\B::` + ipv6Tail + `\b)`
	ipv6           = `(?:` + ipv6Full + `|` + ipv6Compressed + `)`
)

// stripPrefixes removes the leading timestamp and the plugin prefix.
func stripPrefixes(plugin, text string) string {
	pluginDone := plugin == ""
	if m := leadingGroup.FindStringSubmatchIndex(text); m != nil {
		inner := text[m[2]:m[3]]
		switch {
		case !pluginDone && strings.EqualFold(strings.TrimSpace(inner), plugin):
			text, pluginDone = text[m[1]:], true
		case strings.ContainsAny(inner, "0123456789"):
			text = text[m[1]:]
		}
	}
	if pluginDone {
		return text
	}
	for _, m := range anyGroup.FindAllStringSubmatchIndex(text, -1) {
		if strings.EqualFold(strings.TrimSpace(text[m[2]:m[3]]), plugin) {
			return text[:m[0]] + " " + text[m[1]:]
		}
	}
	return text
}

// quotePairs maps each opening quote to its closing quote.
var quotePairs = map[rune]rune{'"': '"', '\'': '\'', '`': '`', '“': '”'}

// replaceQuoted replaces quoted strings with "<str>", left to right.
func replaceQuoted(s string) string {
	if !strings.ContainsAny(s, "\"'`“") {
		return s
	}
	var b strings.Builder
	// unclosed records, per quote, an offset from which that quote is
	// known to have no closing quote, so the scan stays linear.
	unclosed := map[rune]int{}
	prev := rune(-1)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		closer, isQuote := quotePairs[r]
		if isQuote && (r != '\'' || !isAlnum(prev)) {
			if from, known := unclosed[r]; !known || i < from {
				if end := findCloser(s, i+size, closer); end >= 0 {
					_, csize := utf8.DecodeRuneInString(s[end:])
					if s[i+size:end] == hblog.Redacted {
						b.WriteString(s[i : end+csize])
					} else {
						b.WriteString("<str>")
					}
					prev, i = closer, end+csize
					continue
				}
				unclosed[r] = i
			}
		}
		b.WriteString(s[i : i+size])
		prev, i = r, i+size
	}
	return b.String()
}

// findCloser returns the offset of the closing quote at or after from, or
// -1. A closing single quote must not be followed by a letter or digit.
func findCloser(s string, from int, closer rune) int {
	for j := from; j < len(s); {
		r, size := utf8.DecodeRuneInString(s[j:])
		if r == closer {
			if closer != '\'' || j+size >= len(s) {
				return j
			}
			if next, _ := utf8.DecodeRuneInString(s[j+size:]); !isAlnum(next) {
				return j
			}
		}
		j += size
	}
	return -1
}

func isAlnum(r rune) bool {
	return r >= 0 && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// closingBrackets maps closing brackets to their opening ones.
var closingBrackets = map[byte]byte{')': '(', ']': '[', '}': '{'}

// replaceURL replaces a URL with "<url>", keeping trailing punctuation and
// closing brackets the URL does not open.
func replaceURL(u string) string {
	end := len(u)
	for end > 0 {
		c := u[end-1]
		if strings.IndexByte(".,;:!?", c) >= 0 {
			end--
			continue
		}
		if open, ok := closingBrackets[c]; ok &&
			strings.Count(u[:end], string(c)) > strings.Count(u[:end], string(open)) {
			end--
			continue
		}
		break
	}
	return "<url>" + u[end:]
}

// replaceHex replaces 0x-prefixed hex, and hex runs with at least one
// decimal digit and at least one letter, with "<hex>".
func replaceHex(h string) string {
	if len(h) > 2 && h[0] == '0' && (h[1] == 'x' || h[1] == 'X') {
		return "<hex>"
	}
	if strings.ContainsAny(h, "0123456789") && strings.ContainsAny(h, "abcdefABCDEF") {
		return "<hex>"
	}
	return h
}

// cutBytes cuts s to at most n bytes, on a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Trends of a Group.
const (
	TrendNew     = "new"     // none in the previous period
	TrendRising  = "rising"  // count >= 1.5 × previous and count − previous >= 3
	TrendFalling = "falling" // count <= previous / 1.5 and previous − count >= 3
	TrendSteady  = "steady"  // otherwise, with some in both periods
	TrendGone    = "gone"    // some in the previous period, none in this one
)

// Group is the lines of one signature.
type Group struct {
	Signature     string
	Plugin        string
	Level         string // the highest level seen in the current period (previous for gone)
	Count         int
	PreviousCount int
	Trend         string
	FirstSeen     time.Time // in the current period (previous for gone)
	LastSeen      time.Time
	// Example is the text of the newest line in the period, as given.
	Example string
}

// Options filter and bound Analyze.
type Options struct {
	// Level is the minimum level: LevelWarn (default, both) or LevelError.
	Level string
	// Plugin keeps lines whose Plugin contains it, ignoring case; "" all.
	Plugin string
	// Limit bounds the groups returned (default 20, at most 100). Gone
	// groups count towards it and come after the others.
	Limit int
}

// Analyze groups current and previous by Signature and returns the groups
// of the current period, sorted by count (descending), then last seen
// (newest first), then signature; then gone groups, sorted by previous
// count (descending), then signature. Lines are filtered by Options in
// both periods; lines with an unknown level are skipped.
//
// An Options.Level other than LevelError means LevelWarn. Lines are
// grouped by Signature(Line.Plugin, Line.Text); Group.Plugin is the plugin
// of the group's newest line. Of lines with the same time, the later one
// in the slice is the newer. The result is never nil.
func Analyze(current, previous []Line, opts Options) []Group {
	limit := opts.Limit
	if limit < 1 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	minRank := levelRank[LevelWarn]
	if opts.Level == LevelError {
		minRank = levelRank[LevelError]
	}
	plugin := strings.ToLower(opts.Plugin)
	keep := func(l Line) bool {
		r, ok := levelRank[l.Level]
		return ok && r >= minRank && strings.Contains(strings.ToLower(l.Plugin), plugin)
	}
	cur := tally(current, keep)
	prev := tally(previous, keep)

	active := make([]Group, 0, len(cur))
	for sig, c := range cur {
		g := c.group(sig)
		if p, ok := prev[sig]; ok {
			g.PreviousCount = p.count
		}
		g.Trend = trend(g.Count, g.PreviousCount)
		active = append(active, g)
	}
	var gone []Group
	for sig, p := range prev {
		if _, ok := cur[sig]; ok {
			continue
		}
		g := p.group(sig)
		g.Count, g.PreviousCount, g.Trend = 0, p.count, TrendGone
		gone = append(gone, g)
	}
	sort.Slice(active, func(i, j int) bool {
		a, b := active[i], active[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if !a.LastSeen.Equal(b.LastSeen) {
			return a.LastSeen.After(b.LastSeen)
		}
		return a.Signature < b.Signature
	})
	sort.Slice(gone, func(i, j int) bool {
		a, b := gone[i], gone[j]
		if a.PreviousCount != b.PreviousCount {
			return a.PreviousCount > b.PreviousCount
		}
		return a.Signature < b.Signature
	})
	out := append(active, gone...)
	if len(out) > limit {
		out = out[:limit:limit]
	}
	return out
}

const (
	defaultLimit = 20
	maxLimit     = 100
)

// levelRank orders the levels Analyze accepts.
var levelRank = map[string]int{LevelWarn: 1, LevelError: 2}

// acc accumulates the lines of one signature in one period.
type acc struct {
	count       int
	level       string
	plugin      string
	first, last time.Time
	example     string
}

func (a *acc) group(sig string) Group {
	return Group{
		Signature: sig,
		Plugin:    a.plugin,
		Level:     a.level,
		Count:     a.count,
		FirstSeen: a.first,
		LastSeen:  a.last,
		Example:   a.example,
	}
}

// tally groups the kept lines by signature.
func tally(lines []Line, keep func(Line) bool) map[string]*acc {
	out := map[string]*acc{}
	for _, l := range lines {
		if !keep(l) {
			continue
		}
		sig := Signature(l.Plugin, l.Text)
		a := out[sig]
		if a == nil {
			a = &acc{level: l.Level, plugin: l.Plugin, first: l.Time, last: l.Time, example: l.Text}
			out[sig] = a
		} else {
			if levelRank[l.Level] > levelRank[a.level] {
				a.level = l.Level
			}
			if l.Time.Before(a.first) {
				a.first = l.Time
			}
			if !l.Time.Before(a.last) {
				a.last, a.example, a.plugin = l.Time, l.Text, l.Plugin
			}
		}
		a.count++
	}
	return out
}

// trend compares a count with the previous period's (both not 0 together).
func trend(count, previous int) string {
	switch {
	case previous == 0:
		return TrendNew
	case count == 0:
		return TrendGone
	case 2*count >= 3*previous && count-previous >= 3:
		return TrendRising
	case 3*count <= 2*previous && previous-count >= 3:
		return TrendFalling
	}
	return TrendSteady
}
