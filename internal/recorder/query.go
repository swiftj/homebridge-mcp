package recorder

import "time"

// Point is one value at one time.
type Point struct {
	At    time.Time
	Value float64
}

// Series is the history of one characteristic (or host metric).
type Series struct {
	Type  string
	Count int // records in the window
	Min   Point
	Max   Point
	Last  Point
	// Avg is time-weighted: each value counts until the next one, the last
	// until the end of the window (or the end of recording, when earlier).
	Avg float64
	// Points averages the values into at most maxPoints equal time buckets
	// across the window, each point at its bucket's start; empty buckets
	// are left out. Booleans count as 0 and 1.
	Points []Point
}

// History returns the series of id (an accessory uniqueId or HostID) in
// [from, to), one per characteristic type, sorted by type; only typ when it
// is not "". The value in force at from (the last value before it, within
// one hour, since values are re-recorded hourly) seeds each series so the
// average covers the whole window. maxPoints is clamped to 2-500.
func History(s Scanner, id, typ string, from, to time.Time, maxPoints int) ([]Series, error) {
	panic("recorder.History: not implemented")
}

// Coverage is the share (0-1) of [from, to) the recorder was running,
// from EventRecorderStart and EventRecorderStop. A start with no matching
// stop runs until the last record before the next start, or until to (or
// now, when earlier) if it is the latest start.
func Coverage(s Scanner, from, to, now time.Time) (float64, error) {
	panic("recorder.Coverage: not implemented")
}

// BridgeHealth is the health of one child bridge over a window.
type BridgeHealth struct {
	Username        string
	Name            string
	Plugin          string
	Status          string // latest reported
	PID             *int   // latest reported
	ManuallyStopped bool
	UpSince         *time.Time // the last restart (or first seen up); nil when not up
	RestartCount    int
	CrashCount      int
	RecentCrashes   []time.Time // crashes in the window, newest first, at most 20
	LastCrashAt     *time.Time
	// CrashLoop: CrashLoopCount or more crashes within CrashLoopWindow,
	// ending at or after now minus CrashLoopWindow.
	CrashLoop bool
}

// The crash loop rule (docs/services.md, Child-bridge health).
const (
	CrashLoopCount  = 3
	CrashLoopWindow = 10 * time.Minute
)

// Requested reports whether a restart or stop of the child bridge username
// at about time at was requested (through this server or the Homebridge
// UI), so it is not a crash. Callers answer from the change history; nil
// means none were requested.
type Requested func(username string, at time.Time) bool

// ChildBridgeHealth works out restarts, crashes, crash loops and uptime per
// child bridge from EventChildBridge records in [from, to):
//
//   - A restart is a new pid, or a status change through "down" (or a
//     stop) back to "ok".
//   - A crash is a restart that requested does not account for (within 2
//     minutes before it) and that was not preceded by manuallyStopped.
//   - Bridges are keyed by username compared ignoring case and colons,
//     sorted by name.
func ChildBridgeHealth(s Scanner, from, to, now time.Time, requested Requested) ([]BridgeHealth, error) {
	panic("recorder.ChildBridgeHealth: not implemented")
}

// AccessoryRef names a live accessory service for Unresponsive.
type AccessoryRef struct {
	UniqueID    string
	ServiceName string
	Type        string
	// Group is the plugin (for a child bridge) or bridge name the
	// accessory belongs to; results are grouped by it.
	Group string
	// Unreachable is true when its characteristics answer with no values
	// now.
	Unreachable bool
}

// Reason is one piece of evidence.
type Reason struct {
	Kind   string // ReasonUnreachable, ReasonLogErrors, ReasonStale
	Detail string
	At     time.Time // when it was last seen
}

// Reasons.
const (
	ReasonUnreachable = "unreachable" // not answering now, or unreachable events in the window
	ReasonLogErrors   = "log_errors"  // log errors or warnings naming the accessory
	ReasonStale       = "stale_value" // a usually-changing value has not changed for much longer than usual
)

// Finding is one accessory that may not be responding.
type Finding struct {
	AccessoryRef
	Reasons []Reason
}

// Unresponsive returns the live accessories with evidence of not
// responding in [from, to), sorted by Group then ServiceName:
//
//   - ReasonUnreachable: ref.Unreachable, or EventUnreachable records for
//     it in the window not followed by EventReachable.
//   - ReasonLogErrors: KindLog records whose text contains the service name
//     (whole words, case-insensitive, names of at least 3 characters); the
//     detail counts them and quotes the latest, cut to 200 bytes.
//   - ReasonStale: a numeric characteristic that changed at least 6 times
//     in the window but whose last change is older than 4 times its median
//     interval between changes, and at least 1 hour.
func Unresponsive(s Scanner, from, to time.Time, live []AccessoryRef) ([]Finding, error) {
	panic("recorder.Unresponsive: not implemented")
}

// LastSeen returns, for each accessory name (accessory information Name,
// and service name) in EventSnapshot records of [from, to), the time of
// the latest snapshot that listed it.
func LastSeen(s Scanner, from, to time.Time) (map[string]time.Time, error) {
	panic("recorder.LastSeen: not implemented")
}
