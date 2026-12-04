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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/fsutil"
	"github.com/swiftj/homebridge-mcp/internal/hblog"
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
	KindHomebridge      Kind = "homebridge_update"
	KindNodeUpgrade     Kind = "node_upgrade"
	KindRebuild         Kind = "rebuild"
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

// errClosed is returned by Start after Close.
var errClosed = errors.New("jobs: the job runner is closed")

// stoppedReason is the Error of a job cut off by a stop of this server.
const stoppedReason = "homebridge-mcp stopped while the job was running; its outcome is unknown"

// logPrefix starts every line Logf writes.
const logPrefix = "[homebridge-mcp] "

// File modes.
const (
	dirMode  = 0o700
	fileMode = 0o600
)

// maxRecordSize bounds how much of one record file is read: MaxOutput of
// output, JSON-escaped, with room for arguments and results.
const maxRecordSize = 16 << 20

// idTimeLayout is the time part of an id, in UTC.
const idTimeLayout = "20060102-150405"

// idSuffixLen is the number of random base36 characters at the end of an id.
const idSuffixLen = 4

// idAttempts bounds the retries for an unused id.
const idAttempts = 100

const base36 = "0123456789abcdefghijklmnopqrstuvwxyz"

// idPattern matches the ids Start assigns, and nothing that could name a
// path outside the directory.
var idPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-z]{4}$`)

// validID reports whether id has the form Start assigns.
func validID(id string) bool { return idPattern.MatchString(id) }

// Options tune a Runner. Zero values mean the defaults.
type Options struct {
	// KeepDays: finished jobs older than this are pruned. Default 7.
	KeepDays int
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Runner runs jobs and keeps their records in one directory. It is safe for
// concurrent use and shared by every session of the process.
//
// Every job is indexed in memory: a running one by its live Run, a finished
// one by the bytes of its record, so Get and List do not read the
// directory. The in-memory state is authoritative; a record whose write
// failed is written again at the next chance.
type Runner struct {
	dir  string
	opts Options
	// persistEvery is persistInterval, shortened by tests.
	persistEvery time.Duration

	ctx    context.Context // cancelled by Close; parent of every job's context
	cancel context.CancelFunc
	wg     sync.WaitGroup // running job goroutines

	mu        sync.Mutex
	closed    bool
	entries   map[string]*entry
	exclusive *Run // the exclusive job running, if any
}

// entry is one job in the index.
type entry struct {
	id       string
	started  time.Time
	finished time.Time // zero while running
	status   Status
	run      *Run   // set while the job runs
	data     []byte // the record's bytes, once finished
	saved    bool   // data is on disk
}

// Open opens (creating it with mode 0700 when missing) the job directory
// dir, an absolute path, refusing a symbolic link or a non-directory and
// narrowing a wider mode to 0700. Records that cannot be read are skipped.
// Jobs left running are marked failed ("homebridge-mcp stopped while the
// job was running; its outcome is unknown"), and old ones pruned.
func Open(dir string, opts Options) (*Runner, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("jobs: directory %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if opts.KeepDays <= 0 {
		opts.KeepDays = DefaultKeepDays
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), dirMode); err != nil {
			return nil, fmt.Errorf("jobs: create parent directory: %w", err)
		}
		if err := os.Mkdir(dir, dirMode); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("jobs: create directory: %w", err)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("jobs: %w", err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("jobs: %s is a symbolic link", dir)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("jobs: %s is not a directory", dir)
	}
	if fi.Mode().Perm() != dirMode {
		if err := os.Chmod(dir, dirMode); err != nil {
			return nil, fmt.Errorf("jobs: set directory mode: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	r := &Runner{
		dir:          dir,
		opts:         opts,
		persistEvery: persistInterval,
		ctx:          ctx,
		cancel:       cancel,
		entries:      map[string]*entry{},
	}
	if err := r.load(); err != nil {
		cancel()
		return nil, err
	}
	r.mu.Lock()
	r.pruneLocked()
	r.mu.Unlock()
	return r, nil
}

// load reads every record into the index, marking jobs left running as
// failed. Files that cannot be read or parsed, or whose content does not
// match their name, are skipped.
func (r *Runner) load() error {
	des, err := os.ReadDir(r.dir)
	if err != nil {
		return fmt.Errorf("jobs: read directory: %w", err)
	}
	for _, de := range des {
		id, ok := strings.CutSuffix(de.Name(), ".json")
		if !ok || !validID(id) || !de.Type().IsRegular() {
			continue
		}
		data, err := readFile(r.path(id))
		if err != nil {
			continue
		}
		var j Job
		if err := json.Unmarshal(data, &j); err != nil || j.ID != id || j.StartedAt.IsZero() {
			continue
		}
		saved := true
		if j.Status == StatusRunning {
			now := r.opts.Now().UTC()
			j.Status = StatusFailed
			j.Error = stoppedReason
			j.FinishedAt = &now
			if data, err = marshalJob(j); err != nil {
				continue
			}
			saved = fsutil.WriteFileAtomic(r.path(id), data, fileMode) == nil
		}
		e := &entry{id: id, started: j.StartedAt, status: j.Status, data: data, saved: saved}
		if j.FinishedAt != nil {
			e.finished = *j.FinishedAt
		} else {
			e.finished = j.StartedAt
		}
		r.entries[id] = e
	}
	return nil
}

// readFile reads a regular file of at most maxRecordSize bytes, refusing
// anything else (a symlink included).
func readFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxRecordSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRecordSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxRecordSize)
	}
	return data, nil
}

func (r *Runner) path(id string) string { return filepath.Join(r.dir, id+".json") }

// exists reports whether anything is at path.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// newIDLocked returns an unused id for a job started at t.
func (r *Runner) newIDLocked(t time.Time) (string, error) {
	prefix := t.UTC().Format(idTimeLayout) + "-"
	for range idAttempts {
		var b strings.Builder
		b.WriteString(prefix)
		for range idSuffixLen {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(base36))))
			if err != nil {
				return "", fmt.Errorf("jobs: random id: %w", err)
			}
			b.WriteByte(base36[n.Int64()])
		}
		id := b.String()
		if _, taken := r.entries[id]; taken || exists(r.path(id)) {
			continue
		}
		return id, nil
	}
	return "", errors.New("jobs: no unused id found")
}

// marshalJob encodes a record as written to its file.
func marshalJob(j Job) ([]byte, error) {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("jobs: encode record: %w", err)
	}
	return append(data, '\n'), nil
}

// decodeJob decodes a record's bytes.
func decodeJob(data []byte) (Job, error) {
	var j Job
	if err := json.Unmarshal(data, &j); err != nil {
		return Job{}, fmt.Errorf("jobs: decode record: %w", err)
	}
	return j, nil
}

// cloneJob returns a deep copy of j, as it reads from its file.
func cloneJob(j Job) (Job, error) {
	data, err := json.Marshal(j)
	if err != nil {
		return Job{}, fmt.Errorf("jobs: encode record: %w", err)
	}
	return decodeJob(data)
}

// pruneLocked removes finished jobs that ended before the KeepDays cutoff.
// A record that cannot be removed stays. It also retries writing records
// whose last write failed.
func (r *Runner) pruneLocked() {
	cutoff := r.opts.Now().Add(-time.Duration(r.opts.KeepDays) * 24 * time.Hour)
	for id, e := range r.entries {
		if e.run != nil {
			continue
		}
		if e.finished.Before(cutoff) {
			if err := os.Remove(r.path(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			delete(r.entries, id)
			continue
		}
		if !e.saved {
			e.saved = fsutil.WriteFileAtomic(r.path(id), e.data, fileMode) == nil
		}
	}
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
	if fn == nil {
		return Job{}, errors.New("jobs: no job function")
	}
	// A copy of the arguments, as they read from the record; this also
	// refuses arguments that cannot be encoded.
	var args map[string]any
	if spec.Args != nil {
		data, err := json.Marshal(spec.Args)
		if err != nil {
			return Job{}, fmt.Errorf("jobs: encode arguments: %w", err)
		}
		if err := json.Unmarshal(data, &args); err != nil {
			return Job{}, fmt.Errorf("jobs: decode arguments: %w", err)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return Job{}, errClosed
	}
	if spec.Exclusive && r.exclusive != nil {
		running, err := cloneJob(r.exclusive.snapshot(true))
		if err != nil {
			return Job{}, err
		}
		return Job{}, &BusyError{Running: running}
	}
	r.pruneLocked() // also retries unsaved records

	now := r.opts.Now().UTC()
	id, err := r.newIDLocked(now)
	if err != nil {
		return Job{}, err
	}
	ctx, cancel := context.WithCancel(r.ctx)
	run := &Run{
		runner: r,
		cancel: cancel,
		done:   make(chan struct{}),
		job: Job{
			ID:        id,
			Kind:      spec.Kind,
			Args:      args,
			By:        spec.By,
			Status:    StatusRunning,
			StartedAt: now,
		},
	}
	if _, _, err := run.persist(); err != nil {
		cancel()
		return Job{}, err
	}
	r.entries[id] = &entry{id: id, started: now, status: StatusRunning, run: run}
	if spec.Exclusive {
		r.exclusive = run
	}
	r.wg.Add(1)
	go r.execute(ctx, run, fn)
	return cloneJob(run.snapshot(true))
}

// execute runs fn and ends the job with its outcome.
func (r *Runner) execute(ctx context.Context, run *Run, fn Func) {
	defer r.wg.Done()
	var (
		err      error
		panicked bool
	)
	func() {
		defer func() {
			if p := recover(); p != nil {
				panicked = true
				err = fmt.Errorf("internal error: %v", p)
			}
		}()
		err = fn(ctx, run)
	}()

	run.mu.Lock()
	status, reason := StatusSucceeded, ""
	switch {
	case panicked:
		status, reason = StatusFailed, err.Error()
	case run.rolledBack:
		status, reason = StatusRolledBack, run.rollbackReason
		if reason == "" && err != nil {
			reason = err.Error()
		}
	case err != nil:
		status, reason = StatusFailed, err.Error()
	}
	run.mu.Unlock()
	run.finish(status, reason)
}

// retire moves a finished job from its live Run to its stored record and
// prunes old jobs.
func (r *Runner) retire(run *Run, j Job, data []byte, saved bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.exclusive == run {
		r.exclusive = nil
	}
	if data == nil {
		// The record could not be encoded; keep what can be.
		j.Result = nil
		data, _ = marshalJob(j)
		saved = false
	}
	e := r.entries[j.ID]
	if e == nil {
		e = &entry{id: j.ID, started: j.StartedAt}
		r.entries[j.ID] = e
	}
	e.run = nil
	e.status = j.Status
	e.data = data
	e.saved = saved
	if j.FinishedAt != nil {
		e.finished = *j.FinishedAt
	}
	r.pruneLocked()
}

// Get returns a copy of a job's record: the live state of a running job,
// else the stored record. ErrNotFound for an unknown id (ids not of the
// Start form included, without touching the disk).
func (r *Runner) Get(id string) (Job, error) {
	if !validID(id) {
		return Job{}, ErrNotFound
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	if e.run != nil {
		return cloneJob(e.run.snapshot(true))
	}
	return decodeJob(e.data)
}

// List returns jobs newest first (by StartedAt, then id), at most limit of
// them (0: all), only those with the given status when status is not "",
// and how many match before the limit. Output is left empty in listed
// jobs to keep lists small.
func (r *Runner) List(limit int, status Status) ([]Job, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	matched := make([]*entry, 0, len(r.entries))
	for _, e := range r.entries {
		st := e.status
		if e.run != nil {
			st = StatusRunning
		}
		if status != "" && st != status {
			continue
		}
		matched = append(matched, e)
	}
	slices.SortFunc(matched, func(a, b *entry) int {
		if c := b.started.Compare(a.started); c != 0 {
			return c
		}
		return strings.Compare(b.id, a.id)
	})
	total := len(matched)
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	out := make([]Job, 0, len(matched))
	for _, e := range matched {
		var (
			j   Job
			err error
		)
		if e.run != nil {
			j, err = cloneJob(e.run.snapshot(false))
		} else {
			j, err = decodeJob(e.data)
		}
		if err != nil {
			return nil, 0, err
		}
		j.Output = ""
		out = append(out, j)
	}
	return out, total, nil
}

// Wait waits until the job finishes, d passes, or ctx ends, and returns
// its record as it then is (a running job when it has not finished).
// ctx's end is not an error: the current record is returned.
func (r *Runner) Wait(ctx context.Context, id string, d time.Duration) (Job, error) {
	if !validID(id) {
		return Job{}, ErrNotFound
	}
	r.mu.Lock()
	e, ok := r.entries[id]
	var done chan struct{}
	if ok && e.run != nil {
		done = e.run.done
	}
	r.mu.Unlock()
	if !ok {
		return Job{}, ErrNotFound
	}
	if done != nil && d > 0 {
		t := time.NewTimer(d)
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	return r.Get(id)
}

// Running returns the exclusive job that is running, if any.
func (r *Runner) Running() (Job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.exclusive == nil {
		return Job{}, false
	}
	j, err := cloneJob(r.exclusive.snapshot(true))
	if err != nil {
		return Job{}, false
	}
	return j, true
}

// Close cancels the context of every running job, waits up to the given
// time for them to return (their records are then final), and marks the
// ones still running failed ("homebridge-mcp stopped while the job was
// running; its outcome is unknown"). Start fails after Close.
func (r *Runner) Close(wait time.Duration) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.cancel()
	var live []*Run
	for _, e := range r.entries {
		if e.run != nil {
			live = append(live, e.run)
		}
	}
	r.mu.Unlock()

	if len(live) > 0 && wait > 0 {
		all := make(chan struct{})
		go func() {
			r.wg.Wait()
			close(all)
		}()
		t := time.NewTimer(wait)
		select {
		case <-all:
		case <-t.C:
		}
		t.Stop()
	}
	for _, run := range live {
		run.finish(StatusFailed, stoppedReason)
	}
}

// Run is a running job's handle, for its Func. Its methods are safe for
// concurrent use.
type Run struct {
	runner *Runner
	cancel context.CancelFunc
	done   chan struct{} // closed once the job has ended and is retired

	// persistMu orders record writes: the snapshot is taken under it, so
	// a later write never carries an older state.
	persistMu sync.Mutex

	mu             sync.Mutex
	job            Job // Output and OutputTruncated are kept below
	out            []byte
	truncated      bool
	partial        []byte // the current line, not yet ended
	pendingCR      bool   // the last byte written was a "\r"
	rolledBack     bool
	rollbackReason string
	finished       bool
	dirty          bool // output changed since the last write
	lastPersist    time.Time
	timer          *time.Timer // pending output write
}

// ID is the job's id.
func (r *Run) ID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.job.ID
}

// Write appends output (see Job.Output); it never fails. Run implements
// io.Writer so it can be handed to anything that streams output.
func (r *Run) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished || len(p) == 0 {
		return len(p), nil
	}
	r.writeLocked(p)
	r.outputChangedLocked()
	return len(p), nil
}

// writeLocked feeds p through line splitting and normalisation.
func (r *Run) writeLocked(p []byte) {
	for _, c := range p {
		if r.pendingCR {
			r.pendingCR = false
			r.endLineLocked()
			if c == '\n' {
				continue // "\r\n" is one line end
			}
		}
		switch c {
		case '\r':
			r.pendingCR = true
		case '\n':
			r.endLineLocked()
		default:
			r.partial = append(r.partial, c)
			if len(r.partial) >= MaxOutput {
				// A line this long is kept in pieces rather than held.
				r.appendOutLocked(cleanLine(r.partial))
				r.partial = r.partial[:0]
			}
		}
	}
}

// endLineLocked ends the current line.
func (r *Run) endLineLocked() {
	line := cleanLine(r.partial)
	r.partial = r.partial[:0]
	r.appendOutLocked(line + "\n")
}

// cleanLine strips colour codes from one line and masks credentials in it.
func cleanLine(b []byte) string {
	return hblog.MaskSecrets(hblog.StripANSI(string(b)))
}

// appendOutLocked appends cleaned text to the output, compacting it to its
// last MaxOutput bytes once it reaches twice that.
func (r *Run) appendOutLocked(s string) {
	r.out = append(r.out, s...)
	if len(r.out) > 2*MaxOutput {
		kept, cut := trimOutput(r.out)
		if cut {
			r.out = append(make([]byte, 0, len(kept)+MaxOutput/4), kept...)
			r.truncated = true
		}
	}
}

// trimOutput returns the last MaxOutput bytes of b, starting at a line
// start where one exists in that window, and whether anything was dropped.
func trimOutput(b []byte) ([]byte, bool) {
	if len(b) <= MaxOutput {
		return b, false
	}
	cut := len(b) - MaxOutput
	if b[cut-1] != '\n' {
		if i := bytes.IndexByte(b[cut:], '\n'); i >= 0 && cut+i+1 < len(b) {
			cut += i + 1
		}
	}
	return b[cut:], true
}

// outputChangedLocked schedules a write of the record for new output, no
// sooner than persistEvery after the last one.
func (r *Run) outputChangedLocked() {
	r.dirty = true
	if r.timer != nil || r.finished {
		return
	}
	delay := max(r.runner.persistEvery-time.Since(r.lastPersist), 0)
	r.timer = time.AfterFunc(delay, r.onTimer)
}

// onTimer writes the record for output growth.
func (r *Run) onTimer() {
	r.mu.Lock()
	r.timer = nil
	skip := r.finished || !r.dirty
	r.mu.Unlock()
	if !skip {
		_, _, _ = r.persist() // a failure is retried at the next write
	}
}

// snapshot returns the record as it stands, with the unfinished line shown
// (masked as it stands) when withOutput is set. Result values are shared:
// callers that hand it out clone it.
func (r *Run) snapshot(withOutput bool) Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked(withOutput)
}

func (r *Run) snapshotLocked(withOutput bool) Job {
	j := r.job
	if r.job.FinishedAt != nil {
		t := *r.job.FinishedAt
		j.FinishedAt = &t
	}
	if r.job.Result != nil {
		j.Result = make(map[string]any, len(r.job.Result))
		for k, v := range r.job.Result {
			j.Result[k] = v
		}
	}
	j.OutputTruncated = r.truncated
	if withOutput {
		view := r.out
		if len(r.partial) > 0 {
			view = append(slices.Clip(view), cleanLine(r.partial)...)
		}
		kept, cut := trimOutput(view)
		j.Output = string(kept)
		j.OutputTruncated = r.truncated || cut
	}
	return j
}

// persist writes the record and returns it with its bytes (nil when it
// cannot be encoded) and the write error. A failed write leaves the record
// marked for another try.
func (r *Run) persist() (Job, []byte, error) {
	r.persistMu.Lock()
	defer r.persistMu.Unlock()

	r.mu.Lock()
	j := r.snapshotLocked(true)
	r.dirty = false
	r.lastPersist = time.Now()
	r.mu.Unlock()

	data, err := marshalJob(j)
	if err == nil {
		err = fsutil.WriteFileAtomic(r.runner.path(j.ID), data, fileMode)
		if err != nil {
			err = fmt.Errorf("jobs: %w", err)
		}
	} else {
		data = nil
	}
	if err != nil {
		r.mu.Lock()
		r.dirty = true
		r.mu.Unlock()
	}
	return j, data, err
}

// finish ends the job with status and reason unless it has ended already:
// the unfinished line is flushed, the record written and retired, and
// waiters released.
func (r *Run) finish(status Status, reason string) {
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return
	}
	if r.pendingCR || len(r.partial) > 0 {
		r.pendingCR = false
		r.endLineLocked()
	}
	now := r.runner.opts.Now().UTC()
	r.job.Status = status
	r.job.Error = hblog.MaskSecrets(reason)
	r.job.FinishedAt = &now
	r.finished = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()

	j, data, err := r.persist()
	r.cancel()
	r.runner.retire(r, j, data, err == nil)
	close(r.done)
}

// Logf appends one line of the job's own narration, such as
// "Restarting Homebridge", prefixed with "[homebridge-mcp] ".
func (r *Run) Logf(format string, args ...any) {
	msg := strings.TrimSuffix(fmt.Sprintf(format, args...), "\n")
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return
	}
	if r.pendingCR || len(r.partial) > 0 {
		r.pendingCR = false
		r.endLineLocked()
	}
	r.writeLocked([]byte(logPrefix + msg + "\n"))
	r.outputChangedLocked()
}

// Set stores a value under key in the job's Result and writes the record.
func (r *Run) Set(key string, value any) {
	// Keep the value as it reads from the record, so the record can always
	// be encoded and copies do not share the caller's data.
	var v any
	if data, err := json.Marshal(value); err != nil {
		v = fmt.Sprintf("(value cannot be recorded: %v)", err)
	} else if err := json.Unmarshal(data, &v); err != nil {
		v = fmt.Sprintf("(value cannot be recorded: %v)", err)
	}
	r.update(func() {
		if r.job.Result == nil {
			r.job.Result = map[string]any{}
		}
		r.job.Result[key] = v
	})
}

// SetChangeID records the change-history entry the job made.
func (r *Run) SetChangeID(id string) {
	r.update(func() { r.job.ChangeID = id })
}

// SetNote sets the job's closing remark.
func (r *Run) SetNote(note string) {
	r.update(func() { r.job.Note = note })
}

// update applies f to a running job's record and writes it.
func (r *Run) update(f func()) {
	r.mu.Lock()
	if r.finished {
		r.mu.Unlock()
		return
	}
	f()
	r.mu.Unlock()
	_, _, _ = r.persist() // a failure is retried at the next write
}

// RolledBack marks that the job undid its own change; it ends as
// rolled_back with reason as its Error, whatever Func returns.
func (r *Run) RolledBack(reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rolledBack = true
	r.rollbackReason = reason
}
