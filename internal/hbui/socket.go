package hbui

import (
	"context"
	"errors"
	"fmt"

	"github.com/swiftj/homebridge-mcp/internal/socketio"
)

// DialSocket connects to a socket.io namespace of the Homebridge UI
// ("/accessories", "/status", "/child-bridges", "/log"), authenticated
// with a token from the client's token source in the handshake. The
// Homebridge UI reads the token only at connect time, so a connection
// outlives the token: the server checks it again per message and closes the
// socket when it is no longer valid, and the caller dials again.
func (c *Client) DialSocket(ctx context.Context, namespace string) (*socketio.Conn, error) {
	tok, err := c.token(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := socketio.Dial(ctx, socketio.Config{
		URL:       c.base,
		Namespace: namespace,
		Auth:      map[string]any{"token": tok},
		// The shared client has no overall timeout (REST calls bound each
		// request with a context), so long-polls may wait as the server
		// needs.
		HTTPClient: c.hc,
	})
	if err != nil {
		// Keep a refusal's type for errors.As; its message is scrubbed too.
		if ce, ok := errors.AsType[*socketio.ConnectError](err); ok {
			scrubbed := *ce
			scrubbed.Message = c.scrub(ce.Message)
			return nil, fmt.Errorf("hbui: socket %s: %w", namespace, &scrubbed)
		}
		return nil, fmt.Errorf("hbui: socket %s: %s", namespace, c.scrub(err.Error()))
	}
	return conn, nil
}
