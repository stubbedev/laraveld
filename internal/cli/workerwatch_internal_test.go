package cli

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/testwait"
	"github.com/stubbedev/laraveld/internal/watch"
)

// fakeWorker is a worker that runs until exit is closed.
type fakeWorker struct{ exit chan struct{} }

func (fakeWorker) PID() int                                  { return 1 }
func (w fakeWorker) Done() <-chan struct{}                   { return w.exit }
func (fakeWorker) ExitCode() int                             { return 0 }
func (fakeWorker) Err() error                                { return nil }
func (fakeWorker) Signal(syscall.Signal) error               { return nil }
func (fakeWorker) Stop(context.Context, time.Duration) error { return nil }

func TestWorkerWatchWatchesOnlyWhileWorkersRun(t *testing.T) {
	t.Parallel()

	var watches []context.Context

	changes := make(chan watch.Batch, 1)
	watching := newWorkerWatch(func(ctx context.Context) (<-chan watch.Batch, error) {
		watches = append(watches, ctx)

		return changes, nil
	})

	start := func() fakeWorker {
		t.Helper()

		worker := fakeWorker{exit: make(chan struct{})}

		_, err := watching.watched(t.Context(), func([]string) (queue.Process, error) {
			if len(watches) == 0 || watches[len(watches)-1].Err() != nil {
				t.Error("a worker starts before the watch does")
			}

			return worker, nil
		})(nil)
		if err != nil {
			t.Fatal(err)
		}

		return worker
	}

	first, second := start(), start()
	close(first.exit)

	changes <- watch.Batch{Paths: nil, Err: nil}

	<-watching.changes

	if len(watches) != 1 || watches[0].Err() != nil {
		t.Fatalf("%d watches, the first %v; want one running for both workers", len(watches), watches[0].Err())
	}

	close(second.exit)
	testwait.Untilf(t, func() bool { return watches[0].Err() != nil }, "the watch to end with the last worker")

	close(start().exit)

	if len(watches) != 2 {
		t.Errorf("%d watches, want a second for the worker after the pause", len(watches))
	}
}

func TestWorkerWatchEndsWithAWorkerThatCannotStart(t *testing.T) {
	t.Parallel()

	var ended <-chan struct{}

	watching := newWorkerWatch(func(ctx context.Context) (<-chan watch.Batch, error) {
		ended = ctx.Done()

		return make(chan watch.Batch), nil
	})

	_, err := watching.watched(t.Context(), func([]string) (queue.Process, error) { return nil, errTestStart })(nil)
	if !errors.Is(err, errTestStart) {
		t.Errorf("start = %v, want the start's error", err)
	}

	testwait.Closed(t, ended)
}

var errTestStart = errors.New("no such command")
