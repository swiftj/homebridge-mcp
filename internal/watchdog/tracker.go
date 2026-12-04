package watchdog

import (
	"math"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/loginsights"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// signature is loginsights.Signature. It is a variable so that the tests
// can replace it with a simple stand-in: they must not depend on how
// signatures are made, and they ran before loginsights.Signature was
// written.
var signature = loginsights.Signature

// How far back the first evaluation reads.
const (
	// firstLookback is the history read for every rule but new_error.
	firstLookback = 24 * time.Hour
	// knownWindow is how long a log error signature stays known.
	knownWindow = 7 * 24 * time.Hour
	// maxSignatures bounds the known signatures (the least recently seen
	// go first).
	maxSignatures = 20000
	// memKeep is how much memory history is kept: the longest ForMinutes
	// (1440) plus a sample.
	memKeep = 1441 * time.Minute
)

// tracker is the per-subject state built from the history, read
// incrementally. It is used only by the evaluation in progress (with
// w.gate held), so it has no lock of its own.
type tracker struct {
	started  bool
	lastRead time.Time // records before it have been applied

	hbStatus string
	hbSince  time.Time

	unreach map[string]unreachable

	diskFree, diskTotal float64

	memTotal float64
	mem      []memSample // oldest first, within memKeep of the newest

	sigs map[string]time.Time // known log error signatures, last seen

	// newErrors are the error lines with a signature not known, from the
	// last apply.
	newErrors []logError
}

type unreachable struct {
	since       time.Time
	serviceName string
}

type memSample struct {
	t    time.Time
	used float64 // percent
}

type logError struct {
	t         time.Time
	signature string
	plugin    string
	text      string
}

func newTracker() *tracker {
	return &tracker{unreach: map[string]unreachable{}, sigs: map[string]time.Time{}}
}

// relevant reports whether the watchdog needs r.
func relevant(r recorder.Record) bool {
	switch r.Kind {
	case recorder.KindEvent:
		switch r.Event {
		case recorder.EventHomebridgeStatus, recorder.EventUnreachable, recorder.EventReachable:
			return r.Event == recorder.EventHomebridgeStatus || r.ID != ""
		}
	case recorder.KindValue:
		if r.ID != recorder.HostID {
			return false
		}
		switch r.Type {
		case recorder.HostDiskFree, recorder.HostDiskTotal, recorder.HostMemAvailable, recorder.HostMemTotal:
			return true
		}
	case recorder.KindLog:
		level, _ := r.Data["level"].(string)
		return level == loginsights.LevelError
	}
	return false
}

// read scans the history for the records not yet applied, up to now, and
// applies them. On a scan error nothing is applied and the same window is
// read again next time. candidatesFrom is the earliest time an error line
// can be new on the first read (lines before it only make signatures
// known).
func (tr *tracker) read(s recorder.Scanner, now, candidatesFrom time.Time) error {
	from := tr.lastRead
	if !tr.started {
		from = now.Add(-knownWindow)
	}
	if !now.After(from) {
		tr.newErrors = nil
		return nil
	}
	var recs []recorder.Record
	err := s.Scan(from, now, func(r recorder.Record) bool {
		if relevant(r) {
			recs = append(recs, r)
		}
		return true
	})
	if err != nil {
		return err
	}
	first := !tr.started
	tr.started, tr.lastRead = true, now
	tr.newErrors = nil
	stateFrom := now.Add(-firstLookback)
	for _, r := range recs {
		if r.Kind == recorder.KindLog {
			tr.logLine(r, !first || !r.Time.Before(candidatesFrom))
			continue
		}
		if first && r.Time.Before(stateFrom) {
			continue
		}
		tr.apply(r)
	}
	tr.pruneSignatures(now)
	return nil
}

// apply applies one event or host sample.
func (tr *tracker) apply(r recorder.Record) {
	switch r.Kind {
	case recorder.KindEvent:
		switch r.Event {
		case recorder.EventHomebridgeStatus:
			status, _ := r.Data["status"].(string)
			if status != "" && status != tr.hbStatus {
				tr.hbStatus, tr.hbSince = status, r.Time
			}
		case recorder.EventUnreachable:
			name, _ := r.Data["serviceName"].(string)
			u, ok := tr.unreach[r.ID]
			if !ok {
				u.since = r.Time
			}
			if name != "" {
				u.serviceName = name
			}
			tr.unreach[r.ID] = u
		case recorder.EventReachable:
			delete(tr.unreach, r.ID)
		}
	case recorder.KindValue:
		v, ok := r.Value.(float64)
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return
		}
		switch r.Type {
		case recorder.HostDiskFree:
			tr.diskFree = v
		case recorder.HostDiskTotal:
			tr.diskTotal = v
		case recorder.HostMemTotal:
			tr.memTotal = v
		case recorder.HostMemAvailable:
			if tr.memTotal <= 0 || v > tr.memTotal {
				return
			}
			tr.mem = append(tr.mem, memSample{t: r.Time, used: 100 * (tr.memTotal - v) / tr.memTotal})
			cut := r.Time.Add(-memKeep)
			i := 0
			for i < len(tr.mem) && tr.mem[i].t.Before(cut) {
				i++
			}
			if i > 0 {
				tr.mem = append(tr.mem[:0], tr.mem[i:]...)
			}
		}
	}
}

// logLine looks at one error line: its signature is new when it was not
// seen in the knownWindow before it. Only candidates are reported as new.
func (tr *tracker) logLine(r recorder.Record, candidate bool) {
	plugin, _ := r.Data["plugin"].(string)
	text, _ := r.Data["text"].(string)
	sig := signature(plugin, text)
	if sig == "" {
		return
	}
	last, known := tr.sigs[sig]
	known = known && r.Time.Sub(last) <= knownWindow
	if !known && candidate {
		tr.newErrors = append(tr.newErrors, logError{t: r.Time, signature: sig, plugin: plugin, text: text})
	}
	if r.Time.After(last) {
		tr.sigs[sig] = r.Time
	}
}

// pruneSignatures forgets signatures not seen within knownWindow of now,
// and the least recently seen beyond maxSignatures.
func (tr *tracker) pruneSignatures(now time.Time) {
	cut := now.Add(-knownWindow)
	for s, t := range tr.sigs {
		if t.Before(cut) {
			delete(tr.sigs, s)
		}
	}
	for len(tr.sigs) > maxSignatures {
		var oldest string
		var ot time.Time
		for s, t := range tr.sigs {
			if oldest == "" || t.Before(ot) {
				oldest, ot = s, t
			}
		}
		delete(tr.sigs, oldest)
	}
}

// memRun is the run of the newest memory samples above threshold: how
// many and the time of the first. count is 0 when the newest is not above.
func (tr *tracker) memRun(threshold float64) (count int, since, last time.Time, used float64) {
	for i := len(tr.mem) - 1; i >= 0; i-- {
		if tr.mem[i].used <= threshold {
			break
		}
		count++
		since = tr.mem[i].t
	}
	if len(tr.mem) > 0 {
		last, used = tr.mem[len(tr.mem)-1].t, tr.mem[len(tr.mem)-1].used
	}
	return count, since, last, used
}
