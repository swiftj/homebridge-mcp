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
type LiveHub struct {
	mu      sync.Mutex
	servers map[*mcp.Server]time.Time // registration time
	logger  *slog.Logger
	now     func() time.Time
}

// NewLiveHub returns an empty hub. A nil logger discards errors.
func NewLiveHub(logger *slog.Logger) *LiveHub {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &LiveHub{servers: map[*mcp.Server]time.Time{}, logger: logger, now: time.Now}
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range h.active() {
		for _, uri := range uris {
			if err := s.ResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: uri}); err != nil {
				h.logger.Debug("resource update notification failed", "uri", uri, "err", err)
			}
		}
	}
}

// subscriptionHandlers accept subscriptions to any resource this server
// serves; the SDK keeps track of who subscribed to what.
func subscriptionHandlers(o *mcp.ServerOptions) {
	o.SubscribeHandler = func(context.Context, *mcp.SubscribeRequest) error { return nil }
	o.UnsubscribeHandler = func(context.Context, *mcp.UnsubscribeRequest) error { return nil }
}
