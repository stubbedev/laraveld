package laravel

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// inParallel calls visit with each index below count, on as many goroutines as
// there are processors, and returns once all calls have.
func inParallel(count int, visit func(index int)) {
	var (
		next    atomic.Int64
		workers sync.WaitGroup
	)

	for range min(runtime.GOMAXPROCS(0), count) {
		workers.Go(func() {
			for index := int(next.Add(1)) - 1; index < count; index = int(next.Add(1)) - 1 {
				visit(index)
			}
		})
	}

	workers.Wait()
}
