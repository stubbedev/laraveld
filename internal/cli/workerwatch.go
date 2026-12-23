package cli

import (
	"context"
	"sync"

	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/watch"
)

// changeSource starts watching files until ctx ends and returns their changes
// once no later one can be missed.
type changeSource func(ctx context.Context) (<-chan watch.Batch, error)

// startWorker starts a queue worker with argv.
type startWorker func(argv []string) (queue.Process, error)

// workerWatch watches source only while a worker runs: a worker reads the code
// as it starts, so no change before that matters to it.
type workerWatch struct {
	source  changeSource
	changes chan watch.Batch

	mu      sync.Mutex
	workers int
	end     context.CancelFunc
}

func newWorkerWatch(source changeSource) *workerWatch {
	return &workerWatch{
		source: source, changes: make(chan watch.Batch), mu: sync.Mutex{}, workers: 0, end: func() {},
	}
}

// watched is start with the watch running from before the worker starts until
// it exits or ctx ends.
func (w *workerWatch) watched(ctx context.Context, start startWorker) startWorker {
	return func(argv []string) (queue.Process, error) {
		err := w.join(ctx)
		if err != nil {
			return nil, err
		}

		worker, err := start(argv)
		if err != nil {
			w.leave()

			return nil, err
		}

		go func() {
			<-worker.Done()
			w.leave()
		}()

		return worker, nil
	}
}

func (w *workerWatch) join(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.workers > 0 {
		w.workers++

		return nil
	}

	ctx, end := context.WithCancel(ctx)

	changes, err := w.source(ctx)
	if err != nil && ctx.Err() == nil {
		end()

		return err
	}

	w.workers, w.end = 1, end

	if err == nil {
		go w.forward(ctx, changes)
	}

	return nil
}

func (w *workerWatch) leave() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.workers--
	if w.workers == 0 {
		w.end()
	}
}

func (w *workerWatch) forward(ctx context.Context, changes <-chan watch.Batch) {
	for {
		select {
		case <-ctx.Done():
			return
		case batch, ok := <-changes:
			if !ok {
				return
			}

			select {
			case <-ctx.Done():
				return
			case w.changes <- batch:
			}
		}
	}
}
