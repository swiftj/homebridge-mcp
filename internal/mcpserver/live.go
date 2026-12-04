package mcpserver

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

// LiveHub tells subscribed clients when a resource changes
// (docs/services.md, Live resources). Each session has its own *mcp.Server,
// so the hub keeps every live one and forwards each change to all of them;
// the SDK delivers it only to sessions subscribed to the URI.
//
// Notify never blocks: it queues the URIs, merging repeats, and one worker
// goroutine sends the notifications, so a slow client cannot hold up the
// recorder.
type LiveHub struct {
	mu      sync.Mutex
	servers map[*mcp.Server]time.Time // registration time
	logger  *slog.Logger
	now     func() time.Time

	qmu     sync.Mutex
	pending []string // URIs to notify, in order, each once
	queued  map[string]bool
	wake    chan struct{}
}

// maxPendingURIs bounds the queue; beyond it new URIs are dropped (the
// accessories list URI covers any single accessory).
const maxPendingURIs = 1024

// NewLiveHub returns an empty hub and starts its worker, which runs for the
// life of the process. A nil logger discards errors.
func NewLiveHub(logger *slog.Logger) *LiveHub {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	h := &LiveHub{servers: map[*mcp.Server]time.Time{}, logger: logger, now: time.Now,
		queued: map[string]bool{}, wake: make(chan struct{}, 1)}
	go h.work()
	return h
}

// liveGrace is how long a registered server may have no session (it is
// being connected) before the hub forgets it.
const liveGrace = time.Minute

func (h *LiveHub) add(s *mcp.Server) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.servers[s] = h.now()
}

// active returns the servers worth notifying and forgets those whose
// sessions have all ended.
func (h *LiveHub) active() []*mcp.Server {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*mcp.Server, 0, len(h.servers))
	for s, added := range h.servers {
		sessions := 0
		for range s.Sessions() {
			sessions++
		}
		if sessions == 0 {
			if h.now().Sub(added) > liveGrace {
				delete(h.servers, s)
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// Notify forwards one recorder change: ChangeStatus to homebridge://status,
// ChangeAccessory to homebridge://accessories and the accessory's own URI,
// ChangeLog to homebridge://logs/recent.
func (h *LiveHub) Notify(c recorder.Change) {
	var uris []string
	switch c.Kind {
	case recorder.ChangeStatus:
		uris = []string{statusURI}
	case recorder.ChangeAccessory:
		uris = []string{accessoriesURI}
		if c.ID != "" {
			uris = append(uris, strings.Replace(accessoryTemplate, "{uniqueId}", c.ID, 1))
		}
	case recorder.ChangeLog:
		uris = []string{recentLogsURI}
	default:
		return
	}
	h.queue(uris...)
}

// NotifyAlerts tells subscribers of homebridge://alerts that alerts
// changed.
func (h *LiveHub) NotifyAlerts() { h.queue(alertsURI) }

// queue adds URIs to notify and wakes the worker.
func (h *LiveHub) queue(uris ...string) {
	h.qmu.Lock()
	for _, uri := range uris {
		if !h.queued[uri] && len(h.pending) < maxPendingURIs {
			h.queued[uri] = true
			h.pending = append(h.pending, uri)
		}
	}
	h.qmu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// notifyGap is the pause after each batch, so a resource is notified at
// most once per second; repeats in the meantime merge into the next batch.
const notifyGap = time.Second

// work sends the queued notifications.
func (h *LiveHub) work() {
	for range h.wake {
		h.qmu.Lock()
		uris := h.pending
		h.pending = nil
		clear(h.queued)
		h.qmu.Unlock()
		if len(uris) == 0 {
			continue
		}
		servers := h.active()
		for _, uri := range uris {
			for _, s := range servers {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				if err := s.ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: uri}); err != nil {
					h.logger.Debug("resource update notification failed", "uri", uri, "err", err)
				}
				cancel()
			}
		}
		time.Sleep(notifyGap)
	}
}

// subscriptionHandlers accept subscriptions to any resource this server
// serves; the SDK keeps track of who subscribed to what.
func subscriptionHandlers(o *mcp.ServerOptions) {
	o.SubscribeHandler = func(context.Context, *mcp.SubscribeRequest) error { return nil }
	o.UnsubscribeHandler = func(context.Context, *mcp.UnsubscribeRequest) error { return nil }
}
