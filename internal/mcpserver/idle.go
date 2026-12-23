package mcpserver

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/mcptool"
)

// idleAfter is how long after the last tool call the server counts as idle.
const idleAfter = 5 * time.Second

// idleWatch runs release each time the tools it reports went unused for
// idleAfter. A server waits for its client most of the time, and the runtime
// alone keeps the memory of the largest call for minutes.
type idleWatch struct {
	clock   clock.Clock
	release func()
	called  chan struct{}
}

func newIdleWatch(source clock.Clock, release func()) idleWatch {
	return idleWatch{clock: source, release: release, called: make(chan struct{}, 1)}
}

// report is tool, telling w after each call.
func (w idleWatch) report(tool mcptool.Tool) mcptool.Tool {
	call := tool.Call

	tool.Call = func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		defer func() {
			select {
			case w.called <- struct{}{}:
			default:
			}
		}()

		return call(ctx, req)
	}

	return tool
}

// run watches until ctx is done.
func (w idleWatch) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.called:
		}

		if !w.awaitIdle(ctx) {
			return
		}

		w.release()
	}
}

// awaitIdle waits until no call was reported for idleAfter; false once ctx is
// done.
func (w idleWatch) awaitIdle(ctx context.Context) bool {
	for {
		idle, stop := w.clock.Timer(idleAfter)

		select {
		case <-ctx.Done():
			stop()

			return false
		case <-w.called:
			stop()
		case <-idle:
			return true
		}
	}
}
