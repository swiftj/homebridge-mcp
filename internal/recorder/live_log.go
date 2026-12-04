package recorder

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/socketio"
)

const (
	// maxText bounds Data "text" of KindLog and "message" of
	// EventControlFailure.
	maxText = 2000
	// logTailBytes is how much of the log a poll reads.
	logTailBytes = 64 << 10
	// maxPartial bounds an unterminated line kept between chunks.
	maxPartial = 64 << 10
	// ringSize bounds the keys of stored lines kept for de-duplication.
	ringSize = 2048
)

// logFollower turns log text into KindLog records. It is used only from
// the log feed's goroutine.
//
// De-duplication: the tail sent after connecting, and every poll, repeat
// lines that may already be stored. Such text is read in catch-up mode:
// a warning or error line is skipped when it is older than the newest
// stored line (hwm), or has its time and text and is among the recently
// stored keys. Catch-up ends at the first line newer than hwm; lines after
// it are new. Lines without a timestamp are matched by text only. hwm and
// the keys are first loaded from the store, over the time the text covers.
type logFollower struct {
	r       *recorder
	partial string
	// prev is the last raw line with its own timestamp, so lines of the
	// next chunk without one (stack traces) inherit its time and level.
	prev    string
	catchUp bool
	loaded  bool
	hwm     time.Time
	ring    keyRing
}

// keyRing is a bounded set of keys; the oldest is evicted first.
type keyRing struct {
	set   map[string]struct{}
	order []string
}

func (k *keyRing) has(key string) bool { _, ok := k.set[key]; return ok }

func (k *keyRing) add(key string) {
	if k.set == nil {
		k.set = map[string]struct{}{}
	}
	if k.has(key) {
		return
	}
	if len(k.order) >= ringSize {
		delete(k.set, k.order[0])
		k.order = k.order[1:]
	}
	k.set[key] = struct{}{}
	k.order = append(k.order, key)
}

func logKey(t time.Time, text string) string {
	if t.IsZero() {
		return "\x00" + text
	}
	return t.UTC().Format(time.RFC3339Nano) + "\x00" + text
}

// logFeed follows /log.
func (r *recorder) logFeed() *feed {
	lf := &logFollower{r: r}
	return &feed{
		name:      "log",
		namespace: "/log",
		reset: func() {
			lf.partial, lf.prev = "", ""
			lf.catchUp = true
		},
		subscribe: func(ctx context.Context, s Socket) error {
			return s.Emit(ctx, "tail-log", map[string]int{"cols": 200, "rows": 50})
		},
		handle: func(_ context.Context, _ Socket, ev socketio.Event) {
			if ev.Name != "stdout" || len(ev.Args) == 0 {
				return
			}
			var chunk string
			if err := json.Unmarshal(ev.Args[0], &chunk); err != nil {
				return
			}
			lf.push(chunk)
		},
		poll: func(ctx context.Context) error {
			tail, err := r.cfg.Source.LogTail(ctx, logTailBytes, true)
			if err != nil {
				return err
			}
			lines := splitLines(tail.Text)
			if tail.Truncated && len(lines) > 0 {
				lines = lines[1:] // starts mid-line
			}
			lf.prev = ""
			catchUp := true
			lf.process(lines, &catchUp)
			return nil
		},
	}
}

// push adds a stdout chunk, joining a line split across chunks.
func (lf *logFollower) push(chunk string) {
	parts := splitLines(lf.partial + chunk + "\x00")
	last := parts[len(parts)-1]
	lf.partial = strings.TrimSuffix(last, "\x00")
	lines := parts[:len(parts)-1]
	if len(lf.partial) > maxPartial {
		lines = append(lines, lf.partial)
		lf.partial = ""
	}
	lf.process(lines, &lf.catchUp)
}

// splitLines splits on "\n", "\r\n" and "\n\r", and drops other carriage
// returns. A final empty piece (after a trailing newline) is kept only by
// push's sentinel; here it is dropped.
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\n\r", "\n")
	text = strings.ReplaceAll(text, "\r", "")
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// process parses complete raw lines and stores the new warnings and
// errors.
func (lf *logFollower) process(raw []string, catchUp *bool) {
	if len(raw) == 0 {
		return
	}
	r := lf.r
	loc := r.opts.loc
	input := raw
	if lf.prev != "" {
		input = append([]string{lf.prev}, raw...)
	}
	entries := hblog.ParseLines(input, loc)
	if lf.prev != "" {
		entries = entries[1:]
	}
	for _, line := range raw {
		if e := hblog.ParseLines([]string{line}, loc); !e[0].Time.IsZero() {
			lf.prev = line
		}
	}
	if !lf.loaded {
		lf.load(entries)
	}

	now := r.now()
	var recs []Record
	for _, e := range entries {
		if *catchUp && !e.Time.IsZero() && e.Time.After(lf.hwm) {
			*catchUp = false
		}
		if e.Level != hblog.LevelWarn && e.Level != hblog.LevelError {
			continue
		}
		text := cut(hblog.MaskSecrets(strings.TrimSpace(e.Text)), maxText)
		if text == "" {
			continue
		}
		key := logKey(e.Time, text)
		if *catchUp && (lf.ring.has(key) || (!e.Time.IsZero() && e.Time.Before(lf.hwm))) {
			continue
		}
		lf.ring.add(key)
		if e.Time.After(lf.hwm) {
			lf.hwm = e.Time
		}
		rec := Record{Kind: KindLog, Data: map[string]any{
			"level": string(e.Level), "plugin": e.Prefix, "text": text,
		}}
		// The line's own time, unless it is unknown or in the future.
		if !e.Time.IsZero() && !e.Time.After(now.Add(time.Minute)) {
			rec.Time = e.Time
		}
		recs = append(recs, rec)
	}
	if len(recs) > 0 {
		r.write(recs...)
		r.notifyLog()
	}
}

// load reads the stored log lines over the time entries cover, setting hwm
// and the keys.
func (lf *logFollower) load(entries []hblog.Entry) {
	lf.loaded = true
	r := lf.r
	now := r.now()
	from := now.Add(-time.Hour)
	for _, e := range entries {
		if !e.Time.IsZero() && e.Time.Before(from) {
			from = e.Time
		}
	}
	err := r.store.Scan(from.Add(-time.Second), now.Add(time.Minute), func(rec Record) bool {
		if rec.Kind != KindLog {
			return true
		}
		text, _ := rec.Data["text"].(string)
		lf.ring.add(logKey(rec.Time, text))
		lf.ring.add(logKey(time.Time{}, text))
		if rec.Time.After(lf.hwm) {
			lf.hwm = rec.Time
		}
		return true
	})
	if err != nil {
		r.log.Warn("recorder: reading stored log lines", "err", err)
	}
}
