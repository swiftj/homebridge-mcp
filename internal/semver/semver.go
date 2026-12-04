// Package semver parses semantic versions and npm version ranges, enough
// to check a package's engines (engines.node, engines.homebridge) against
// running versions and to order versions. Standard library only.
package semver

// Version is a parsed semantic version.
type Version struct {
	Major, Minor, Patch int64
	// Prerelease identifiers, such as ["beta", "2"]; nil for a release.
	Prerelease []string
	// Build metadata is ignored by comparisons.
	Build []string
}

// Parse parses a version such as "1.2.3", "v1.2.3", "1.2.3-beta.2+sha",
// with surrounding spaces and a leading "v" or "=" allowed. Numbers must
// not have leading zeros and must fit in int64.
func Parse(s string) (Version, error) {
	panic("not implemented")
}

// String formats v canonically, without a "v": "1.2.3-beta.2+sha".
func (v Version) String() string {
	panic("not implemented")
}

// Compare orders versions by semver precedence: -1, 0 or 1. Build metadata
// is ignored; a prerelease is below its release; prerelease identifiers
// compare numerically when both are numeric, else as strings, numeric
// below alphanumeric, a shorter list below a longer one with the same
// prefix.
func Compare(a, b Version) int {
	panic("not implemented")
}

// Range is a parsed npm version range.
type Range struct {
	// Filled in by the implementation.
}

// ParseRange parses an npm range: sets joined by "||"; each set is
// space-separated comparators (<, <=, >, >=, =, or none), hyphen ranges
// ("1.2 - 2.3.4"), x-ranges ("1.x", "1.2.*", "*", "", partial versions
// like "1" or "1.2"), tilde ("~1.2.3") and caret ("^0.2.3") ranges, as
// node-semver defines them. "latest" or other words are an error.
func ParseRange(s string) (Range, error) {
	panic("not implemented")
}

// Contains reports whether v satisfies r with node-semver's default
// prerelease rule: a prerelease version satisfies a comparator set only if
// some comparator in that set has the same major.minor.patch and a
// prerelease itself.
func (r Range) Contains(v Version) bool {
	panic("not implemented")
}

// String is the range as it was given, trimmed.
func (r Range) String() string {
	panic("not implemented")
}

// Satisfies parses version and rng and reports whether the version
// satisfies the range. A parse error of either is returned.
func Satisfies(version, rng string) (bool, error) {
	panic("not implemented")
}
