package promtext

import (
	"bytes"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestWriterOutput(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	w.Family("homebridge_up", "Whether Homebridge is running.", Gauge)
	w.Sample("homebridge_up", nil, 1)
	w.Family("homebridge_mcp_tool_calls_total", "Tool calls by tool and outcome.\nSecond line with a \\ backslash and \"quotes\".", Counter)
	w.Sample("homebridge_mcp_tool_calls_total", []Label{{"tool", "get_status"}, {"outcome", "ok"}}, 42)
	w.Sample("homebridge_mcp_tool_calls_total", []Label{{"tool", "restart"}, {"outcome", "error"}}, 0)
	w.Family("homebridge_characteristic_value", "", Gauge)
	w.Sample("homebridge_characteristic_value", []Label{
		{"accessory", `Lamp "Big" \ desk` + "\nline"},
		{"room", "Küche"},
		{"bad", "a\xffb"},
	}, 21.5)
	w.Sample("homebridge_characteristic_value", []Label{{"x", ""}}, -0.000125)
	w.Sample("homebridge_characteristic_value", nil, 1e21)
	w.Sample("homebridge_characteristic_value", nil, math.NaN())
	w.Sample("homebridge_characteristic_value", nil, math.Inf(1))
	w.Sample("homebridge_characteristic_value", nil, math.Inf(-1))
	w.Sample("homebridge_characteristic_value", []Label{}, 123456789)
	w.Family("ns:sub_metric", "x\ty", Gauge)
	w.Sample("ns:sub_metric", []Label{{"_private", "v"}}, 0.1)
	if err := w.Err(); err != nil {
		t.Fatal(err)
	}
	want := `# HELP homebridge_up Whether Homebridge is running.
# TYPE homebridge_up gauge
homebridge_up 1
# HELP homebridge_mcp_tool_calls_total Tool calls by tool and outcome.\nSecond line with a \\ backslash and "quotes".
# TYPE homebridge_mcp_tool_calls_total counter
homebridge_mcp_tool_calls_total{tool="get_status",outcome="ok"} 42
homebridge_mcp_tool_calls_total{tool="restart",outcome="error"} 0
# HELP homebridge_characteristic_value` + " " /* empty help keeps its separator */ + `
# TYPE homebridge_characteristic_value gauge
homebridge_characteristic_value{accessory="Lamp \"Big\" \\ desk\nline",room="Küche",bad="a` + "�" + `b"} 21.5
homebridge_characteristic_value{x=""} -0.000125
homebridge_characteristic_value 1e+21
homebridge_characteristic_value NaN
homebridge_characteristic_value +Inf
homebridge_characteristic_value -Inf
homebridge_characteristic_value 1.23456789e+08
# HELP ns:sub_metric x	y
# TYPE ns:sub_metric gauge
ns:sub_metric{_private="v"} 0.1
`
	if got := buf.String(); got != want {
		t.Errorf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriterErrors(t *testing.T) {
	tests := []struct {
		name string
		run  func(w *Writer)
		want string // substring of the error
	}{
		{"empty name", func(w *Writer) { w.Family("", "h", Gauge) }, "invalid metric name"},
		{"name starts with digit", func(w *Writer) { w.Family("1abc", "h", Gauge) }, "invalid metric name"},
		{"name with hyphen", func(w *Writer) { w.Family("a-b", "h", Gauge) }, "invalid metric name"},
		{"name with unicode", func(w *Writer) { w.Family("tempé", "h", Gauge) }, "invalid metric name"},
		{"name with space", func(w *Writer) { w.Family("a b", "h", Gauge) }, "invalid metric name"},
		{"bad type", func(w *Writer) { w.Family("a", "h", "histogram") }, "invalid type"},
		{"empty type", func(w *Writer) { w.Family("a", "h", "") }, "invalid type"},
		{"duplicate family", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Family("b", "h", Gauge)
			w.Family("a", "h", Gauge)
		}, "written twice"},
		{"sample before family", func(w *Writer) { w.Sample("a", nil, 1) }, "before any family"},
		{"sample of other family", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Family("b", "h", Gauge)
			w.Sample("a", nil, 1)
		}, `sample "a" in family b`},
		{"counter sample with suffix", func(w *Writer) {
			w.Family("c", "h", Counter)
			w.Sample("c_total", nil, 1)
		}, "in family c"},
		{"empty label name", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Sample("a", []Label{{"", "v"}}, 1)
		}, "invalid label name"},
		{"label name with colon", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Sample("a", []Label{{"x:y", "v"}}, 1)
		}, "invalid label name"},
		{"label name starts with digit", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Sample("a", []Label{{"1x", "v"}}, 1)
		}, "invalid label name"},
		{"reserved label name", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Sample("a", []Label{{"__name__", "v"}}, 1)
		}, "invalid label name"},
		{"duplicate label", func(w *Writer) {
			w.Family("a", "h", Gauge)
			w.Sample("a", []Label{{"x", "1"}, {"y", "2"}, {"x", "3"}}, 1)
		}, "duplicate label"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := NewWriter(&buf)
			tt.run(w)
			err := w.Err()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Err() = %v, want it to contain %q", err, tt.want)
			}
			// Sticky: nothing more is written and the error stays.
			before := buf.String()
			w.Family("zzz", "h", Gauge)
			w.Sample("zzz", nil, 1)
			if !errors.Is(w.Err(), err) || w.Err().Error() != err.Error() {
				t.Errorf("error changed to %v", w.Err())
			}
			if buf.String() != before {
				t.Errorf("wrote after error: %q", buf.String()[len(before):])
			}
		})
	}
}

func TestWriterFailedSampleWritesNothing(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	w.Family("a", "h", Gauge)
	w.Sample("a", []Label{{"ok", "1"}, {"__bad", "2"}}, 1)
	if want := "# HELP a h\n# TYPE a gauge\n"; buf.String() != want {
		t.Errorf("got %q, want %q", buf.String(), want)
	}
}

type failWriter struct {
	n     int // writes allowed before failing
	calls int
}

var errDisk = errors.New("disk full")

func (f *failWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls > f.n {
		return 0, errDisk
	}
	return len(p), nil
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestWriterIOErrors(t *testing.T) {
	fw := &failWriter{n: 1}
	w := NewWriter(fw)
	w.Family("a", "h", Gauge)
	if w.Err() != nil {
		t.Fatal(w.Err())
	}
	w.Sample("a", nil, 1)
	if !errors.Is(w.Err(), errDisk) {
		t.Fatalf("Err() = %v, want %v", w.Err(), errDisk)
	}
	w.Sample("a", nil, 2)
	w.Family("b", "h", Gauge)
	if fw.calls != 2 {
		t.Errorf("%d writes, want 2 (none after the error)", fw.calls)
	}

	w = NewWriter(shortWriter{})
	w.Family("a", "h", Gauge)
	if !errors.Is(w.Err(), io.ErrShortWrite) {
		t.Errorf("Err() = %v, want short write", w.Err())
	}
}

func TestErrNilWhenClean(t *testing.T) {
	w := NewWriter(&bytes.Buffer{})
	if w.Err() != nil {
		t.Error(w.Err())
	}
}

func TestCounters(t *testing.T) {
	var c Counters
	if got := c.Snapshot("none"); len(got) != 0 {
		t.Errorf("empty Snapshot = %v", got)
	}
	c.Inc("calls", Label{"tool", "b"}, Label{"outcome", "ok"})
	c.Inc("calls", Label{"outcome", "ok"}, Label{"tool", "b"}) // same counter, other order
	c.Add("calls", 2.5, Label{"tool", "a"}, Label{"outcome", "ok"})
	c.Add("calls", -1, Label{"tool", "a"}, Label{"outcome", "ok"})          // ignored
	c.Add("calls", math.NaN(), Label{"tool", "a"}, Label{"outcome", "ok"})  // ignored
	c.Add("calls", math.Inf(1), Label{"tool", "a"}, Label{"outcome", "ok"}) // ignored
	c.Add("calls", 0, Label{"tool", "c"})                                   // creates at 0
	c.Inc("calls")
	c.Inc("other", Label{"x", "y"})

	got := c.Snapshot("calls")
	want := []CounterValue{
		{Labels: nil, Value: 1},
		{Labels: []Label{{"outcome", "ok"}, {"tool", "a"}}, Value: 2.5},
		{Labels: []Label{{"outcome", "ok"}, {"tool", "b"}}, Value: 2},
		{Labels: []Label{{"tool", "c"}}, Value: 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Snapshot =\n%+v\nwant\n%+v", got, want)
	}

	// The snapshot is a copy.
	got[1].Labels[0].Value = "changed"
	got[1].Value = 100
	if again := c.Snapshot("calls"); !reflect.DeepEqual(again, want) {
		t.Errorf("Snapshot shares memory: %+v", again)
	}

	// Inc does not keep the caller's slice.
	labels := []Label{{"z", "1"}, {"a", "2"}}
	c.Inc("own", labels...)
	labels[0].Value = "mutated"
	if got := c.Snapshot("own"); got[0].Labels[1].Value != "1" {
		t.Errorf("counter shares the caller's labels: %+v", got)
	}
	if !reflect.DeepEqual(labels, []Label{{"z", "mutated"}, {"a", "2"}}) {
		t.Errorf("Inc reordered the caller's labels: %v", labels)
	}
}

func TestCountersKeyUnambiguous(t *testing.T) {
	var c Counters
	c.Inc("m", Label{"a", "b,c=d"})
	c.Inc("m", Label{"a", "b"}, Label{"c", "d"})
	c.Inc("m", Label{"a1", ":"})
	c.Inc("m", Label{"a", "1:"})
	if got := c.Snapshot("m"); len(got) != 4 {
		t.Errorf("got %d counters, want 4: %+v", len(got), got)
	}
}

func TestCountersSnapshotOrder(t *testing.T) {
	var c Counters
	c.Inc("m", Label{"b", "1"})
	c.Inc("m", Label{"a", "2"})
	c.Inc("m", Label{"a", "1"}, Label{"b", "1"})
	c.Inc("m", Label{"a", "1"})
	var got [][]Label
	for _, cv := range c.Snapshot("m") {
		got = append(got, cv.Labels)
	}
	want := [][]Label{
		{{"a", "1"}},
		{{"a", "1"}, {"b", "1"}},
		{{"a", "2"}},
		{{"b", "1"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

func TestCountersConcurrent(t *testing.T) {
	var c Counters
	var wg sync.WaitGroup
	const workers, each = 8, 1000
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range each {
				outcome := "ok"
				if j%2 == 1 {
					outcome = "error"
				}
				c.Inc("calls", Label{"outcome", outcome}, Label{"worker", "all"})
				c.Add("bytes", float64(i), Label{"w", "x"})
				if j%100 == 0 {
					_ = c.Snapshot("calls")
				}
			}
		}()
	}
	wg.Wait()
	got := c.Snapshot("calls")
	if len(got) != 2 || got[0].Value != workers*each/2 || got[1].Value != workers*each/2 {
		t.Errorf("Snapshot = %+v", got)
	}
	if b := c.Snapshot("bytes"); len(b) != 1 || b[0].Value != each*(0+1+2+3+4+5+6+7) {
		t.Errorf("bytes = %+v", b)
	}
}

func TestCountersToWriter(t *testing.T) {
	var c Counters
	c.Inc("jobs_total", Label{"outcome", "ok"}, Label{"kind", "plugin_update"})
	c.Inc("jobs_total", Label{"kind", "restore"}, Label{"outcome", "failed"})
	var buf bytes.Buffer
	w := NewWriter(&buf)
	w.Family("jobs_total", "Jobs by kind and outcome.", Counter)
	for _, cv := range c.Snapshot("jobs_total") {
		w.Sample("jobs_total", cv.Labels, cv.Value)
	}
	if err := w.Err(); err != nil {
		t.Fatal(err)
	}
	want := `# HELP jobs_total Jobs by kind and outcome.
# TYPE jobs_total counter
jobs_total{kind="plugin_update",outcome="ok"} 1
jobs_total{kind="restore",outcome="failed"} 1
`
	if buf.String() != want {
		t.Errorf("got\n%s\nwant\n%s", buf.String(), want)
	}
}
