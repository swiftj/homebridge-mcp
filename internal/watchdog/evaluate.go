package watchdog

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/jobs"
	"github.com/swiftj/homebridge-mcp/internal/notify"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// Values of Alert.Held.
const (
	heldCooldown = "cooldown"
	heldQuiet    = "quiet hours"
)

// Rule constants that are not parameters.
const (
	// gib is the absolute low_disk limit.
	gib = 1 << 30
	// maxNewErrors bounds the new_error alerts of one evaluation.
	maxNewErrors = 10
	// maxSummarySignature bounds the signature quoted in a new_error
	// summary.
	maxSummarySignature = 160
)

// cond is a rule firing for one subject.
type cond struct {
	summary  string
	severity string
	details  map[string]any
}

// outgoing is a notification decided under w.mu and sent after it.
type outgoing struct {
	alert *Alert // the live alert, to record deliveries on
	copy  Alert  // what Notify is given
	event string
}

// evaluation is the work of one Evaluate under w.mu.
type evaluation struct {
	now     time.Time
	sends   []outgoing
	changed bool // an alert started, cleared or recorded a delivery
}

// oneOff reports whether a rule's alerts start and clear at once.
func oneOff(rule string) bool {
	return rule == notify.RuleUpgradeFailed || rule == notify.RuleNewError
}

// startSent reports whether an alert's start notification reached at
// least one channel.
func startSent(a *Alert) bool {
	for _, d := range a.Notified {
		if d.Event == EventStarted && d.OK {
			return true
		}
	}
	return false
}

// evaluate is one evaluation; w.gate is held. It reports whether OnChange
// is due.
func (w *Watchdog) evaluate(ctx context.Context) bool {
	now := w.cfg.Now()
	rules := map[string]notify.Rule{}
	for _, r := range w.cfg.Rules() {
		rules[r.Name] = r
	}
	enabled := func(name string) (notify.Rule, bool) {
		r, ok := rules[name]
		return r, ok && r.Enabled
	}

	// Reading, without w.mu: the tracker is the evaluation's own.
	if err := w.tr.read(w.cfg.History, now, w.created); err != nil {
		w.log.Warn("watchdog: reading the history", "err", err)
	}
	var (
		bridges   []recorder.BridgeHealth
		bridgesOK bool
	)
	if r, ok := enabled(notify.RuleChildBridgeCrashLoop); ok {
		from := now.Add(-time.Duration(r.ForMinutes) * time.Minute)
		b, err := recorder.ChildBridgeHealth(w.cfg.History, from, now, now, w.cfg.Requested)
		if err != nil {
			w.log.Warn("watchdog: reading child bridge health", "err", err)
		} else {
			bridges, bridgesOK = b, true
		}
	}
	var finished []jobs.Job
	if w.cfg.Jobs != nil {
		for _, st := range []jobs.Status{jobs.StatusFailed, jobs.StatusRolledBack} {
			list, _, err := w.cfg.Jobs.List(0, st)
			if err != nil {
				w.log.Warn("watchdog: listing jobs", "err", err)
				continue
			}
			finished = append(finished, list...)
		}
	}

	w.mu.Lock()
	e := &evaluation{now: now}
	for _, name := range notify.RuleNames {
		r, on := enabled(name)
		if !on {
			w.disableLocked(e, name)
			continue
		}
		switch name {
		case notify.RuleUpgradeFailed, notify.RuleNewError:
			// below
		case notify.RuleChildBridgeCrashLoop:
			if bridgesOK {
				fire, stay := crashLoops(r, now, bridges)
				w.reconcileLocked(e, r, fire, stay)
			}
		default:
			fire, stay := w.conditions(r, now)
			w.reconcileLocked(e, r, fire, stay)
		}
	}
	w.jobsLocked(e, finished, rules)
	if r, on := enabled(notify.RuleNewError); on {
		w.newErrorsLocked(e, r)
	}
	w.releaseHeldLocked(e, rules)
	if w.pruneLocked(now) {
		w.dirty = true
	}
	w.mu.Unlock()

	// Sending, without w.mu.
	type result struct {
		out outgoing
		ds  []Delivery
	}
	var results []result
	if w.cfg.Notify != nil {
		for _, out := range e.sends {
			results = append(results, result{out, w.callNotify(ctx, out.copy, out.event)})
		}
	}

	w.mu.Lock()
	for _, res := range results {
		if len(res.ds) == 0 {
			continue
		}
		a := res.out.alert
		a.Notified = append(a.Notified, res.ds...)
		if res.out.event == EventStarted && startSent(a) {
			w.cooldown[cooldownKey{a.Rule, a.Subject}] = now
		}
		w.dirty = true
		e.changed = true
	}
	var st stateFile
	dirty := w.dirty
	if dirty {
		st = w.snapshotLocked()
		w.dirty = false
	}
	w.mu.Unlock()

	if dirty {
		if err := saveState(w.cfg.StatePath, st); err != nil {
			w.log.Error("watchdog: saving the alerts", "err", err)
			w.mu.Lock()
			w.dirty = true
			w.mu.Unlock()
		}
	}
	return e.changed
}

// callNotify calls Notify, turning a panic into no deliveries.
func (w *Watchdog) callNotify(ctx context.Context, a Alert, event string) (ds []Delivery) {
	defer func() {
		if p := recover(); p != nil {
			w.log.Error("watchdog: sending a notification panicked", "alert", a.ID, "event", event, "panic", fmt.Sprint(p))
			ds = nil
		}
	}()
	ds = w.cfg.Notify(ctx, a, event)
	return slices.Clone(ds)
}

// disableLocked clears the active alerts of a disabled rule without
// notifying, and drops its held notifications.
func (w *Watchdog) disableLocked(e *evaluation, rule string) {
	for _, a := range w.alerts {
		if a.Rule != rule {
			continue
		}
		if a.Cleared == nil {
			now := e.now
			a.Cleared = &now
			if a.Held == heldQuiet {
				a.Held = ""
			}
			w.dirty, e.changed = true, true
		} else if a.Held == heldQuiet {
			a.Held = ""
			w.dirty = true
		}
	}
}

// reconcileLocked clears the rule's active alerts whose subject no longer
// stays and starts alerts for subjects that fire with none active.
func (w *Watchdog) reconcileLocked(e *evaluation, r notify.Rule, fire map[string]cond, stay func(string) bool) {
	active := map[string]bool{}
	for _, a := range w.alerts {
		if a.Rule != r.Name || a.Cleared != nil {
			continue
		}
		if !stay(a.Subject) {
			w.clearLocked(e, r, a)
			continue
		}
		active[a.Subject] = true
	}
	for _, subject := range slices.Sorted(maps.Keys(fire)) {
		if active[subject] {
			continue
		}
		c := fire[subject]
		a := w.addLocked(r.Name, subject, c, e.now)
		e.changed = true
		w.decideStartLocked(e, r, a)
	}
}

// addLocked adds a new alert started at t.
func (w *Watchdog) addLocked(rule, subject string, c cond, t time.Time) *Alert {
	id := fmt.Sprintf("%s:%s:%d", rule, subject, t.Unix())
	base := id
	for n := 2; w.hasIDLocked(id); n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	a := &Alert{
		ID: id, Rule: rule, Subject: subject,
		Summary: c.summary, Severity: c.severity, Started: t,
		Details: c.details, Notified: []Delivery{},
	}
	w.alerts = append(w.alerts, a)
	w.dirty = true
	return a
}

func (w *Watchdog) hasIDLocked(id string) bool {
	for _, a := range w.alerts {
		if a.ID == id {
			return true
		}
	}
	return false
}

// decideStartLocked queues an alert's start notification, or holds it for
// a cooldown or quiet hours.
func (w *Watchdog) decideStartLocked(e *evaluation, r notify.Rule, a *Alert) {
	if r.CooldownMinutes > 0 {
		if t, ok := w.cooldown[cooldownKey{a.Rule, a.Subject}]; ok &&
			e.now.Sub(t) < time.Duration(r.CooldownMinutes)*time.Minute {
			a.Held = heldCooldown
			w.dirty = true
			return
		}
	}
	if notify.InQuiet(r.QuietHours, e.now.In(w.cfg.Location)) {
		a.Held = heldQuiet
		w.dirty = true
		return
	}
	if a.Held != "" {
		a.Held = ""
		w.dirty = true
	}
	e.sends = append(e.sends, outgoing{alert: a, copy: cloneAlert(*a), event: EventStarted})
}

// clearLocked clears an active alert: a start still held for quiet hours
// is dropped; a clear is notified (or held for quiet hours) only when the
// start was sent.
func (w *Watchdog) clearLocked(e *evaluation, r notify.Rule, a *Alert) {
	now := e.now
	a.Cleared = &now
	w.dirty, e.changed = true, true
	switch {
	case a.Held == heldQuiet:
		a.Held = ""
	case a.Held == heldCooldown:
	case startSent(a):
		if notify.InQuiet(r.QuietHours, now.In(w.cfg.Location)) {
			a.Held = heldQuiet
			return
		}
		e.sends = append(e.sends, outgoing{alert: a, copy: cloneAlert(*a), event: EventCleared})
	}
}

// releaseHeldLocked sends the notifications held for quiet hours whose
// rule is out of them now: the start of an active alert or a one-off, or
// the clear of an alert whose start was sent.
func (w *Watchdog) releaseHeldLocked(e *evaluation, rules map[string]notify.Rule) {
	for _, a := range w.alerts {
		if a.Held != heldQuiet {
			continue
		}
		r, ok := rules[a.Rule]
		if !ok || !r.Enabled || notify.InQuiet(r.QuietHours, e.now.In(w.cfg.Location)) {
			continue
		}
		switch {
		case a.Cleared == nil || (oneOff(a.Rule) && !startSent(a)):
			w.decideStartLocked(e, r, a)
		case startSent(a):
			a.Held = ""
			w.dirty = true
			e.sends = append(e.sends, outgoing{alert: a, copy: cloneAlert(*a), event: EventCleared})
		default:
			a.Held = ""
			w.dirty = true
		}
	}
}

// jobsLocked alerts the failed and rolled-back jobs not yet looked at that
// finished since jobsSince. Jobs are marked as looked at even when
// upgrade_failed is disabled, so enabling it does not alert old jobs.
func (w *Watchdog) jobsLocked(e *evaluation, finished []jobs.Job, rules map[string]notify.Rule) {
	slices.SortFunc(finished, func(a, b jobs.Job) int {
		if a.FinishedAt == nil || b.FinishedAt == nil {
			return 0
		}
		if c := a.FinishedAt.Compare(*b.FinishedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	r, ok := rules[notify.RuleUpgradeFailed]
	on := ok && r.Enabled
	for _, j := range finished {
		if j.FinishedAt == nil || j.ID == "" {
			continue
		}
		if _, seen := w.jobsSeen[j.ID]; seen {
			continue
		}
		w.jobsSeen[j.ID] = *j.FinishedAt
		w.dirty = true
		if !on || j.FinishedAt.Before(w.jobsSince) {
			continue
		}
		a := w.addLocked(r.Name, j.ID, jobCond(j), *j.FinishedAt)
		cleared := *j.FinishedAt
		a.Cleared = &cleared
		e.changed = true
		w.decideStartLocked(e, r, a)
	}
}

// newErrorsLocked alerts the new log error signatures of this evaluation.
func (w *Watchdog) newErrorsLocked(e *evaluation, r notify.Rule) {
	lines := w.tr.newErrors
	var last *Alert
	for i, l := range lines {
		if i == maxNewErrors {
			last.Details["more"] = len(lines) - maxNewErrors
			break
		}
		c := cond{
			summary:  "New error in the Homebridge log: " + cut(l.signature, maxSummarySignature),
			severity: notify.SeverityWarning,
			details:  map[string]any{"signature": l.signature, "plugin": l.plugin, "example": l.text},
		}
		a := w.addLocked(r.Name, l.signature, c, l.t)
		cleared := l.t
		a.Cleared = &cleared
		e.changed = true
		w.decideStartLocked(e, r, a)
		last = a
	}
	w.tr.newErrors = nil
}

// conditions works out homebridge_down, accessory_unresponsive, low_disk
// and high_memory from the tracker. stay says whether an active alert of
// the subject goes on.
func (w *Watchdog) conditions(r notify.Rule, now time.Time) (map[string]cond, func(string) bool) {
	tr := w.tr
	forDur := time.Duration(r.ForMinutes) * time.Minute
	fire := map[string]cond{}
	switch r.Name {
	case notify.RuleHomebridgeDown:
		down := tr.hbStatus == "down"
		if down && now.Sub(tr.hbSince) >= forDur {
			fire["homebridge"] = cond{
				summary:  "Homebridge has been down for " + minutes(now.Sub(tr.hbSince)),
				severity: notify.SeverityCritical,
				details:  map[string]any{"since": tr.hbSince},
			}
		}
		return fire, func(string) bool { return down }

	case notify.RuleAccessoryUnresponsive:
		for id, u := range tr.unreach {
			if now.Sub(u.since) < forDur {
				continue
			}
			name := u.serviceName
			if name == "" {
				name = id
			}
			details := map[string]any{"uniqueId": id, "since": u.since}
			if u.serviceName != "" {
				details["serviceName"] = u.serviceName
			}
			fire[id] = cond{
				summary:  fmt.Sprintf("Accessory %s has been unresponsive for %s", name, minutes(now.Sub(u.since))),
				severity: notify.SeverityWarning,
				details:  details,
			}
		}
		return fire, func(id string) bool { _, ok := tr.unreach[id]; return ok }

	case notify.RuleLowDisk:
		if tr.diskTotal <= 0 {
			return fire, func(string) bool { return true }
		}
		free, total := tr.diskFree, tr.diskTotal
		pct := 100 * free / total
		if pct < r.Threshold || free < gib {
			fire["disk"] = cond{
				summary: fmt.Sprintf("Disk space is low: %s free (%s of %s)",
					percent(pct), gibs(free), gibs(total)),
				severity: notify.SeverityCritical,
				details:  map[string]any{"freeBytes": free, "totalBytes": total, "freePercent": pct},
			}
		}
		return fire, func(string) bool { return pct < r.Threshold+1 || free < gib }

	case notify.RuleHighMemory:
		count, since, last, used := tr.memRun(r.Threshold)
		if count >= 2 && last.Sub(since) >= forDur {
			fire["memory"] = cond{
				summary: fmt.Sprintf("Memory use has been above %s for %s (%s used)",
					percent(r.Threshold), minutes(last.Sub(since)), percent(used)),
				severity: notify.SeverityWarning,
				details:  map[string]any{"since": since, "usedPercent": used},
			}
		}
		return fire, func(string) bool { return count > 0 }
	}
	return fire, func(string) bool { return false }
}

// crashLoops works out child_bridge_crash_loop from the child bridge
// health over the last ForMinutes.
func crashLoops(r notify.Rule, now time.Time, bridges []recorder.BridgeHealth) (map[string]cond, func(string) bool) {
	window := time.Duration(r.ForMinutes) * time.Minute
	from := now.Add(-window)
	counts := map[string]int{}
	fire := map[string]cond{}
	for _, b := range bridges {
		n := 0
		for _, t := range b.RecentCrashes {
			if !t.Before(from) && t.Before(now) {
				n++
			}
		}
		counts[b.Username] = n
		if n < int(r.Threshold) || b.Username == "" {
			continue
		}
		name := b.Name
		if name == "" {
			name = b.Username
		}
		if b.Plugin != "" {
			name += " (" + b.Plugin + ")"
		}
		fire[b.Username] = cond{
			summary:  fmt.Sprintf("Child bridge %s crashed %d times in %s", name, n, minutes(window)),
			severity: notify.SeverityCritical,
			details:  map[string]any{"name": b.Name, "plugin": b.Plugin, "crashes": n, "windowMinutes": r.ForMinutes},
		}
	}
	return fire, func(u string) bool { return counts[u] >= int(r.Threshold) }
}

// jobKinds are the words for job kinds in summaries.
var jobKinds = map[jobs.Kind]string{
	jobs.KindPluginInstall:   "Plugin install",
	jobs.KindPluginUpdate:    "Plugin update",
	jobs.KindPluginUninstall: "Plugin uninstall",
	jobs.KindBackupRestore:   "Backup restore",
	jobs.KindHomebridge:      "Homebridge update",
	jobs.KindNodeUpgrade:     "Node.js upgrade",
	jobs.KindRebuild:         "Plugin rebuild",
}

// jobCond is the upgrade_failed alert of a job.
func jobCond(j jobs.Job) cond {
	what := jobKinds[j.Kind]
	if what == "" {
		what = "Job " + string(j.Kind)
	}
	if name, _ := j.Args["name"].(string); name != "" {
		what += " of " + name
	}
	c := cond{severity: notify.SeverityCritical, summary: what + " failed"}
	if j.Status == jobs.StatusRolledBack {
		c.severity, c.summary = notify.SeverityWarning, what+" failed and was rolled back"
	}
	c.details = map[string]any{"jobId": j.ID, "kind": string(j.Kind), "status": string(j.Status)}
	if j.Error != "" {
		c.details["error"] = j.Error
	}
	return c
}

// minutes says a duration rounded to minutes.
func minutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 1:
		return "less than a minute"
	case m == 1:
		return "1 minute"
	case m < 120:
		return fmt.Sprintf("%d minutes", m)
	}
	h, m := m/60, m%60
	switch m {
	case 0:
		return fmt.Sprintf("%d hours", h)
	case 1:
		return fmt.Sprintf("%d hours 1 minute", h)
	}
	return fmt.Sprintf("%d hours %d minutes", h, m)
}

// percent says a percentage with at most one decimal.
func percent(p float64) string {
	s := fmt.Sprintf("%.1f", p)
	return strings.TrimSuffix(s, ".0") + "%"
}

// gibs says a size in GiB.
func gibs(b float64) string {
	return fmt.Sprintf("%.1f GiB", b/gib)
}

// cut shortens s to at most n bytes on a rune boundary, adding "…".
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "…"
}

// cloneAlert copies an alert so that the copy shares nothing mutable.
func cloneAlert(a Alert) Alert {
	if a.Cleared != nil {
		c := *a.Cleared
		a.Cleared = &c
	}
	if a.Details != nil {
		a.Details = maps.Clone(a.Details)
	}
	a.Notified = slices.Clone(a.Notified)
	if a.Notified == nil {
		a.Notified = []Delivery{}
	}
	return a
}

// sortedLocked is the alerts newest start first (then id, descending).
func (w *Watchdog) sortedLocked() []*Alert {
	out := slices.Clone(w.alerts)
	slices.SortFunc(out, func(a, b *Alert) int {
		if c := b.Started.Compare(a.Started); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out
}
