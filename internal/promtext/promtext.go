// Package promtext writes the Prometheus text exposition format (version
// 0.0.4) and keeps labelled counters, for /metrics (docs/services.md,
// Prometheus metrics). Standard library only.
package promtext

import (
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ContentType is the Content-Type of the format.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

// Metric types.
const (
	Gauge   = "gauge"
	Counter = "counter"
)

// Label is one label pair.
type Label struct {
	Name, Value string
}

// Writer writes metric families. Each family is written once: Family
// writes its HELP and TYPE lines, then Sample writes samples of that
// family. Errors are sticky: after the first, writes do nothing and Err
// returns it.
//
// A Writer is not safe for concurrent use. Help text with invalid UTF-8
// has it replaced, like label values; a Sample before any Family is an
// error.
type Writer struct {
	w        io.Writer
	err      error
	families map[string]bool
	family   string // the current family's name, "" before the first
}

// NewWriter returns a Writer on w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w, families: map[string]bool{}}
}

var (
	metricName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	labelName  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	valueEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
)

// Family starts a family: "# HELP name help" (help escaped: backslash and
// newline) and "# TYPE name typ". A name that is not valid
// ([a-zA-Z_:][a-zA-Z0-9_:]*), a type other than Gauge or Counter, or a
// family started twice, is an error.
func (w *Writer) Family(name, help, typ string) {
	if w.err != nil {
		return
	}
	switch {
	case !metricName.MatchString(name):
		w.err = fmt.Errorf("promtext: invalid metric name %q", name)
		return
	case typ != Gauge && typ != Counter:
		w.err = fmt.Errorf("promtext: family %s: invalid type %q", name, typ)
		return
	case w.families[name]:
		w.err = fmt.Errorf("promtext: family %s written twice", name)
		return
	}
	w.families[name] = true
	w.family = name
	help = helpEscaper.Replace(strings.ToValidUTF8(help, "�"))
	w.write("# HELP " + name + " " + help + "\n# TYPE " + name + " " + typ + "\n")
}

// Sample writes "name{labels} value" for the current family (name must
// be the family's name, or for a counter the family name, which the
// caller should end in "_total"). Label names must be valid
// ([a-zA-Z_][a-zA-Z0-9_]*, not starting with "__") and unique within the
// sample; values are escaped (backslash, double quote, newline) and
// invalid UTF-8 is replaced. Values are formatted with strconv 'g' -1;
// NaN and ±Inf as "NaN", "+Inf", "-Inf". Labels are written in the order
// given.
func (w *Writer) Sample(name string, labels []Label, value float64) {
	if w.err != nil {
		return
	}
	if w.family == "" {
		w.err = fmt.Errorf("promtext: sample %q before any family", name)
		return
	}
	if name != w.family {
		w.err = fmt.Errorf("promtext: sample %q in family %s", name, w.family)
		return
	}
	var b strings.Builder
	b.WriteString(name)
	if len(labels) > 0 {
		seen := make(map[string]bool, len(labels))
		b.WriteByte('{')
		for i, l := range labels {
			if !labelName.MatchString(l.Name) || strings.HasPrefix(l.Name, "__") {
				w.err = fmt.Errorf("promtext: sample %s: invalid label name %q", name, l.Name)
				return
			}
			if seen[l.Name] {
				w.err = fmt.Errorf("promtext: sample %s: duplicate label %q", name, l.Name)
				return
			}
			seen[l.Name] = true
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(l.Name)
			b.WriteString(`="`)
			b.WriteString(valueEscaper.Replace(strings.ToValidUTF8(l.Value, "�")))
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(formatValue(value))
	b.WriteByte('\n')
	w.write(b.String())
}

// formatValue formats a sample value.
func formatValue(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// write writes s, keeping the first error. A short write without an
// error is reported as io.ErrShortWrite.
func (w *Writer) write(s string) {
	n, err := io.WriteString(w.w, s)
	if err == nil && n < len(s) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = fmt.Errorf("promtext: %w", err)
	}
}

// Err returns the first error.
func (w *Writer) Err() error {
	return w.err
}

// Counters are labelled counters, safe for concurrent use.
//
// The zero value is ready to use. A Counters must not be copied after
// first use.
type Counters struct {
	mu sync.Mutex
	// byName maps a counter name to its counters, keyed by labels.
	byName map[string]map[string]*CounterValue
}

// Inc adds 1 to the counter of name with labels (order matters only for
// output; equal label sets in any order are the same counter).
func (c *Counters) Inc(name string, labels ...Label) {
	c.Add(name, 1, labels...)
}

// Add adds v (>= 0; negative is ignored) to the counter.
//
// NaN and +Inf are ignored too, so a counter stays finite.
func (c *Counters) Add(name string, v float64, labels ...Label) {
	if !(v >= 0) || math.IsInf(v, 1) {
		return
	}
	sorted := sortLabels(labels)
	key := labelKey(sorted)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byName == nil {
		c.byName = map[string]map[string]*CounterValue{}
	}
	m := c.byName[name]
	if m == nil {
		m = map[string]*CounterValue{}
		c.byName[name] = m
	}
	cv := m[key]
	if cv == nil {
		cv = &CounterValue{Labels: sorted}
		m[key] = cv
	}
	cv.Value += v
}

// sortLabels returns a copy of labels sorted by name, then value.
func sortLabels(labels []Label) []Label {
	out := append([]Label(nil), labels...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Value < out[j].Value
	})
	return out
}

// labelKey encodes sorted labels without ambiguity: each string is
// written with its length.
func labelKey(labels []Label) string {
	var b strings.Builder
	for _, l := range labels {
		b.WriteString(strconv.Itoa(len(l.Name)))
		b.WriteByte(':')
		b.WriteString(l.Name)
		b.WriteString(strconv.Itoa(len(l.Value)))
		b.WriteByte(':')
		b.WriteString(l.Value)
	}
	return b.String()
}

// CounterValue is one counter.
type CounterValue struct {
	Labels []Label // sorted by name
	Value  float64
}

// Snapshot returns the counters of name, sorted by their labels.
//
// Label lists are compared pair by pair (name, then value); a list that
// is a prefix of another comes first. The result is a copy, nil when name
// has no counters.
func (c *Counters) Snapshot(name string) []CounterValue {
	c.mu.Lock()
	m := c.byName[name]
	var out []CounterValue
	for _, cv := range m {
		out = append(out, CounterValue{Labels: append([]Label(nil), cv.Labels...), Value: cv.Value})
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return lessLabels(out[i].Labels, out[j].Labels) })
	return out
}

// lessLabels orders label lists.
func lessLabels(a, b []Label) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i].Name != b[i].Name {
			return a[i].Name < b[i].Name
		}
		if a[i].Value != b[i].Value {
			return a[i].Value < b[i].Value
		}
	}
	return len(a) < len(b)
}
