package recorder

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// appender is the part of *Store the live loop uses; tests pass a memory
// fake through run.
type appender interface {
	Append(recs ...Record) error
	Scan(from, to time.Time, fn func(Record) bool) error
	Prune() error
}

// runOptions are the internal tunables of the live loop. Run uses
// defaultRunOptions; tests shorten the durations.
type runOptions struct {
	store appender
	// backoffMin and backoffMax bound the reconnect delay of a feed.
	backoffMin, backoffMax time.Duration
	// silence is how long the accessories feed may stay silent after
	// connecting before it counts as unavailable.
	silence time.Duration
	// logRate is the shortest time between two ChangeLog notifications.
	logRate time.Duration
	// hourly is the period of the full re-record and snapshot.
	hourly time.Duration
	// opTimeout bounds one dial, subscription or REST request; ackTimeout
	// one acknowledged emit.
	opTimeout, ackTimeout time.Duration
	// loc is the time zone of Homebridge log timestamps.
	loc *time.Location
}

func defaultRunOptions() runOptions {
	return runOptions{
		backoffMin: time.Second,
		backoffMax: time.Minute,
		silence:    30 * time.Second,
		logRate:    5 * time.Second,
		hourly:     time.Hour,
		opTimeout:  30 * time.Second,
		ackTimeout: 10 * time.Second,
		loc:        time.Local,
	}
}

// defaultInterval is the host sample and polling period when
// Config.Interval is zero.
const defaultInterval = 60 * time.Second

// recorder is the state of one Run.
type recorder struct {
	cfg      Config
	opts     runOptions
	store    appender
	host     HostStat
	log      *slog.Logger
	now      func() time.Time
	interval time.Duration

	// wmu orders appends, so records reach the store in the order their
	// times were stamped.
	wmu sync.Mutex

	// mu guards the latest values shared by the feeds, their polls and the
	// hourly re-record.
	mu           sync.Mutex
	services     map[string]*serviceState
	bridges      map[string]bridgeState // by upper-case username
	hbStatus     string
	snapshotDone bool

	// nmu guards the ChangeLog rate limit.
	nmu           sync.Mutex
	lastLogNotify time.Time // monotonic, real time
	logPending    bool
	logTimer      *time.Timer
	notifyStopped bool
	flushes       sync.WaitGroup
}

// run is Run with the store and tunables explicit.
func run(ctx context.Context, cfg Config, opts runOptions) error {
	if opts.store == nil {
		return errors.New("recorder: Config.Store is required")
	}
	if cfg.Source == nil {
		return errors.New("recorder: Config.Source is required")
	}
	if cfg.Interval < 0 {
		return errors.New("recorder: Config.Interval must not be negative")
	}
	r := &recorder{
		cfg:      cfg,
		opts:     opts,
		store:    opts.store,
		host:     cfg.Host,
		log:      cfg.Logger,
		now:      cfg.Now,
		interval: cfg.Interval,
		services: map[string]*serviceState{},
		bridges:  map[string]bridgeState{},
	}
	if r.host == nil {
		r.host = osHost{}
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	if r.now == nil {
		r.now = time.Now
	}
	if r.interval == 0 {
		r.interval = defaultInterval
	}
	if r.opts.loc == nil {
		r.opts.loc = time.Local
	}

	r.start(ctx)

	feeds := []*feed{r.accessoriesFeed(), r.statusFeed(), r.childBridgesFeed(), r.logFeed()}
	var wg sync.WaitGroup
	for _, f := range feeds {
		wg.Go(func() { r.runFeed(ctx, f) })
	}
	wg.Go(func() { r.tick(ctx) })
	wg.Wait()

	r.stopNotify()
	r.write(Record{Kind: KindEvent, Event: EventRecorderStop})
	return nil
}

// start writes the start event and the initial state: accessory values and
// a snapshot, the Homebridge status, and every child bridge.
func (r *recorder) start(ctx context.Context) {
	r.write(Record{Kind: KindEvent, Event: EventRecorderStart})

	// Child bridges first: the snapshot names the bridge of each accessory.
	var bridgeRecs []Record
	var bridgeChanges []Change
	if list, err := withTimeout(ctx, r.opts.opTimeout, r.cfg.Source.ChildBridges); err != nil {
		r.log.Warn("recorder: reading child bridges", "err", err)
	} else {
		bridgeRecs, bridgeChanges = r.applyBridges(list)
	}

	if list, err := withTimeout(ctx, r.opts.opTimeout, r.cfg.Source.Accessories); err != nil {
		r.log.Warn("recorder: reading accessories", "err", err)
	} else {
		r.commit(r.applyServices(list, true))
	}

	if st, err := withTimeout(ctx, r.opts.opTimeout, r.cfg.Source.HomebridgeStatus); err != nil {
		r.log.Warn("recorder: reading Homebridge status", "err", err)
	} else {
		r.commit(r.applyHBStatus(st))
	}

	r.commit(bridgeRecs, bridgeChanges)
}

// tick takes host samples every Interval, re-records every latest value
// hourly and prunes the store at the first sample after UTC midnight.
func (r *recorder) tick(ctx context.Context) {
	t := time.NewTicker(r.interval)
	defer t.Stop()
	lastHourly := r.now()
	lastDay := dayOf(lastHourly)
	r.sample(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := r.now()
		if day := dayOf(now); day != lastDay {
			lastDay = day
			if err := r.store.Prune(); err != nil {
				r.log.Warn("recorder: pruning history", "err", err)
			}
		}
		r.sample(ctx)
		if now.Sub(lastHourly) >= r.opts.hourly {
			lastHourly = now
			r.commit(r.rerecord(), nil)
		}
	}
}

func dayOf(t time.Time) string { return t.UTC().Format(time.DateOnly) }

// write stamps records without a time with now and appends them. Store
// errors are logged, never fatal.
func (r *recorder) write(recs ...Record) {
	if len(recs) == 0 {
		return
	}
	r.wmu.Lock()
	defer r.wmu.Unlock()
	now := r.now()
	for i := range recs {
		if recs[i].Time.IsZero() {
			recs[i].Time = now
		}
	}
	if err := r.store.Append(recs...); err != nil {
		r.log.Warn("recorder: writing history", "records", len(recs), "err", err)
	}
}

// commit writes records, then tells live resources about the changes.
func (r *recorder) commit(recs []Record, changes []Change) {
	r.write(recs...)
	if r.cfg.OnChange == nil {
		return
	}
	for _, c := range changes {
		r.cfg.OnChange(c)
	}
}

// notifyLog sends ChangeLog at most every logRate: at once when the last
// one is old enough, else once when the period ends.
func (r *recorder) notifyLog() {
	if r.cfg.OnChange == nil {
		return
	}
	r.nmu.Lock()
	if r.notifyStopped || r.logPending {
		r.nmu.Unlock()
		return
	}
	since := time.Since(r.lastLogNotify)
	if r.lastLogNotify.IsZero() || since >= r.opts.logRate {
		r.lastLogNotify = time.Now()
		r.nmu.Unlock()
		r.cfg.OnChange(Change{Kind: ChangeLog})
		return
	}
	r.logPending = true
	r.flushes.Add(1)
	r.logTimer = time.AfterFunc(r.opts.logRate-since, r.flushLog)
	r.nmu.Unlock()
}

func (r *recorder) flushLog() {
	defer r.flushes.Done()
	r.nmu.Lock()
	if r.notifyStopped {
		r.nmu.Unlock()
		return
	}
	r.logPending = false
	r.lastLogNotify = time.Now()
	r.nmu.Unlock()
	r.cfg.OnChange(Change{Kind: ChangeLog})
}

// stopNotify cancels a pending ChangeLog and waits for one in flight, so
// OnChange is never called after Run returns.
func (r *recorder) stopNotify() {
	r.nmu.Lock()
	r.notifyStopped = true
	if r.logTimer != nil && r.logTimer.Stop() {
		r.flushes.Done()
	}
	r.nmu.Unlock()
	r.flushes.Wait()
}

// withTimeout calls fn with a context bounded by d.
func withTimeout[T any](ctx context.Context, d time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return fn(ctx)
}
