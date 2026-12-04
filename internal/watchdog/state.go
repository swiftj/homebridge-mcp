package watchdog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/fsutil"
)

// stateVersion is the version of alerts.json.
const stateVersion = 1

// Limits of the state file.
const (
	// maxStateSize is the largest alerts.json New reads.
	maxStateSize = 16 << 20
	// keepCleared is how long cleared alerts are kept.
	keepCleared = 7 * 24 * time.Hour
	// maxCleared bounds the cleared alerts kept (the oldest go first).
	maxCleared = 1000
	// keepJobs is how long alerted job ids are remembered (jobs are kept
	// 7 days by the runner).
	keepJobs = 8 * 24 * time.Hour
	// maxJobs bounds the remembered job ids (the newest are kept).
	maxJobs = 1000
	// maxCooldown is the longest cooldown a rule can have (10080 minutes);
	// older start times are of no use.
	maxCooldown = 7 * 24 * time.Hour
)

// stateFile is alerts.json.
type stateFile struct {
	Version int `json:"version"`
	// JobsSince: jobs that finished before it are never alerted. Set when
	// the watchdog first ran with no state, and moved forward when job ids
	// are dropped from Jobs because of maxJobs.
	JobsSince time.Time `json:"jobsSince"`
	// Jobs are the ids of finished jobs already looked at, with their
	// finish time.
	Jobs map[string]time.Time `json:"jobs"`
	// Cooldowns are the last start notifications sent per rule and
	// subject.
	Cooldowns []cooldownEntry `json:"cooldowns"`
	Alerts    []Alert         `json:"alerts"`
}

type cooldownEntry struct {
	Rule    string    `json:"rule"`
	Subject string    `json:"subject"`
	Sent    time.Time `json:"sent"`
}

// cooldownKey is a rule and subject.
type cooldownKey struct{ rule, subject string }

// loadState reads path; ok is false when it does not exist.
func loadState(path string) (st stateFile, ok bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return stateFile{}, false, nil
	}
	if err != nil {
		return stateFile{}, false, fmt.Errorf("watchdog: reading %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return stateFile{}, false, fmt.Errorf("watchdog: reading %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return stateFile{}, false, fmt.Errorf("watchdog: %s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxStateSize+1))
	if err != nil {
		return stateFile{}, false, fmt.Errorf("watchdog: reading %s: %w", path, err)
	}
	if len(data) > maxStateSize {
		return stateFile{}, false, fmt.Errorf("watchdog: %s is larger than %d bytes", path, maxStateSize)
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return stateFile{}, false, fmt.Errorf("watchdog: %s is not valid: %w", path, err)
	}
	if st.Version != stateVersion {
		return stateFile{}, false, fmt.Errorf("watchdog: %s has version %d, want %d", path, st.Version, stateVersion)
	}
	seen := map[string]bool{}
	for i := range st.Alerts {
		a := &st.Alerts[i]
		if a.ID == "" || a.Rule == "" || a.Subject == "" || a.Started.IsZero() {
			return stateFile{}, false, fmt.Errorf("watchdog: %s: alert %d lacks an id, rule, subject or start", path, i)
		}
		if seen[a.ID] {
			return stateFile{}, false, fmt.Errorf("watchdog: %s: alert id %q appears twice", path, a.ID)
		}
		seen[a.ID] = true
		if a.Notified == nil {
			a.Notified = []Delivery{}
		}
	}
	return st, true, nil
}

// snapshotLocked builds the state file. w.mu is held.
func (w *Watchdog) snapshotLocked() stateFile {
	st := stateFile{
		Version:   stateVersion,
		JobsSince: w.jobsSince,
		Jobs:      make(map[string]time.Time, len(w.jobsSeen)),
		Cooldowns: make([]cooldownEntry, 0, len(w.cooldown)),
		Alerts:    make([]Alert, 0, len(w.alerts)),
	}
	for id, t := range w.jobsSeen {
		st.Jobs[id] = t
	}
	for k, t := range w.cooldown {
		st.Cooldowns = append(st.Cooldowns, cooldownEntry{Rule: k.rule, Subject: k.subject, Sent: t})
	}
	slices.SortFunc(st.Cooldowns, func(a, b cooldownEntry) int {
		if a.Rule != b.Rule {
			return strings.Compare(a.Rule, b.Rule)
		}
		return strings.Compare(a.Subject, b.Subject)
	})
	for _, a := range w.sortedLocked() {
		st.Alerts = append(st.Alerts, cloneAlert(*a))
	}
	return st
}

// saveState writes st to path, mode 0600, creating the directory (0700)
// when missing.
func saveState(path string, st stateFile) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("watchdog: encoding state: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("watchdog: %w", err)
	}
	return fsutil.WriteFileAtomic(path, data, 0o600)
}

// pruneLocked drops what the state no longer needs at now: alerts cleared
// more than keepCleared ago (and the oldest cleared beyond maxCleared),
// cooldowns older than maxCooldown, job ids of jobs older than keepJobs
// (and the oldest beyond maxJobs). It reports whether anything was
// dropped. w.mu is held.
func (w *Watchdog) pruneLocked(now time.Time) bool {
	changed := false

	cut := now.Add(-keepCleared)
	kept := w.alerts[:0]
	for _, a := range w.alerts {
		if a.Cleared != nil && a.Cleared.Before(cut) && a.Held != heldQuiet {
			changed = true
			continue
		}
		kept = append(kept, a)
	}
	clear(w.alerts[len(kept):])
	w.alerts = kept

	var cleared []*Alert
	for _, a := range w.alerts {
		if a.Cleared != nil && a.Held != heldQuiet {
			cleared = append(cleared, a)
		}
	}
	if len(cleared) > maxCleared {
		slices.SortFunc(cleared, func(a, b *Alert) int { return b.Cleared.Compare(*a.Cleared) })
		drop := map[*Alert]bool{}
		for _, a := range cleared[maxCleared:] {
			drop[a] = true
		}
		w.alerts = slices.DeleteFunc(w.alerts, func(a *Alert) bool { return drop[a] })
		changed = true
	}

	for k, t := range w.cooldown {
		if t.Before(now.Add(-maxCooldown)) {
			delete(w.cooldown, k)
			changed = true
		}
	}

	for id, t := range w.jobsSeen {
		if t.Before(now.Add(-keepJobs)) {
			delete(w.jobsSeen, id)
			changed = true
		}
	}
	if len(w.jobsSeen) > maxJobs {
		type job struct {
			id string
			t  time.Time
		}
		all := make([]job, 0, len(w.jobsSeen))
		for id, t := range w.jobsSeen {
			all = append(all, job{id, t})
		}
		slices.SortFunc(all, func(a, b job) int {
			if c := b.t.Compare(a.t); c != 0 {
				return c
			}
			return strings.Compare(b.id, a.id)
		})
		for _, j := range all[maxJobs:] {
			delete(w.jobsSeen, j.id)
			// A forgotten job must not be alerted again: nothing that
			// finished up to it is.
			if after := j.t.Add(time.Nanosecond); after.After(w.jobsSince) {
				w.jobsSince = after
			}
		}
		changed = true
	}
	return changed
}
