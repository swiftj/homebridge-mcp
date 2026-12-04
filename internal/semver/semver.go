// Package semver parses semantic versions and npm version ranges, enough
// to check a package's engines (engines.node, engines.homebridge) against
// running versions and to order versions. Standard library only.
package semver

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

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
	orig := s
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "=")
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	v, err := parseFull(s)
	if err != nil {
		return Version{}, fmt.Errorf("invalid version %q: %w", strings.TrimSpace(orig), err)
	}
	return v, nil
}

// parseFull parses "M.m.p[-pre][+build]" with nothing around it.
func parseFull(s string) (Version, error) {
	var v Version
	if i := strings.IndexByte(s, '+'); i >= 0 {
		build, err := identifiers(s[i+1:], false)
		if err != nil {
			return Version{}, fmt.Errorf("build metadata: %w", err)
		}
		v.Build = build
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre, err := identifiers(s[i+1:], true)
		if err != nil {
			return Version{}, fmt.Errorf("prerelease: %w", err)
		}
		v.Prerelease = pre
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Version{}, errors.New("want major.minor.patch")
	}
	nums := [3]*int64{&v.Major, &v.Minor, &v.Patch}
	for i, p := range parts {
		n, err := number(p)
		if err != nil {
			return Version{}, err
		}
		*nums[i] = n
	}
	return v, nil
}

// number parses a non-negative decimal without leading zeros.
func number(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("empty number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("%q is not a number", s)
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("%q has a leading zero", s)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is too large", s)
	}
	return n, nil
}

// identifiers splits dot-separated prerelease or build identifiers.
func identifiers(s string, pre bool) ([]string, error) {
	if s == "" {
		return nil, errors.New("empty")
	}
	ids := strings.Split(s, ".")
	for _, id := range ids {
		if id == "" {
			return nil, errors.New("empty identifier")
		}
		numeric := true
		for i := 0; i < len(id); i++ {
			c := id[i]
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
				numeric = false
			default:
				return nil, fmt.Errorf("invalid character in %q", id)
			}
		}
		if pre && numeric && len(id) > 1 && id[0] == '0' {
			return nil, fmt.Errorf("%q has a leading zero", id)
		}
	}
	return ids, nil
}

// String formats v canonically, without a "v": "1.2.3-beta.2+sha".
func (v Version) String() string {
	var b strings.Builder
	b.WriteString(strconv.FormatInt(v.Major, 10))
	b.WriteByte('.')
	b.WriteString(strconv.FormatInt(v.Minor, 10))
	b.WriteByte('.')
	b.WriteString(strconv.FormatInt(v.Patch, 10))
	if len(v.Prerelease) > 0 {
		b.WriteByte('-')
		b.WriteString(strings.Join(v.Prerelease, "."))
	}
	if len(v.Build) > 0 {
		b.WriteByte('+')
		b.WriteString(strings.Join(v.Build, "."))
	}
	return b.String()
}

// Compare orders versions by semver precedence: -1, 0 or 1. Build metadata
// is ignored; a prerelease is below its release; prerelease identifiers
// compare numerically when both are numeric, else as strings, numeric
// below alphanumeric, a shorter list below a longer one with the same
// prefix.
func Compare(a, b Version) int {
	if c := cmpInt(a.Major, b.Major); c != 0 {
		return c
	}
	if c := cmpInt(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := cmpInt(a.Patch, b.Patch); c != 0 {
		return c
	}
	switch {
	case len(a.Prerelease) == 0 && len(b.Prerelease) == 0:
		return 0
	case len(a.Prerelease) == 0:
		return 1
	case len(b.Prerelease) == 0:
		return -1
	}
	for i := 0; i < len(a.Prerelease) && i < len(b.Prerelease); i++ {
		if c := cmpIdent(a.Prerelease[i], b.Prerelease[i]); c != 0 {
			return c
		}
	}
	return cmpInt(int64(len(a.Prerelease)), int64(len(b.Prerelease)))
}

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func cmpIdent(a, b string) int {
	an, bn := isNumeric(a), isNumeric(b)
	switch {
	case an && bn:
		// Compare by length first so numbers beyond int64 still order.
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if c := cmpInt(int64(len(a)), int64(len(b))); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	case an:
		return -1
	case bn:
		return 1
	}
	return strings.Compare(a, b)
}

// op is a comparator operator.
type op int

const (
	opAny op = iota // matches every version
	opEQ
	opLT
	opLE
	opGT
	opGE
)

type comparator struct {
	op op
	v  Version
}

func (c comparator) matches(v Version) bool {
	if c.op == opAny {
		return true
	}
	d := Compare(v, c.v)
	switch c.op {
	case opEQ:
		return d == 0
	case opLT:
		return d < 0
	case opLE:
		return d <= 0
	case opGT:
		return d > 0
	case opGE:
		return d >= 0
	}
	return false
}

// Range is a parsed npm version range.
type Range struct {
	raw  string
	sets [][]comparator
}

// ParseRange parses an npm range: sets joined by "||"; each set is
// space-separated comparators (<, <=, >, >=, =, or none), hyphen ranges
// ("1.2 - 2.3.4"), x-ranges ("1.x", "1.2.*", "*", "", partial versions
// like "1" or "1.2"), tilde ("~1.2.3") and caret ("^0.2.3") ranges, as
// node-semver defines them. "latest" or other words are an error.
func ParseRange(s string) (Range, error) {
	r := Range{raw: strings.TrimSpace(s)}
	for _, set := range strings.Split(r.raw, "||") {
		cs, err := parseSet(set)
		if err != nil {
			return Range{}, fmt.Errorf("invalid range %q: %w", r.raw, err)
		}
		r.sets = append(r.sets, cs)
	}
	return r, nil
}

// operator prefixes, longest first.
var operators = []string{">=", "<=", "~>", ">", "<", "=", "~", "^"}

func operatorPrefix(s string) string {
	for _, o := range operators {
		if strings.HasPrefix(s, o) {
			return o
		}
	}
	return ""
}

func parseSet(s string) ([]comparator, error) {
	fields := strings.Fields(s)
	// Join a bare operator with the version after it (">= 1.2.3").
	var tokens []string
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if o := operatorPrefix(f); o != "" && o == f {
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("operator %q without a version", f)
			}
			f += fields[i+1]
			i++
		}
		tokens = append(tokens, f)
	}
	if len(tokens) == 0 {
		return []comparator{{op: opAny}}, nil
	}
	var out []comparator
	for i := 0; i < len(tokens); i++ {
		if i+2 < len(tokens) && tokens[i+1] == "-" {
			cs, err := hyphen(tokens[i], tokens[i+2])
			if err != nil {
				return nil, err
			}
			out = append(out, cs...)
			i += 2
			continue
		}
		if tokens[i] == "-" {
			return nil, errors.New("hyphen range without both ends")
		}
		cs, err := parseComparator(tokens[i])
		if err != nil {
			return nil, err
		}
		out = append(out, cs...)
	}
	return out, nil
}

// partial is a version with possibly missing or wildcard parts: -1 marks
// a wildcard or missing part. Prerelease and build only when all three
// numbers are present.
type partial struct {
	major, minor, patch int64
	pre                 []string
}

func isWildcard(s string) bool { return s == "x" || s == "X" || s == "*" }

func parsePartial(s string) (partial, error) {
	s = strings.TrimPrefix(s, "v")
	p := partial{major: -1, minor: -1, patch: -1}
	if s == "" {
		return p, nil
	}
	// A full version with prerelease or build.
	core := s
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		core = s[:i]
	}
	if core != s {
		v, err := parseFull(s)
		if err != nil {
			return p, fmt.Errorf("%q: %w", s, err)
		}
		return partial{major: v.Major, minor: v.Minor, patch: v.Patch, pre: v.Prerelease}, nil
	}
	parts := strings.Split(core, ".")
	if len(parts) > 3 {
		return p, fmt.Errorf("%q: too many parts", s)
	}
	nums := [3]*int64{&p.major, &p.minor, &p.patch}
	wild := false
	for i, part := range parts {
		if isWildcard(part) {
			wild = true
			continue
		}
		if wild {
			return p, fmt.Errorf("%q: number after a wildcard", s)
		}
		n, err := number(part)
		if err != nil {
			return p, fmt.Errorf("%q: %w", s, err)
		}
		*nums[i] = n
	}
	return p, nil
}

func ver(major, minor, patch int64, pre ...string) Version {
	v := Version{Major: major, Minor: minor, Patch: patch}
	if len(pre) > 0 {
		v.Prerelease = pre
	}
	return v
}

func (p partial) version() Version {
	v := Version{Major: max(p.major, 0), Minor: max(p.minor, 0), Patch: max(p.patch, 0)}
	v.Prerelease = p.pre
	return v
}

func parseComparator(tok string) ([]comparator, error) {
	o := operatorPrefix(tok)
	rest := strings.TrimSpace(tok[len(o):])
	p, err := parsePartial(rest)
	if err != nil {
		return nil, err
	}
	switch o {
	case "~", "~>":
		return tilde(p), nil
	case "^":
		return caret(p), nil
	}
	return xrange(o, p), nil
}

func tilde(p partial) []comparator {
	switch {
	case p.major < 0:
		return []comparator{{op: opAny}}
	case p.minor < 0:
		return []comparator{{opGE, ver(p.major, 0, 0)}, {opLT, ver(p.major+1, 0, 0, "0")}}
	default:
		return []comparator{{opGE, p.version()}, {opLT, ver(p.major, p.minor+1, 0, "0")}}
	}
}

func caret(p partial) []comparator {
	switch {
	case p.major < 0:
		return []comparator{{op: opAny}}
	case p.minor < 0:
		return []comparator{{opGE, ver(p.major, 0, 0)}, {opLT, ver(p.major+1, 0, 0, "0")}}
	case p.patch < 0:
		if p.major == 0 {
			return []comparator{{opGE, ver(0, p.minor, 0)}, {opLT, ver(0, p.minor+1, 0, "0")}}
		}
		return []comparator{{opGE, ver(p.major, p.minor, 0)}, {opLT, ver(p.major+1, 0, 0, "0")}}
	}
	lo := comparator{opGE, p.version()}
	switch {
	case p.major != 0:
		return []comparator{lo, {opLT, ver(p.major+1, 0, 0, "0")}}
	case p.minor != 0:
		return []comparator{lo, {opLT, ver(0, p.minor+1, 0, "0")}}
	default:
		return []comparator{lo, {opLT, ver(0, 0, p.patch+1, "0")}}
	}
}

func xrange(o string, p partial) []comparator {
	full := p.patch >= 0
	if full {
		var c op
		switch o {
		case "", "=":
			c = opEQ
		case "<":
			c = opLT
		case "<=":
			c = opLE
		case ">":
			c = opGT
		case ">=":
			c = opGE
		}
		return []comparator{{c, p.version()}}
	}
	if p.major < 0 {
		if o == "<" || o == ">" {
			// Nothing is below or above everything.
			return []comparator{{opLT, ver(0, 0, 0, "0")}}
		}
		return []comparator{{op: opAny}}
	}
	// next is the first version past the partial.
	next := ver(p.major+1, 0, 0)
	if p.minor >= 0 {
		next = ver(p.major, p.minor+1, 0)
	}
	switch o {
	case ">":
		return []comparator{{opGE, next}}
	case ">=":
		return []comparator{{opGE, p.version()}}
	case "<":
		return []comparator{{opLT, ver(p.major, max(p.minor, 0), 0, "0")}}
	case "<=":
		return []comparator{{opLT, ver(next.Major, next.Minor, 0, "0")}}
	}
	// "" or "=": the whole x-range.
	return []comparator{{opGE, p.version()}, {opLT, ver(next.Major, next.Minor, 0, "0")}}
}

func hyphen(from, to string) ([]comparator, error) {
	if operatorPrefix(from) != "" || operatorPrefix(to) != "" {
		return nil, errors.New("operator in a hyphen range")
	}
	lo, err := parsePartial(from)
	if err != nil {
		return nil, err
	}
	hi, err := parsePartial(to)
	if err != nil {
		return nil, err
	}
	var out []comparator
	if lo.major >= 0 {
		out = append(out, comparator{opGE, lo.version()})
	}
	switch {
	case hi.major < 0:
	case hi.minor < 0:
		out = append(out, comparator{opLT, ver(hi.major+1, 0, 0, "0")})
	case hi.patch < 0:
		out = append(out, comparator{opLT, ver(hi.major, hi.minor+1, 0, "0")})
	default:
		out = append(out, comparator{opLE, hi.version()})
	}
	if len(out) == 0 {
		out = append(out, comparator{op: opAny})
	}
	return out, nil
}

// Contains reports whether v satisfies r with node-semver's default
// prerelease rule: a prerelease version satisfies a comparator set only if
// some comparator in that set has the same major.minor.patch and a
// prerelease itself.
func (r Range) Contains(v Version) bool {
	for _, set := range r.sets {
		if setContains(set, v) {
			return true
		}
	}
	return false
}

func setContains(set []comparator, v Version) bool {
	for _, c := range set {
		if !c.matches(v) {
			return false
		}
	}
	if len(v.Prerelease) == 0 {
		return true
	}
	for _, c := range set {
		if c.op == opAny || len(c.v.Prerelease) == 0 {
			continue
		}
		if c.v.Major == v.Major && c.v.Minor == v.Minor && c.v.Patch == v.Patch {
			return true
		}
	}
	return false
}

// String is the range as it was given, trimmed.
func (r Range) String() string {
	return r.raw
}

// Satisfies parses version and rng and reports whether the version
// satisfies the range. A parse error of either is returned.
func Satisfies(version, rng string) (bool, error) {
	v, err := Parse(version)
	if err != nil {
		return false, err
	}
	r, err := ParseRange(rng)
	if err != nil {
		return false, err
	}
	return r.Contains(v), nil
}
