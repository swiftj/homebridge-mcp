// Package recorder keeps the server's own history of Homebridge
// (docs/services.md, Recorder): characteristic values, events, host samples
// and log warnings and errors, in append-only day files under
// <data-dir>/history, and the queries the history tools run on them.
//
// The package has three parts:
//
//   - store.go: the day files (Store: Append, Scan, Prune).
//   - query.go: pure functions over a Scanner (series, coverage,
//     child-bridge health, unresponsive accessories, last-seen names).
//   - live.go: Run, the loop that fills the store from the Homebridge UI's
//     socket.io feeds, falling back to polling, plus host samples.
package recorder

import "time"

// Kind of a Record.
type Kind string

// Kinds.
const (
	// KindValue: a numeric or boolean value. ID is an accessory uniqueId
	// (Type the characteristic type) or HostID (Type a HostMetric).
	KindValue Kind = "value"
	// KindEvent: something that happened; Event names it.
	KindEvent Kind = "event"
	// KindLog: a warning or error line from the Homebridge log, masked.
	// Data: "level" ("warn" or "error"), "plugin" (the bracketed prefix,
	// may be ""), "text" (the masked line without colour, at most 2000
	// bytes).
	KindLog Kind = "log"
)

// HostID is the ID of host samples.
const HostID = "@host"

// Host metrics, the Type of KindValue records with ID HostID.
const (
	HostCPULoad      = "cpuLoad"      // percent, 0-100
	HostMemAvailable = "memAvailable" // bytes
	HostMemTotal     = "memTotal"     // bytes
	HostDiskFree     = "diskFree"     // bytes free on the Homebridge storage path
	HostDiskTotal    = "diskTotal"    // bytes
	HostLogSize      = "logSize"      // bytes of homebridge.log
	HostCPUTemp      = "cpuTemp"      // degrees Celsius, when reported
)

// Events, the Event of KindEvent records.
const (
	// EventRecorderStart and EventRecorderStop bracket the periods the
	// recorder ran, so gaps are explicit. A start without a stop (a crash)
	// counts as running until the last record before the next start.
	EventRecorderStart = "recorder_start"
	EventRecorderStop  = "recorder_stop"
	// EventHomebridgeStatus: Data "status" ("ok", "pending", "down").
	EventHomebridgeStatus = "homebridge_status"
	// EventChildBridge: a child bridge's status or process changed. ID is
	// the username (AA:BB:CC:DD:EE:FF as reported); Data "status", "pid"
	// (number or absent), "manuallyStopped" (bool), "name", "plugin".
	EventChildBridge = "child_bridge"
	// EventControlFailure: the Homebridge UI reported an accessory control
	// failure. Data "message".
	EventControlFailure = "control_failure"
	// EventUnreachable and EventReachable: an accessory's characteristics
	// stopped or started answering (all values null, or values again). ID
	// is the uniqueId; Data "serviceName".
	EventUnreachable = "unreachable"
	EventReachable   = "reachable"
	// EventFeed: a feed switched mode. Data "feed" ("accessories",
	// "status", "child-bridges", "log"), "mode" ("push", "poll" or "off"),
	// "reason".
	EventFeed = "feed"
	// EventSnapshot: written hourly with the live accessories. Data
	// "accessories": [{"uniqueId", "serviceName", "name" (accessory
	// information Name), "type", "bridge" (instance username, "" for the
	// main bridge)}]. Used by last-seen and stale-cache queries.
	EventSnapshot = "snapshot"
)

// Record is one line of a day file. Field names are short because there
// are many lines.
type Record struct {
	Time  time.Time      `json:"t"`
	Kind  Kind           `json:"k"`
	ID    string         `json:"id,omitempty"`
	Type  string         `json:"c,omitempty"`
	Value any            `json:"v,omitempty"` // float64 or bool for KindValue
	Event string         `json:"e,omitempty"`
	Data  map[string]any `json:"d,omitempty"`
}

// Scanner is what the queries read: records in time order within a window.
// *Store implements it.
type Scanner interface {
	// Scan calls fn for each record with from <= Time < to, in time order,
	// until fn returns false.
	Scan(from, to time.Time, fn func(Record) bool) error
}
