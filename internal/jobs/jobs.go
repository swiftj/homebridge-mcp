// Package jobs is the job runner (docs/services.md, Job runner): operations
// that outlast a tool call (plugin install, update and uninstall, backup
// restore; later Homebridge and Node.js changes) run as jobs in the
// background, with a record that survives a restart of this server.
//
// Records are kept as <dir>/<id>.json (mode 0600, directory 0700), written
// with fsutil's atomic write when a job starts, at most every
// persistInterval while its output grows, and when it ends. Finished jobs
// older than KeepDays are pruned when the store opens and when a job ends.
// A job found "running" when the store opens was cut off by a stop of this
// server: it is marked failed with that reason.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Status of a job.
type Status string

// Statuses.
const (
	StatusRunning    Status = "running"
	StatusSucceeded  Status = "succeeded"
	StatusFailed     Status = "failed"
	StatusRolledBack Status = "rolled_back"
)

// Kind of a job.
type Kind string

// Kinds.
const (
	KindPluginInstall   Kind = "plugin_install"
	KindPluginUpdate    Kind = "plugin_update"
	KindPluginUninstall Kind = "plugin_uninstall"
	KindBackupRestore   Kind = "backup_restore"
)

// Limits and defaults.
const (
	// MaxOutput is the most output kept per job: the last MaxOutput bytes.
	MaxOutput = 256 << 10
	// DefaultKeepDays is how long finished jobs are kept.
	DefaultKeepDays = 7
	// persistInterval is the least time between two writes of a running
	// job's record for output alone.
	persistInterval = 2 * time.Second
)

// Job is one job's record.
type Job struct {
	// ID is assigned by Start: sortable by time, unique, [0-9a-z-] only,
	// such as "20261204-040029-k3f9" (UTC time to the second, then 4 random
	// base36 characters), the same form as change-history ids.
	ID   string `json:"id"`
	Kind Kind   `json:"kind"`
	// Args are the job's arguments, already redacted by the caller.
	Args map[string]any `json:"args"`
	// By is the token name of the principal that started it.
	By         string     `json:"by"`
	Status     Status     `json:"status"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	// Error says why a failed or rolled-back job did not succeed.
	Error string `json:"error,omitempty"`
	// Note is a closing remark from the job (what to do next).
	Note string `json:"note,omitempty"`
	// ChangeID is the change-history entry the job recorded.
	ChangeID string `json:"changeId,omitempty"`
	// Result holds job-specific facts set with Run.Set (the preflight, the
	// versions before and after, the rollback), JSON-encodable values only.
	Result map[string]any `json:"result,omitempty"`
	// Output is the job's output: colour codes removed, "\r\n" and lone
	// "\r" turned into "\n", credentials masked (hblog.MaskSecrets, applied
	// per complete line, so a secret split across writes is still masked),
	// the last MaxOutput bytes (cut at a line start where possible), with
	// OutputTruncated set once anything was dropped.
	Output          string `json:"output"`
	OutputTruncated bool   `json:"outputTruncated,omitempty"`
}

// Finished reports whether the job has ended.
func (j Job) Finished() bool { return j.Status != StatusRunning }

// BusyError is returned by Start when an exclusive job is already running.
type BusyError struct {
	Running Job
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("another software change is running (job %s, %s); wait for it to finish (get_job %s)", e.Running.ID, e.Running.Kind, e.Running.ID)
}

// ErrNotFound is returned for an unknown or pruned job id.
var ErrNotFound = errors.New("no job with this id")

// Options tune a Runner. Zero values mean the defaults.
type Options struct {
	// KeepDays: finished jobs older than this are pruned. Default 7.
	KeepDays int
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Runner runs jobs and keeps their records in one directory. It is safe for
// concurrent use and shared by every session of the process.
type Runner struct {
	// Filled in by the implementation.
}

// Open opens (creating it with mode 0700 when missing) the job directory
// dir, an absolute path, refusing a symbolic link or a non-directory and
// narrowing a wider mode to 0700. Records that cannot be read are skipped.
// Jobs left running are marked failed ("homebridge-mcp stopped while the
// job was running; its outcome is unknown"), and old ones pruned.
func Open(dir string, opts Options) (*Runner, error) {
	panic("not implemented")
}

// Spec describes a job to start.
type Spec struct {
	Kind Kind
	Args map[string]any
	By   string
	// Exclusive jobs change software: only one runs at a time. Start
	// refuses a second with *BusyError naming the running one.
	Exclusive bool
}

// Func is a job's body. It runs on its own goroutine with a context that
// ends only when the Runner is closed (never the caller's request
// context). Returning nil marks the job succeeded, unless it called
// Run.RolledBack; returning an error marks it failed with the error's text
// (rolled_back if Run.RolledBack was called). A panic is recovered and
// marks it failed.
type Func func(ctx context.Context, run *Run) error

// Start records a new job as running, writes its record, and runs fn in the
// background. The record is written before Start returns; a write error
// fails Start and fn does not run.
func (r *Runner) Start(spec Spec, fn Func) (Job, error) {
	panic("not implemented")
}

// Get returns a copy of a job's record: the live state of a running job,
// else the stored record. ErrNotFound for an unknown id (ids not of the
// Start form included, without touching the disk).
func (r *Runner) Get(id string) (Job, error) {
	panic("not implemented")
}

// List returns jobs newest first (by StartedAt, then id), at most limit of
// them (0: all), only those with the given status when status is not "",
// and how many match before the limit. Output is left empty in listed
// jobs to keep lists small.
func (r *Runner) List(limit int, status Status) ([]Job, int, error) {
	panic("not implemented")
}

// Wait waits until the job finishes, d passes, or ctx ends, and returns
// its record as it then is (a running job when it has not finished).
// ctx's end is not an error: the current record is returned.
func (r *Runner) Wait(ctx context.Context, id string, d time.Duration) (Job, error) {
	panic("not implemented")
}

// Running returns the exclusive job that is running, if any.
func (r *Runner) Running() (Job, bool) {
	panic("not implemented")
}

// Close cancels the context of every running job, waits up to the given
// time for them to return (their records are then final), and marks the
// ones still running failed ("homebridge-mcp stopped while the job was
// running; its outcome is unknown"). Start fails after Close.
func (r *Runner) Close(wait time.Duration) {
	panic("not implemented")
}

// Run is a running job's handle, for its Func. Its methods are safe for
// concurrent use.
type Run struct {
	// Filled in by the implementation.
}

// ID is the job's id.
func (r *Run) ID() string {
	panic("not implemented")
}

// Write appends output (see Job.Output); it never fails. Run implements
// io.Writer so it can be handed to anything that streams output.
func (r *Run) Write(p []byte) (int, error) {
	panic("not implemented")
}

// Logf appends one line of the job's own narration, such as
// "Restarting Homebridge", prefixed with "[homebridge-mcp] ".
func (r *Run) Logf(format string, args ...any) {
	panic("not implemented")
}

// Set stores a value under key in the job's Result and writes the record.
func (r *Run) Set(key string, value any) {
	panic("not implemented")
}

// SetChangeID records the change-history entry the job made.
func (r *Run) SetChangeID(id string) {
	panic("not implemented")
}

// SetNote sets the job's closing remark.
func (r *Run) SetNote(note string) {
	panic("not implemented")
}

// RolledBack marks that the job undid its own change; it ends as
// rolled_back with reason as its Error, whatever Func returns.
func (r *Run) RolledBack(reason string) {
	panic("not implemented")
}
