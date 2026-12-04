// Package loginsights groups Homebridge log warnings and errors by
// signature and compares periods (docs/services.md, Log insights). It is
// pure: callers supply the lines (from the recorder's stored warnings and
// errors and the newest lines of the log).
package loginsights

import "time"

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
func Signature(plugin, text string) string {
	panic("not implemented")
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
func Analyze(current, previous []Line, opts Options) []Group {
	panic("not implemented")
}
