package mcpserver

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/swiftj/homebridge-mcp/internal/auth"
	"github.com/swiftj/homebridge-mcp/internal/recorder"
)

func TestLiveSubscriptions(t *testing.T) {
	ctx := context.Background()
	hub := NewLiveHub(nil)
	opts := Options{Principal: auth.Principal{Name: "t", Scope: auth.ScopeRead}, Live: hub}
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := New("test", &fakeHomebridge{}, opts).Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	got := make(chan string, 16)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) { got <- req.Params.URI },
	}).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if cs.InitializeResult().Capabilities.Resources == nil || !cs.InitializeResult().Capabilities.Resources.Subscribe {
		t.Fatalf("resources capability = %+v", cs.InitializeResult().Capabilities.Resources)
	}
	for _, uri := range []string{statusURI, "homebridge://accessory/abc"} {
		if err := cs.Subscribe(ctx, &mcp.SubscribeParams{URI: uri}); err != nil {
			t.Fatal(err)
		}
	}

	// Under the current protocol Subscribe returns before the server has
	// registered the listen stream, so notify until both arrive.
	want := map[string]bool{"homebridge://accessory/abc": true, statusURI: true}
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for len(want) > 0 {
		select {
		case uri := <-got:
			if uri != "homebridge://accessory/abc" && uri != statusURI {
				t.Fatalf("unexpected notification %s", uri)
			}
			delete(want, uri)
		case <-tick.C:
			hub.Notify(recorder.Change{Kind: recorder.ChangeLog})                  // not subscribed
			hub.Notify(recorder.Change{Kind: recorder.ChangeAccessory, ID: "abc"}) // list URI not subscribed
			hub.Notify(recorder.Change{Kind: recorder.ChangeStatus})
		case <-deadline:
			t.Fatalf("missing notifications %v", want)
		}
	}
}
