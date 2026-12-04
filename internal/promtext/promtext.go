// Package promtext writes the Prometheus text exposition format (version
// 0.0.4) and keeps labelled counters, for /metrics (docs/services.md,
// Prometheus metrics). Standard library only.
package promtext

import (
	"io"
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
type Writer struct {
	// unexported fields
}

// NewWriter returns a Writer on w.
func NewWriter(w io.Writer) *Writer {
	panic("not implemented")
}

// Family starts a family: "# HELP name help" (help escaped: backslash and
// newline) and "# TYPE name typ". A name that is not valid
// ([a-zA-Z_:][a-zA-Z0-9_:]*), a type other than Gauge or Counter, or a
// family started twice, is an error.
func (w *Writer) Family(name, help, typ string) {
	panic("not implemented")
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
	panic("not implemented")
}

// Err returns the first error.
func (w *Writer) Err() error {
	panic("not implemented")
}

// Counters are labelled counters, safe for concurrent use.
type Counters struct {
	// unexported fields
}

// Inc adds 1 to the counter of name with labels (order matters only for
// output; equal label sets in any order are the same counter).
func (c *Counters) Inc(name string, labels ...Label) {
	panic("not implemented")
}

// Add adds v (>= 0; negative is ignored) to the counter.
func (c *Counters) Add(name string, v float64, labels ...Label) {
	panic("not implemented")
}

// CounterValue is one counter.
type CounterValue struct {
	Labels []Label // sorted by name
	Value  float64
}

// Snapshot returns the counters of name, sorted by their labels.
func (c *Counters) Snapshot(name string) []CounterValue {
	panic("not implemented")
}
