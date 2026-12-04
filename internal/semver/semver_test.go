package semver

import (
	"reflect"
	"sort"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in   string
		want Version
	}{
		{"1.2.3", Version{Major: 1, Minor: 2, Patch: 3}},
		{"v1.2.3", Version{Major: 1, Minor: 2, Patch: 3}},
		{"=1.2.3", Version{Major: 1, Minor: 2, Patch: 3}},
		{"  1.2.3 \n", Version{Major: 1, Minor: 2, Patch: 3}},
		{"0.0.0", Version{}},
		{"1.2.3-beta.2", Version{Major: 1, Minor: 2, Patch: 3, Prerelease: []string{"beta", "2"}}},
		{"1.2.3-beta.2+sha.5114f85", Version{Major: 1, Minor: 2, Patch: 3, Prerelease: []string{"beta", "2"}, Build: []string{"sha", "5114f85"}}},
		{"1.2.3+build", Version{Major: 1, Minor: 2, Patch: 3, Build: []string{"build"}}},
		{"1.0.0-x-y-z.--", Version{Major: 1, Prerelease: []string{"x-y-z", "--"}}},
		{"1.0.0-0A.is.legal", Version{Major: 1, Prerelease: []string{"0A", "is", "legal"}}},
		{"1.0.0+0.build.1-rc.10000aaa-kk-0.1", Version{Major: 1, Build: []string{"0", "build", "1-rc", "10000aaa-kk-0", "1"}}},
		{"9223372036854775807.0.0", Version{Major: 9223372036854775807}},
		{"22.11.0", Version{Major: 22, Minor: 11}},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.in, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Parse(%q) = %#v, want %#v", tt.in, got, tt.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{
		"", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03", "1.2.3-01",
		"1.2.3-", "1.2.3+", "1.2.3-beta..1", "1.2.3-be_ta", "a.b.c", "latest",
		"9223372036854775808.0.0", "-1.2.3", "1.2.3 4", "v", "1.x.0", ">=1.2.3",
	} {
		if v, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %v, want an error", in, v)
		}
	}
}

func TestString(t *testing.T) {
	for in, want := range map[string]string{
		"v1.2.3":         "1.2.3",
		"1.2.3-beta.2":   "1.2.3-beta.2",
		"1.2.3-rc.1+abc": "1.2.3-rc.1+abc",
		" =0.0.1+b.2 ":   "0.0.1+b.2",
	} {
		v, err := Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := v.String(); got != want {
			t.Errorf("Parse(%q).String() = %q, want %q", in, got, want)
		}
	}
}

func TestCompare(t *testing.T) {
	// Ascending precedence, the semver.org example plus a few more.
	ordered := []string{
		"0.0.0-0",
		"0.0.1",
		"0.1.0",
		"1.0.0-0",
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
		"1.0.1",
		"1.1.0",
		"1.10.0",
		"2.0.0-beta.0",
		"2.0.0",
		"10.0.0",
	}
	vs := make([]Version, len(ordered))
	for i, s := range ordered {
		v, err := Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		vs[i] = v
	}
	for i := range vs {
		for j := range vs {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := Compare(vs[i], vs[j]); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	// Reversed input sorts back into order.
	shuffled := make([]Version, 0, len(vs))
	for i := len(vs) - 1; i >= 0; i-- {
		shuffled = append(shuffled, vs[i])
	}
	sort.SliceStable(shuffled, func(i, j int) bool { return Compare(shuffled[i], shuffled[j]) < 0 })
	for i := range vs {
		if shuffled[i].String() != vs[i].String() {
			t.Fatalf("sorted[%d] = %s, want %s", i, shuffled[i], vs[i])
		}
	}
	a, _ := Parse("1.2.3+a")
	b, _ := Parse("1.2.3+b")
	if Compare(a, b) != 0 {
		t.Error("build metadata should not affect comparison")
	}
	big1, _ := Parse("1.0.0-99999999999999999999")
	big2, _ := Parse("1.0.0-100000000000000000000")
	if Compare(big1, big2) != -1 {
		t.Error("large numeric identifiers should compare numerically")
	}
}

func TestSatisfies(t *testing.T) {
	tests := []struct {
		rng, version string
		want         bool
	}{
		// Empty and star.
		{"", "1.2.3", true},
		{"*", "0.0.0", true},
		{"*", "22.11.0", true},
		{"x", "3.4.5", true},
		{"  ", "1.0.0", true},
		{"*", "1.0.0-beta", false},
		{"", "2.0.0-beta.1", false},

		// Exact and primitive comparators.
		{"1.2.3", "1.2.3", true},
		{"1.2.3", "1.2.4", false},
		{"=1.2.3", "1.2.3", true},
		{"v1.2.3", "1.2.3", true},
		{">1.2.3", "1.2.4", true},
		{">1.2.3", "1.2.3", false},
		{">=1.2.3", "1.2.3", true},
		{"<1.2.3", "1.2.2", true},
		{"<1.2.3", "1.2.3", false},
		{"<=1.2.3", "1.2.3", true},
		{">= 1.2.3", "1.2.3", true},
		{">= 1.2.3", "1.2.2", false},
		{"> 1.2.3 < 2", "1.9.9", true},
		{">=1.2.3 <2.0.0", "2.0.0", false},
		{">=1.2.3 <2.0.0", "1.5.0", true},
		{"<2.0.0", "2.0.0-beta", false},
		{">=1.0.0 <=1.0.0", "1.0.0", true},

		// Partial versions in comparators.
		{">=1.2", "1.2.0", true},
		{">=1.2", "1.1.9", false},
		{">1.2", "1.2.9", false},
		{">1.2", "1.3.0", true},
		{">1", "1.9.9", false},
		{">1", "2.0.0", true},
		{"<1.2", "1.1.9", true},
		{"<1.2", "1.2.0", false},
		{"<1.2", "1.2.0-beta", false},
		{"<1", "0.9.9", true},
		{"<1", "1.0.0", false},
		{"<=1.2", "1.2.9", true},
		{"<=1.2", "1.3.0", false},
		{"<=1", "1.9.9", true},
		{"<=1", "2.0.0", false},
		{">=1", "1.0.0", true},
		{">=1", "0.9.0", false},
		{">*", "1.0.0", false},
		{"<*", "1.0.0", false},
		{">=*", "1.0.0", true},

		// X-ranges.
		{"1.x", "1.0.0", true},
		{"1.x", "1.99.0", true},
		{"1.x", "2.0.0", false},
		{"1.X", "1.5.0", true},
		{"1.*", "1.5.0", true},
		{"1.2.x", "1.2.9", true},
		{"1.2.*", "1.3.0", false},
		{"1", "1.4.0", true},
		{"1", "2.0.0", false},
		{"1.2", "1.2.7", true},
		{"1.2", "1.3.0", false},
		{"1.x.x", "1.2.3", true},
		{"1.x", "1.1.0-beta", false},

		// Tilde.
		{"~1.2.3", "1.2.3", true},
		{"~1.2.3", "1.2.9", true},
		{"~1.2.3", "1.3.0", false},
		{"~1.2.3", "1.2.2", false},
		{"~1.2", "1.2.0", true},
		{"~1.2", "1.3.0", false},
		{"~1", "1.9.0", true},
		{"~1", "2.0.0", false},
		{"~0.2.3", "0.2.9", true},
		{"~0.2.3", "0.3.0", false},
		{"~0", "0.9.9", true},
		{"~ 1.2.3", "1.2.4", true},
		{"~>1.2.3", "1.2.4", true},
		{"~1.2.3-beta.2", "1.2.3-beta.4", true},
		{"~1.2.3-beta.2", "1.2.3-beta.1", false},
		{"~1.2.3-beta.2", "1.2.4-beta.2", false},
		{"~1.2.3-beta.2", "1.2.5", true},
		{"~*", "3.0.0", true},

		// Caret.
		{"^1.2.3", "1.2.3", true},
		{"^1.2.3", "1.9.9", true},
		{"^1.2.3", "2.0.0", false},
		{"^1.2.3", "1.2.2", false},
		{"^0.2.3", "0.2.3", true},
		{"^0.2.3", "0.2.9", true},
		{"^0.2.3", "0.3.0", false},
		{"^0.0.3", "0.0.3", true},
		{"^0.0.3", "0.0.4", false},
		{"^1.2.3-beta.2", "1.2.3-beta.4", true},
		{"^1.2.3-beta.2", "1.2.4-beta.2", false},
		{"^1.2.3-beta.2", "1.3.0", true},
		{"^0.0.3-beta", "0.0.3-pr.2", true},
		{"^0.0.3-beta", "0.0.4", false},
		{"^1.2.x", "1.9.0", true},
		{"^1.2.x", "1.1.0", false},
		{"^1.2", "1.2.0", true},
		{"^0.0.x", "0.0.9", true},
		{"^0.0.x", "0.1.0", false},
		{"^0.0", "0.0.1", true},
		{"^0.x", "0.9.0", true},
		{"^0.x", "1.0.0", false},
		{"^0.1", "0.1.5", true},
		{"^0.1", "0.2.0", false},
		{"^1.x", "1.5.0", true},
		{"^1", "1.9.9", true},
		{"^1", "2.0.0-beta", false},
		{"^0", "0.9.9", true},
		{"^0", "1.0.0", false},
		{"^ 1.2.3", "1.3.0", true},
		{"^*", "4.0.0", true},

		// Hyphen ranges.
		{"1.2.3 - 2.3.4", "1.2.3", true},
		{"1.2.3 - 2.3.4", "2.3.4", true},
		{"1.2.3 - 2.3.4", "2.3.5", false},
		{"1.2 - 2.3.4", "1.2.0", true},
		{"1.2 - 2.3.4", "1.1.9", false},
		{"1.2.3 - 2.3", "2.3.9", true},
		{"1.2.3 - 2.3", "2.4.0", false},
		{"1.2.3 - 2", "2.9.9", true},
		{"1.2.3 - 2", "3.0.0", false},
		{"1.2.3 - 2", "3.0.0-beta", false},
		{"* - 2", "0.0.1", true},
		{"1 - *", "9.0.0", true},
		{"1.0.0-beta - 1.0.0", "1.0.0-beta.2", true},

		// Unions.
		{"1.2.3 || 2.x", "2.5.0", true},
		{"1.2.3 || 2.x", "1.2.3", true},
		{"1.2.3 || 2.x", "1.2.4", false},
		{"<1 || >=3", "2.0.0", false},
		{"<1 || >=3", "0.5.0", true},
		{"||", "1.0.0", true},
		{" ^1.0.0  ||  ^2.0.0 ", "2.1.0", true},

		// Prerelease rule.
		{">=1.0.0-alpha", "1.0.0-beta", true},
		{">=1.0.0-alpha", "1.0.1-beta", false},
		{">=1.0.0-alpha", "1.0.1", true},
		{">1.2.3-alpha.3", "1.2.3-alpha.7", true},
		{">1.2.3-alpha.3", "3.4.5-alpha.9", false},
		{">=1.2.3", "1.2.4-beta", false},
		{"1.2.3-beta.1", "1.2.3-beta.1", true},

		// engines strings Homebridge plugins use.
		{"^1.6.0 || ^2.0.0-beta.0", "1.8.5", true},
		{"^1.6.0 || ^2.0.0-beta.0", "1.5.0", false},
		{"^1.6.0 || ^2.0.0-beta.0", "2.0.0-beta.27", true},
		{"^1.6.0 || ^2.0.0-beta.0", "2.0.0", true},
		{"^1.6.0 || ^2.0.0-beta.0", "2.1.0", true},
		{"^1.6.0 || ^2.0.0-beta.0", "2.1.0-beta.1", false},
		{"^1.6.0 || ^2.0.0-beta.0", "3.0.0", false},
		{">=18.15.0", "18.15.0", true},
		{">=18.15.0", "18.14.2", false},
		{">=18.15.0", "22.11.0", true},
		{"^18.15.0 || ^20.7.0 || ^22", "18.20.4", true},
		{"^18.15.0 || ^20.7.0 || ^22", "18.14.0", false},
		{"^18.15.0 || ^20.7.0 || ^22", "20.6.1", false},
		{"^18.15.0 || ^20.7.0 || ^22", "20.18.0", true},
		{"^18.15.0 || ^20.7.0 || ^22", "22.0.0", true},
		{"^18.15.0 || ^20.7.0 || ^22", "22.11.0", true},
		{"^18.15.0 || ^20.7.0 || ^22", "21.7.3", false},
		{"^18.15.0 || ^20.7.0 || ^22", "24.0.0", false},
		{">=1.3.5", "1.3.5", true},
		{">=1.3.5", "1.3.4", false},
		{">=1.3.5", "2.0.0-beta.1", false},
		{">=1.3.5", "1.8.5", true},
		{"^1.8.0 || ^2.0.0", "1.8.0", true},
		{"^1.8.0 || ^2.0.0", "1.7.9", false},
		{"^1.8.0 || ^2.0.0", "2.0.0-beta.10", false},
		{"^1.8.0 || ^2.0.0", "2.3.1", true},
		{"*", "1.8.5", true},
		{"", "22.11.0", true},
		{">=14.18.1", "22.11.0", true},
		{"^18 || ^20 || ^22", "20.0.0", true},
		{"^18 || ^20 || ^22", "19.9.0", false},
		{">=1.6.0", "1.10.0", true},
	}
	for _, tt := range tests {
		got, err := Satisfies(tt.version, tt.rng)
		if err != nil {
			t.Errorf("Satisfies(%q, %q): %v", tt.version, tt.rng, err)
			continue
		}
		if got != tt.want {
			t.Errorf("Satisfies(%q, %q) = %v, want %v", tt.version, tt.rng, got, tt.want)
		}
	}
}

func TestParseRangeErrors(t *testing.T) {
	for _, in := range []string{
		"latest", "next", "beta", ">=", "1.2.3 -", "- 1.2.3", ">=a.b.c", "^01.2.3",
		"1.2.3.4", "~1.x.3", ">=1.2.3 foo", "1.2.3 - >2", "^1.2-beta",
	} {
		if _, err := ParseRange(in); err == nil {
			t.Errorf("ParseRange(%q) succeeded, want an error", in)
		}
	}
	if _, err := Satisfies("not.a.version", "*"); err == nil {
		t.Error("Satisfies with a bad version should fail")
	}
}

func TestRangeString(t *testing.T) {
	r, err := ParseRange("  ^1.6.0 || ^2.0.0-beta.0 \t")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.String(), "^1.6.0 || ^2.0.0-beta.0"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestZeroRange(t *testing.T) {
	var r Range
	if r.Contains(Version{Major: 1}) {
		t.Error("the zero Range should contain nothing")
	}
}
