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
	"log/slog"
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
	// or a cooldown to pass.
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
	// unexported fields
}

// New loads the state file (missing is empty; unreadable or invalid is an
// error) and returns a watchdog ready to Run.
func New(cfg Config) (*Watchdog, error) {
	panic("not implemented")
}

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
	panic("not implemented")
}

// Evaluate runs one evaluation now (Run calls it; tests and tools may).
func (w *Watchdog) Evaluate(ctx context.Context) {
	panic("not implemented")
}

// Active returns the active alerts, newest first.
func (w *Watchdog) Active() []Alert {
	panic("not implemented")
}

// Alerts returns active alerts and those cleared at or after since, newest
// start first.
func (w *Watchdog) Alerts(since time.Time) []Alert {
	panic("not implemented")
}

// Message is the notification text of an alert: the title is
// "Homebridge alert: <summary>" (started) or "Resolved: <summary>"
// (cleared), the body the summary, when it started (and cleared, with the
// duration), the rule and subject; severity the alert's, or
// notify.SeverityResolved when cleared. Tags "homebridge" and
// "rule:<rule>".
func Message(a Alert, event string) notify.Message {
	panic("not implemented")
}
