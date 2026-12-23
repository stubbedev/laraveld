package mcpserver

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/clock/clocktest"
	"github.com/stubbedev/laraveld/internal/mcptool"
)

func TestIdleWatchReleasesOnceTheCallsStop(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	released := make(chan struct{})
	fake := clocktest.New(time.Unix(0, 0))
	watch := newIdleWatch(fake, func() { released <- struct{}{} })
	tool := watch.report(mcptool.Tool{
		Definition: nil,
		Call: func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return new(mcp.CallToolResult), nil
		},
	})
	ended := make(chan struct{})

	go func() {
		defer close(ended)

		watch.run(ctx)
	}()

	call := func() {
		_, err := tool.Call(ctx, nil)
		if err != nil {
			t.Error(err)
		}
	}

	call()
	fake.Next(t, idleAfter)
	call()

	// The second call starts the wait over: its timer is the one that counts.
	timer := fake.Next(t, idleAfter)

	select {
	case <-released:
		t.Fatal("released while calls still come in")
	default:
	}

	timer.Fire()
	<-released

	fake.NoNext(t)
	cancel()
	<-ended
}
