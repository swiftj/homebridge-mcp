package recorder

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Unresponsive limits.
const (
	minNameLen       = 3
	maxQuote         = 200
	staleMinChanges  = 6
	staleFactor      = 4
	staleMinAge      = time.Hour
	maxStaleInterval = 200 // change intervals kept per characteristic
)

// unrAcc is what Unresponsive gathers about one live accessory.
type unrAcc struct {
	ref       AccessoryRef
	nameLower string // "" when too short to match

	unreachable   bool // the latest event was EventUnreachable
	unreachableAt time.Time

	logCount   int
	logErrors  int
	logLatest  string
	logLatestT time.Time

	values map[string]*staleAcc // by characteristic type
}

// staleAcc tracks the changes of one numeric characteristic.
type staleAcc struct {
	last       float64
	has        bool
	lastChange time.Time
	changes    int
	intervals  []time.Duration // ring of the latest maxStaleInterval
	next       int
}

func (a *staleAcc) add(t time.Time, v float64) {
	if !a.has {
		a.last, a.has, a.lastChange = v, true, t
		return
	}
	if v == a.last {
		return
	}
	a.last = v
	if d := t.Sub(a.lastChange); d >= 0 {
		if len(a.intervals) < maxStaleInterval {
			a.intervals = append(a.intervals, d)
		} else {
			a.intervals[a.next] = d
			a.next = (a.next + 1) % maxStaleInterval
		}
	}
	a.lastChange = t
	a.changes++
}

func (a *staleAcc) median() time.Duration {
	if len(a.intervals) == 0 {
		return 0
	}
	s := slices.Clone(a.intervals)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func unresponsive(s Scanner, from, to time.Time, live []AccessoryRef) ([]Finding, error) {
	accs := make([]*unrAcc, len(live))
	byID := map[string][]*unrAcc{}
	var named []*unrAcc
	for i, ref := range live {
		a := &unrAcc{ref: ref, values: map[string]*staleAcc{}}
		if utf8.RuneCountInString(strings.TrimSpace(ref.ServiceName)) >= minNameLen {
			a.nameLower = strings.ToLower(strings.TrimSpace(ref.ServiceName))
			named = append(named, a)
		}
		accs[i] = a
		if ref.UniqueID != "" {
			byID[ref.UniqueID] = append(byID[ref.UniqueID], a)
		}
	}

	err := s.Scan(from, to, func(r Record) bool {
		switch r.Kind {
		case KindEvent:
			if r.Event != EventUnreachable && r.Event != EventReachable {
				return true
			}
			for _, a := range byID[r.ID] {
				a.unreachable = r.Event == EventUnreachable
				if a.unreachable {
					a.unreachableAt = r.Time
				}
			}
		case KindValue:
			f, ok := r.Value.(float64) // numeric only: booleans do not drift
			if !ok || r.Type == "" {
				return true
			}
			for _, a := range byID[r.ID] {
				v := a.values[r.Type]
				if v == nil {
					v = &staleAcc{}
					a.values[r.Type] = v
				}
				v.add(r.Time, f)
			}
		case KindLog:
			text, _ := r.Data["text"].(string)
			if text == "" || len(named) == 0 {
				return true
			}
			lower := strings.ToLower(text)
			level, _ := r.Data["level"].(string)
			for _, a := range named {
				if !containsWord(lower, a.nameLower) {
					continue
				}
				a.logCount++
				if level == "error" {
					a.logErrors++
				}
				if !r.Time.Before(a.logLatestT) {
					a.logLatest, a.logLatestT = text, r.Time
				}
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}

	out := []Finding{}
	for _, a := range accs {
		if f, ok := a.finding(to); ok {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(x, y Finding) int {
		return cmp.Or(cmp.Compare(x.Group, y.Group), cmp.Compare(x.ServiceName, y.ServiceName), cmp.Compare(x.UniqueID, y.UniqueID))
	})
	return out, nil
}

// finding is the evidence gathered for a, if any.
func (a *unrAcc) finding(to time.Time) (Finding, bool) {
	f := Finding{AccessoryRef: a.ref}
	switch {
	case a.ref.Unreachable && a.unreachable:
		f.Reasons = append(f.Reasons, Reason{Kind: ReasonUnreachable, At: to,
			Detail: "not answering now; unreachable since " + fmtTime(a.unreachableAt)})
	case a.ref.Unreachable:
		f.Reasons = append(f.Reasons, Reason{Kind: ReasonUnreachable, At: to, Detail: "not answering now"})
	case a.unreachable:
		f.Reasons = append(f.Reasons, Reason{Kind: ReasonUnreachable, At: a.unreachableAt,
			Detail: "went unreachable at " + fmtTime(a.unreachableAt) + " and has not come back"})
	}
	if a.logCount > 0 {
		f.Reasons = append(f.Reasons, Reason{Kind: ReasonLogErrors, At: a.logLatestT,
			Detail: fmt.Sprintf("%s naming it; latest: %q", logCounts(a.logErrors, a.logCount-a.logErrors), cut(a.logLatest, maxQuote))})
	}
	types := make([]string, 0, len(a.values))
	for t := range a.values {
		types = append(types, t)
	}
	slices.Sort(types)
	for _, t := range types {
		v := a.values[t]
		if v.changes < staleMinChanges {
			continue
		}
		med, age := v.median(), to.Sub(v.lastChange)
		if age < staleMinAge || age <= staleFactor*med {
			continue
		}
		f.Reasons = append(f.Reasons, Reason{Kind: ReasonStale, At: v.lastChange,
			Detail: fmt.Sprintf("%s has not changed for %s; it usually changes every %s", t, fmtDuration(age), fmtDuration(med))})
	}
	return f, len(f.Reasons) > 0
}

// logCounts says how many log errors and warnings there were.
func logCounts(errs, warns int) string {
	plural := func(n int, word string) string {
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	}
	switch {
	case errs > 0 && warns > 0:
		return plural(errs, "log error") + " and " + plural(warns, "warning")
	case errs > 0:
		return plural(errs, "log error")
	default:
		return plural(warns, "log warning")
	}
}

// containsWord reports whether text contains word as a whole word: not
// directly preceded or followed by a letter, digit or underscore where the
// word itself begins or ends with one. Both are already lower case.
func containsWord(text, word string) bool {
	if word == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(word)
	last, _ := utf8.DecodeLastRuneInString(word)
	for i := 0; i <= len(text)-len(word); {
		j := strings.Index(text[i:], word)
		if j < 0 {
			return false
		}
		j += i
		end := j + len(word)
		before, _ := utf8.DecodeLastRuneInString(text[:j])
		after, _ := utf8.DecodeRuneInString(text[end:])
		okStart := j == 0 || !isWordRune(first) || !isWordRune(before)
		okEnd := end == len(text) || !isWordRune(last) || !isWordRune(after)
		if okStart && okEnd {
			return true
		}
		_, size := utf8.DecodeRuneInString(text[j:])
		i = j + size
	}
	return false
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func fmtTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// fmtDuration is a short human duration: "45s", "10m", "3h10m", "2d4h".
func fmtDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return d.Round(time.Second).String()
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Round(time.Minute)/time.Minute))
	case d < 48*time.Hour:
		d = d.Round(time.Minute)
		h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	default:
		d = d.Round(time.Hour)
		days, h := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour)
		if h == 0 {
			return fmt.Sprintf("%dd", days)
		}
		return fmt.Sprintf("%dd%dh", days, h)
	}
}
