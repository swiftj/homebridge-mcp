package recorder

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
	"github.com/swiftj/homebridge-mcp/internal/socketio"
)

// Socket is one socket.io namespace connection. *socketio.Conn implements
// it; tests use a fake.
type Socket interface {
	Emit(ctx context.Context, event string, args ...any) error
	EmitAck(ctx context.Context, event string, args ...any) ([]json.RawMessage, error)
	Events() <-chan socketio.Event
	Done() <-chan struct{}
	Err() error
	Close() error
}

// Dialer connects to a namespace of the Homebridge UI, authenticated.
type Dialer func(ctx context.Context, namespace string) (Socket, error)

// Source is the Homebridge UI REST API the recorder polls when a socket
// cannot be kept open, and for host metrics. *hbui.Client implements it.
type Source interface {
	Accessories(ctx context.Context) ([]hbui.Accessory, error)
	ChildBridges(ctx context.Context) ([]map[string]any, error)
	HomebridgeStatus(ctx context.Context) (map[string]any, error)
	SystemMetric(ctx context.Context, metric hbui.SystemMetric) (json.RawMessage, error)
	LogTail(ctx context.Context, maxBytes int, colour bool) (hbui.LogTail, error)
}

// HostStat reads host facts the Homebridge UI does not report. The default
// uses syscall.Statfs and os.Stat; tests replace it.
type HostStat interface {
	// Disk returns free and total bytes of the file system holding path.
	Disk(path string) (free, total uint64, err error)
	// FileSize returns the size of the file at path.
	FileSize(path string) (int64, error)
}

// Change tells live resources what changed (docs/services.md, Live
// resources).
type Change struct {
	// Kind is ChangeStatus, ChangeAccessory or ChangeLog.
	Kind string
	// ID is the accessory uniqueId for ChangeAccessory.
	ID string
}

// Change kinds.
const (
	ChangeStatus    = "status"    // Homebridge or a child bridge changed status
	ChangeAccessory = "accessory" // a characteristic value changed
	ChangeLog       = "log"       // new log lines arrived (at most every 5 s)
)

// Config is what Run needs.
type Config struct {
	// Store is required.
	Store *Store
	// Dial connects to the socket.io feeds; nil means poll only.
	Dial Dialer
	// Source polls; required.
	Source Source
	// Interval of host samples and of polling fallback; default 60s.
	Interval time.Duration
	// StoragePath is the Homebridge storage directory (disk samples);
	// LogPath its homebridge.log (log size samples). Empty skips them.
	StoragePath string
	LogPath     string
	// Host reads disk and file sizes; nil means the real host.
	Host HostStat
	// OnChange is called (from the recorder's goroutines, never blocking
	// for long) for each change live resources care about. May be nil.
	OnChange func(Change)
	// OnPoll is called after each REST poll of a feed (accessories,
	// status, child-bridges, log) with how long it took and its error;
	// not for polls cut short by the end of ctx. May be nil.
	OnPoll func(feed string, took time.Duration, err error)
	Logger *slog.Logger
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Run records until ctx ends, then writes EventRecorderStop and returns
// nil. It returns an error only for a bad Config.
//
// Behaviour (docs/services.md, Recorder):
//
//   - At start: EventRecorderStart, then a snapshot of every accessory's
//     values (KindValue per numeric or boolean characteristic), an
//     EventSnapshot, the Homebridge status and every child bridge's status.
//   - Feeds, each in its own goroutine, each reconnecting with backoff
//     (1 s doubling to 1 min) and falling back to polling at Interval while
//     disconnected (EventFeed records each switch, the first mode
//     included; a feed counts as push once subscribed, the accessories
//     feed once its first "accessories-data" arrives):
//   - "/accessories": emit "get-accessories"; each "accessories-data"
//     event carries changed services; record values that changed
//     (compared with the latest value kept in memory) and
//     EventUnreachable/EventReachable transitions (on EventReachable all
//     its values are recorded again); "accessory-control-failure" becomes
//     EventControlFailure; "accessories-reload-required" asks again. The
//     first push after connecting is the full list. If none arrives within
//     30 s (Homebridge not in insecure mode) the feed polls, retrying the
//     socket after 1 min.
//   - "/status": emit "monitor-server-status"; each "homebridge-status"
//     event whose status differs from the last becomes
//     EventHomebridgeStatus.
//   - "/child-bridges": emit "monitor-child-bridge-status"; each
//     "child-bridge-status-update" whose status, pid or manuallyStopped
//     differs from the last for that bridge becomes EventChildBridge.
//     After subscribing, the ack event "get-homebridge-child-bridge-status"
//     resynchronises. Polling compares GET child-bridges the same way.
//   - "/log": emit "tail-log" with {"cols": 200, "rows": 50}; "stdout"
//     chunks are split into lines (stripping colour, joining partial
//     lines), parsed with hblog, masked, and warning and error lines are
//     stored as KindLog, with the line's own time (receipt time when it
//     has none). Polling reads the last 64 KiB with LogTail. The tail sent
//     after connecting, and every poll, may repeat stored lines: until a
//     line newer than the newest stored one appears, lines older than it,
//     or equal in time and text to a recently stored one, are skipped (the
//     first time, stored lines are read back over the span the text
//     covers).
//   - Hourly: every latest value again (so a query never looks back
//     further than an hour) and an EventSnapshot.
//   - At start and every Interval: host samples (cpuLoad and memory from SystemMetric
//     "cpu" and "ram", disk from StoragePath, log size from LogPath,
//     cpuTemp when the cpu metric reports it), and Store.Prune at the
//     first sample after UTC midnight.
//   - OnChange: ChangeStatus on status events, ChangeAccessory per changed
//     accessory, ChangeLog at most every 5 s while lines arrive.
//   - Memory: only the latest value per characteristic and per bridge.
//   - Store errors are logged, never fatal.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Store == nil {
		return errors.New("recorder: Config.Store is required")
	}
	opts := defaultRunOptions()
	opts.store = cfg.Store
	return run(ctx, cfg, opts)
}
