package recorder

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/socketio"
)

// feed is one socket.io namespace the recorder follows, and the REST poll
// that replaces it while the socket is down. Its functions are called only
// from the feed's own goroutine.
type feed struct {
	// name is Data "feed" of EventFeed.
	name      string
	namespace string
	// reset is called before each new connection.
	reset func()
	// subscribe emits the subscription on a new connection.
	subscribe func(ctx context.Context, s Socket) error
	// handle processes one pushed event.
	handle func(ctx context.Context, s Socket, ev socketio.Event)
	// awaitData names the event that proves the feed works; until it
	// arrives (within runOptions.silence) the connection does not count as
	// push. "" means the feed counts as push once subscribed.
	awaitData string
	// poll reads the same data over REST.
	poll func(ctx context.Context) error
}

// feedState is a feed's mode and polling bookkeeping.
type feedState struct {
	mode     string    // "", "push" or "poll"
	lastPoll time.Time // real time; zero means a poll is due
	lastErr  string    // last poll error, to log repeats quietly
}

// errSilent ends a connection whose feed sent nothing in time.
var errSilent = errors.New("no data within the wait after connecting (Homebridge may not be in insecure mode)")

// runFeed follows f until ctx ends: connect, process pushed events, and
// on failure poll at Interval while waiting to reconnect with backoff.
func (r *recorder) runFeed(ctx context.Context, f *feed) {
	st := &feedState{}
	if r.cfg.Dial == nil {
		r.setMode(f, st, "poll", "no socket dialer configured")
		r.pollFor(ctx, f, st, -1)
		return
	}
	backoff := r.opts.backoffMin
	for ctx.Err() == nil {
		established, err := r.connectOnce(ctx, f, st)
		if ctx.Err() != nil {
			return
		}
		switch {
		case established:
			backoff = r.opts.backoffMin
		case errors.Is(err, errSilent):
			backoff = r.opts.backoffMax
		}
		r.setMode(f, st, "poll", reason(err))
		if !r.pollFor(ctx, f, st, backoff) {
			return
		}
		backoff = min(backoff*2, r.opts.backoffMax)
	}
}

// connectOnce dials f's namespace and processes its events until the
// connection ends. established reports that the feed reached push mode.
func (r *recorder) connectOnce(ctx context.Context, f *feed, st *feedState) (established bool, err error) {
	dctx, cancel := context.WithTimeout(ctx, r.opts.opTimeout)
	s, err := r.cfg.Dial(dctx, f.namespace)
	cancel()
	if err != nil {
		return false, fmt.Errorf("connecting: %w", err)
	}
	defer func() {
		if cerr := s.Close(); cerr != nil && !errors.Is(cerr, socketio.ErrClosed) {
			r.log.Debug("recorder: closing socket", "feed", f.name, "err", cerr)
		}
	}()
	if f.reset != nil {
		f.reset()
	}
	sctx, cancel := context.WithTimeout(ctx, r.opts.opTimeout)
	err = f.subscribe(sctx, s)
	cancel()
	if err != nil {
		return false, fmt.Errorf("subscribing: %w", err)
	}

	var silence <-chan time.Time
	if f.awaitData == "" {
		established = true
		r.pushMode(f, st)
	} else {
		t := time.NewTimer(r.opts.silence)
		defer t.Stop()
		silence = t.C
	}
	handle := func(ev socketio.Event) {
		if !established && ev.Name == f.awaitData {
			established = true
			silence = nil
			r.pushMode(f, st)
		}
		f.handle(ctx, s, ev)
	}
	events := s.Events()
	for {
		select {
		case <-ctx.Done():
			return established, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				return established, ended(s)
			}
			handle(ev)
		case <-s.Done():
			// Deliver what was received before the end.
			for {
				select {
				case ev, ok := <-events:
					if !ok {
						return established, ended(s)
					}
					handle(ev)
				default:
					return established, ended(s)
				}
			}
		case <-silence:
			return false, errSilent
		}
	}
}

// ended is why a socket ended.
func ended(s Socket) error {
	if err := s.Err(); err != nil {
		return fmt.Errorf("connection lost: %w", err)
	}
	return errors.New("connection closed")
}

func (r *recorder) pushMode(f *feed, st *feedState) {
	r.setMode(f, st, "push", "connected")
	// A later fallback polls at once, to catch what the gap missed.
	st.lastPoll = time.Time{}
}

// setMode records EventFeed when f's mode changes.
func (r *recorder) setMode(f *feed, st *feedState, mode, why string) {
	if st.mode == mode {
		return
	}
	st.mode = mode
	r.log.Info("recorder: feed mode", "feed", f.name, "mode", mode, "reason", why)
	r.write(Record{Kind: KindEvent, Event: EventFeed, Data: map[string]any{
		"feed": f.name, "mode": mode, "reason": why,
	}})
}

// pollFor polls f at Interval for d (forever when d < 0). It reports false
// when ctx ended.
func (r *recorder) pollFor(ctx context.Context, f *feed, st *feedState, d time.Duration) bool {
	var deadline time.Time
	if d >= 0 {
		deadline = time.Now().Add(d)
	}
	for {
		if st.lastPoll.IsZero() || time.Since(st.lastPoll) >= r.interval {
			r.pollOnce(ctx, f, st)
			st.lastPoll = time.Now()
		}
		wait := r.interval - time.Since(st.lastPoll)
		if !deadline.IsZero() {
			left := time.Until(deadline)
			if left <= 0 {
				return ctx.Err() == nil
			}
			wait = min(wait, left)
		}
		t := time.NewTimer(max(wait, 0))
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

func (r *recorder) pollOnce(ctx context.Context, f *feed, st *feedState) {
	pctx, cancel := context.WithTimeout(ctx, r.opts.opTimeout)
	start := time.Now()
	err := f.poll(pctx)
	took := time.Since(start)
	cancel()
	if r.cfg.OnPoll != nil && ctx.Err() == nil {
		r.cfg.OnPoll(f.name, took, err)
	}
	if err == nil || ctx.Err() != nil {
		st.lastErr = ""
		return
	}
	msg := err.Error()
	if msg != st.lastErr {
		r.log.Warn("recorder: polling", "feed", f.name, "err", err)
	} else {
		r.log.Debug("recorder: polling", "feed", f.name, "err", err)
	}
	st.lastErr = msg
}

// reason is Data "reason" of EventFeed: the error, masked and bounded.
func reason(err error) string {
	if err == nil {
		return "connection closed"
	}
	return cut(hblog.MaskSecrets(err.Error()), 300)
}
