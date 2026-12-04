// Package watchdog evaluates the alert rules (docs/services.md, Watchdog
// and notifications) against the recorder's history and the job runner,
// keeps the alerts, and asks for notifications when an alert starts and
// clears.
//
// It reads the recorder's day files (recorder.Scanner) rather than hooking
// into the recorder, so it sees exactly what the history tools see. State
// (alerts, cooldowns, job ids already alerted) is kept in
// <data-dir>/alerts.json, mode 0600, written atomically when it changes;
// alerts that cleared more than 7 days ago are dropped.
package watchdog

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// JobSource is the job runner. *jobs.Runner implements it.
type JobSource interface {
	List(limit int, status jobs.Status) ([]jobs.Job, int, error)
}

var _ JobSource = (*jobs.Runner)(nil)

// Delivery is one notification attempt.
type Delivery struct {
	Channel string    `json:"channel"`
	Event   string    `json:"event"` // EventStarted or EventCleared
	Time    time.Time `json:"time"`
	OK      bool      `json:"ok"`
	Error   string    `json:"error,omitempty"`
}

// Notification events.
const (
	EventStarted = "started"
	EventCleared = "cleared"
)

// Alert is one alert: a rule firing for one subject.
type Alert struct {
	// ID is "<rule>:<subject>:<started unix seconds>".
	ID      string `json:"id"`
	Rule    string `json:"rule"`
	Subject string `json:"subject"`
	// Summary is one line saying what is wrong, naming the subject in
	// words ("Homebridge has been down for 3 minutes", "Child bridge Hue
	// (homebridge-hue) crashed 4 times in 10 minutes"). It may contain
	// names from Homebridge: untrusted.
	Summary  string         `json:"summary"`
	Severity string         `json:"severity"` // notify.SeverityWarning or SeverityCritical
	Started  time.Time      `json:"started"`
	Cleared  *time.Time     `json:"cleared,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
	// Notified lists the notification attempts for this alert.
	Notified []Delivery `json:"notified"`
	// Held is set while a start notification waits for quiet hours to end
	// or a cooldown to pass. On a cleared alert whose start was sent,
	// "quiet hours" means the clear notification waits for them to end.
	// "cooldown" stays set: that alert is never notified.
	Held string `json:"held,omitempty"`
}

// Notify sends an alert's start or clear notification on every enabled
// channel and returns one Delivery per channel tried (none when no channel
// is enabled).
type Notify func(ctx context.Context, a Alert, event string) []Delivery

// Config is what New needs.
type Config struct {
	// History is the recorder's store; required.
	History recorder.Scanner
	// Rules returns the current rules (notify.Store.Rules); required.
	Rules func() []notify.Rule
	// Jobs is the job runner; nil skips upgrade_failed.
	Jobs JobSource
	// Requested tells requested child-bridge restarts from crashes (as for
	// recorder.ChildBridgeHealth); may be nil.
	Requested recorder.Requested
	// Notify sends notifications; nil sends none (alerts are still kept).
	Notify Notify
	// StatePath is alerts.json; required.
	StatePath string
	// Interval between evaluations; default 30 s.
	Interval time.Duration
	// Location for quiet hours; nil means time.Local.
	Location *time.Location
	// OnChange is called after an alert starts, clears or records a
	// delivery (for the alerts resource). May be nil; never called with a
	// lock held.
	OnChange func()
	Logger   *slog.Logger
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Watchdog evaluates rules and keeps alerts. Safe for concurrent use.
type Watchdog struct {
	cfg     Config
	log     *slog.Logger
	created time.Time // when New was called

	// gate serialises evaluations (a channel, so that waiting for it ends
	// with the context). Notify is called with the gate held but never
	// with mu held, so readers do not wait for notifications.
	gate chan struct{}
	// tr is used only with gate held.
	tr *tracker

	mu        sync.Mutex
	alerts    []*Alert
	cooldown  map[cooldownKey]time.Time // last start notification sent
	jobsSeen  map[string]time.Time      // job ids looked at, with their finish time
	jobsSince time.Time                 // jobs finished before it are never alerted
	dirty     bool                      // the state file is behind
}

// New loads the state file (missing is empty; unreadable or invalid is an
// error) and returns a watchdog ready to Run.
func New(cfg Config) (*Watchdog, error) {
	if cfg.History == nil || cfg.Rules == nil || cfg.StatePath == "" {
		return nil, errors.New("watchdog: History, Rules and StatePath are required")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = defaultInterval
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	st, ok, err := loadState(cfg.StatePath)
	if err != nil {
		return nil, err
	}
	w := &Watchdog{
		cfg:      cfg,
		log:      cfg.Logger,
		created:  cfg.Now(),
		gate:     make(chan struct{}, 1),
		tr:       newTracker(),
		cooldown: map[cooldownKey]time.Time{},
		jobsSeen: map[string]time.Time{},
	}
	if !ok {
		// The very first run: jobs that finished before it are old news.
		w.jobsSince = w.created
		w.dirty = true
		return w, nil
	}
	w.jobsSince = st.JobsSince
	maps.Copy(w.jobsSeen, st.Jobs)
	for _, c := range st.Cooldowns {
		w.cooldown[cooldownKey{c.Rule, c.Subject}] = c.Sent
	}
	for _, a := range st.Alerts {
		a := cloneAlert(a)
		w.alerts = append(w.alerts, &a)
	}
	return w, nil
}

// defaultInterval is the default Config.Interval.
const defaultInterval = 30 * time.Second

// Run evaluates at start and then every Interval until ctx ends; it
// returns nil then. Evaluation (docs/services.md, Watchdog and
// notifications), per enabled rule (see notify.Rule for the parameters):
//
//   - The first evaluation reads the history from 24 hours back (7 days
//     for new_error's known signatures); later ones read only records
//     newer than the last read, keeping per-subject state in memory.
//   - homebridge_down: the latest EventHomebridgeStatus is "down" and has
//     been for ForMinutes. Subject "homebridge". Critical. Clears on any
//     other status.
//   - child_bridge_crash_loop: recorder.ChildBridgeHealth over the last
//     ForMinutes reports at least Threshold crashes (RecentCrashes in the
//     window) for a bridge. Subject the bridge username. Critical. Clears
//     when the count in the window falls below Threshold.
//   - accessory_unresponsive: an EventUnreachable for an accessory not
//     followed by EventReachable, for ForMinutes. Subject the uniqueId.
//     Warning. Clears on EventReachable.
//   - low_disk: the latest diskFree/diskTotal host samples: free below
//     Threshold percent, or below 1 GiB. Subject "disk". Critical. Clears
//     when free is at least Threshold+1 percent and at least 1 GiB.
//   - high_memory: memAvailable/memTotal samples: used above Threshold
//     percent in every sample for ForMinutes (and at least two samples).
//     Subject "memory". Warning. Clears at the first sample at or below
//     Threshold.
//   - upgrade_failed: each job of the runner that finished with status
//     failed or rolled_back after the watchdog first ran (job ids alerted
//     are remembered). Subject the job id. Critical for failed, warning
//     for rolled_back. A one-off: it starts and clears at the job's finish
//     time and is notified once, as started.
//   - new_error: each KindLog error line whose loginsights.Signature was
//     not seen in the 7 days before it. Subject the signature. Warning. A
//     one-off like upgrade_failed. At most 10 per evaluation; the rest are
//     counted in the last one's Details["more"].
//
// Notifications: an alert's start is notified unless (a) its rule has a
// start notification for the same subject within CooldownMinutes before
// (then Held is "cooldown" and nothing is sent for this alert), or (b) now
// is in the rule's quiet hours (Held "quiet hours"; sent when they end if
// the alert is still active, else dropped). A clear is notified only when
// the start was. Disabling a rule clears its active alerts without
// notifying. A Notify that panics or returns no deliveries is not retried.
func (w *Watchdog) Run(ctx context.Context) error {
	w.Evaluate(ctx)
	t := time.NewTicker(w.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			w.Evaluate(ctx)
		}
	}
}

// Evaluate runs one evaluation now (Run calls it; tests and tools may).
//
// Evaluations do not overlap: a second call waits for the first, or
// returns when ctx ends first. OnChange is called after the evaluation,
// with nothing held.
func (w *Watchdog) Evaluate(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	select {
	case w.gate <- struct{}{}:
	case <-ctx.Done():
		return
	}
	changed := w.evaluate(ctx)
	<-w.gate
	if changed && w.cfg.OnChange != nil {
		w.cfg.OnChange()
	}
}

// Active returns the active alerts, newest first.
func (w *Watchdog) Active() []Alert {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []Alert{}
	for _, a := range w.sortedLocked() {
		if a.Cleared == nil {
			out = append(out, cloneAlert(*a))
		}
	}
	return out
}

// Alerts returns active alerts and those cleared at or after since, newest
// start first.
func (w *Watchdog) Alerts(since time.Time) []Alert {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []Alert{}
	for _, a := range w.sortedLocked() {
		if a.Cleared == nil || !a.Cleared.Before(since) {
			out = append(out, cloneAlert(*a))
		}
	}
	return out
}

// Message is the notification text of an alert: the title is
// "Homebridge alert: <summary>" (started) or "Resolved: <summary>"
// (cleared), the body the summary, when it started (and cleared, with the
// duration), the rule and subject; severity the alert's, or
// notify.SeverityResolved when cleared. Tags "homebridge" and
// "rule:<rule>".
//
// Times are written in the alert's own time zone, to the minute.
func Message(a Alert, event string) notify.Message {
	const layout = "2006-01-02 15:04 MST"
	m := notify.Message{
		Title:    "Homebridge alert: " + a.Summary,
		Severity: a.Severity,
		Time:     a.Started,
		Tags:     []string{"homebridge", "rule:" + a.Rule},
	}
	var b strings.Builder
	b.WriteString(a.Summary)
	b.WriteString("\nStarted: " + a.Started.Format(layout))
	if event == EventCleared {
		m.Title = "Resolved: " + a.Summary
		m.Severity = notify.SeverityResolved
		if a.Cleared != nil {
			m.Time = *a.Cleared
			b.WriteString("\nCleared: " + a.Cleared.Format(layout) + " (after " + minutes(a.Cleared.Sub(a.Started)) + ")")
		}
	}
	b.WriteString("\nRule: " + a.Rule)
	b.WriteString("\nSubject: " + a.Subject)
	m.Body = b.String()
	return m
}
