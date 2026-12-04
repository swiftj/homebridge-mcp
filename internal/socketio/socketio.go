// Package socketio is the small part of a socket.io 4 client the server
// needs to talk to the Homebridge UI: Engine.IO v4 over HTTP long-polling
// only (no WebSocket upgrade), one namespace per connection, the handshake
// auth payload, events with and without acknowledgements, and ping/pong.
// Standard library only.
//
// Protocol summary (Engine.IO v4, socket.io v5 packets):
//
//   - Open: GET <base><path>/?EIO=4&transport=polling. The answer is an
//     Engine.IO open packet "0{...}" with sid, pingInterval, pingTimeout and
//     maxPayload. Every later request adds &sid=<sid>.
//   - Payloads hold one or more Engine.IO packets separated by "\x1e".
//     Engine.IO types: 0 open, 1 close, 2 ping, 3 pong, 4 message, 6 noop.
//     The server pings ("2"); the client answers "3" with a POST.
//   - socket.io packets travel inside Engine.IO messages ("4" + packet):
//     0 CONNECT, 1 DISCONNECT, 2 EVENT, 3 ACK, 4 CONNECT_ERROR. The
//     namespace follows the type as "/ns," when it is not "/"; an ack id
//     follows as digits; then the JSON payload. Examples:
//     "40/accessories,{\"token\":\"…\"}" (connect with auth),
//     "40/accessories,{\"sid\":\"…\"}" (connected),
//     "42/accessories,5[\"get-accessories\"]" (event with ack id 5),
//     "43/accessories,5[{…}]" (ack), "44/accessories,{\"message\":\"…\"}".
//   - Binary packets (types 5 and 6, and Engine.IO "b" packets) are not
//     supported: a connection that receives one fails.
//   - An EVENT from the server that carries an ack id is delivered like any
//     other; the client sends no ACK for it. Packets for other namespaces
//     are ignored.
//   - Outgoing packets are posted by one goroutine, one POST at a time,
//     several packets per payload when they queue up.
//
// A Conn does not reconnect. When it ends (the server closes it, a request
// fails, or pings stop for longer than pingInterval+pingTimeout), Done is
// closed and Err says why; the caller dials again.
package socketio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Config says where and how to connect.
type Config struct {
	// URL is the server's base URL, such as "http://127.0.0.1:8581". Path
	// is appended to it; default "/socket.io".
	URL  string
	Path string
	// Namespace to connect to, such as "/accessories" or "/status"; "" or
	// "/" is the main namespace. A missing leading slash is added.
	Namespace string
	// Auth is sent as the CONNECT payload (the Homebridge UI reads
	// {"token": "<jwt>"}). Nil sends none.
	Auth map[string]any
	// Header is added to every HTTP request.
	Header http.Header
	// HTTPClient sends the requests; nil means http.DefaultClient. Each
	// long-poll waits up to pingInterval+pingTimeout, so the client's own
	// Timeout must be longer than that or zero.
	HTTPClient *http.Client
	// MaxPayload bounds one HTTP response body; default 1 MiB (the server's
	// maxPayload when it announces a smaller one is not a limit on what we
	// read). A larger body fails the connection.
	MaxPayload int64
	// EventBuffer is the size of the Events channel; default 256. When it is
	// full, events are dropped (counted in Dropped), never blocking the
	// reader, so pings are always answered.
	EventBuffer int
}

// Event is one EVENT packet from the server.
type Event struct {
	Name string
	Args []json.RawMessage
}

// ConnectError is returned by Dial when the server refuses the namespace
// connection (CONNECT_ERROR), with the server's message.
type ConnectError struct {
	Message string
	Data    json.RawMessage
}

func (e *ConnectError) Error() string { return "socket.io connect refused: " + e.Message }

// ErrClosed is Err after Close.
var ErrClosed = errors.New("socketio: connection closed")

// Conn is one Engine.IO session connected to one namespace. Its methods
// are safe for concurrent use.
type Conn struct {
	impl *conn
}

// conn holds the implementation's state.
type conn struct {
	client  *http.Client
	baseURL string // up to and including the path's trailing slash
	header  http.Header
	ns      string // normalized namespace, "/" for the main one
	nsPart  string // "" for "/", else ns + ","
	sid     string
	secrets []string // never to appear in errors
	maxBody int64
	// serverMax is the server's announced maxPayload: the most one POST
	// should carry.
	serverMax    int
	pingInterval time.Duration
	pingTimeout  time.Duration

	ctx    context.Context // ends with the connection; cancels requests
	cancel context.CancelFunc
	wg     sync.WaitGroup

	events    chan Event
	connected chan error // first CONNECT (nil) or CONNECT_ERROR, from the reader
	dropped   atomic.Int64

	done      chan struct{}
	mu        sync.Mutex // err, acks, nextAck
	err       error
	acks      map[int]chan []json.RawMessage
	nextAck   int
	closing   atomic.Bool
	closeOnce sync.Once

	qmu   sync.Mutex // queue
	queue []outPacket
	wake  chan struct{}
}

// closeFlushTimeout bounds how long Close waits for its DISCONNECT and
// close packets to be posted.
var closeFlushTimeout = 2 * time.Second

// Dial opens an Engine.IO session, connects to cfg.Namespace and waits for
// the server's CONNECT (or CONNECT_ERROR, returned as *ConnectError).
// ctx bounds only the dial; the connection lives until Close or failure.
func Dial(ctx context.Context, cfg Config) (*Conn, error) {
	var auth []byte
	if cfg.Auth != nil {
		var err error
		if auth, err = json.Marshal(cfg.Auth); err != nil {
			return nil, fmt.Errorf("socketio: encode auth: %w", err)
		}
	}
	c, rest, err := open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	connect := "40" + c.nsPart + string(auth)
	// The connection outlives ctx, which bounds only the dial.
	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c.ctx, c.cancel = connCtx, cancel
	c.wg.Add(2)
	go c.readLoop(connCtx, rest)
	go c.writeLoop(connCtx)
	c.enqueue(connect, nil)

	select {
	case err := <-c.connected:
		if err != nil {
			c.shutdown(false)
			return nil, err
		}
		return &Conn{impl: c}, nil
	case <-c.done:
		err := c.Err()
		c.shutdown(false)
		return nil, err
	case <-ctx.Done():
		c.shutdown(false)
		return nil, fmt.Errorf("socketio: connect to %s: %w", c.ns, ctx.Err())
	}
}

// Emit sends an EVENT without an ack id. It returns once the packet has
// been posted, or with ctx's error, or with Err if the connection ends
// first.
func (c *Conn) Emit(ctx context.Context, event string, args ...any) error {
	pkt, err := eventPacket(c.impl.nsPart, -1, event, args)
	if err != nil {
		return err
	}
	return c.impl.send(ctx, pkt)
}

// EmitAck sends an EVENT with an ack id and waits for the server's ACK, or
// for ctx, or for the connection to end. It returns the ACK's arguments.
func (c *Conn) EmitAck(ctx context.Context, event string, args ...any) ([]json.RawMessage, error) {
	k := c.impl
	k.mu.Lock()
	if k.err != nil {
		err := k.err
		k.mu.Unlock()
		return nil, err
	}
	id := k.nextAck
	k.nextAck++
	ch := make(chan []json.RawMessage, 1)
	k.acks[id] = ch
	k.mu.Unlock()
	forget := func() {
		k.mu.Lock()
		delete(k.acks, id)
		k.mu.Unlock()
	}

	pkt, err := eventPacket(k.nsPart, id, event, args)
	if err != nil {
		forget()
		return nil, err
	}
	k.enqueue(pkt, nil)
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	case <-k.done:
		select {
		case res := <-ch: // the ACK arrived just before the end
			return res, nil
		default:
		}
		forget()
		return nil, k.Err()
	}
}

// Events delivers the server's events in order. It is closed when the
// connection ends.
func (c *Conn) Events() <-chan Event { return c.impl.events }

// Done is closed when the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.impl.done }

// Err says why the connection ended; nil while it is open. After Close it
// is ErrClosed, unless the connection had already ended for another
// reason, which is kept.
func (c *Conn) Err() error { return c.impl.Err() }

// Dropped is how many events were dropped because Events was full.
func (c *Conn) Dropped() int64 { return c.impl.dropped.Load() }

// Close sends DISCONNECT and the Engine.IO close packet (best effort) and
// ends the connection. It is safe to call more than once. It returns after
// the connection's goroutines have ended, and always returns nil.
func (c *Conn) Close() error {
	c.impl.shutdown(true)
	return nil
}
