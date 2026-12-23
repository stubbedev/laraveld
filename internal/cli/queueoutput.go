package cli

import (
	"cmp"
	"strings"
	"sync"

	"github.com/stubbedev/laraveld/internal/queue"
)

type groupEvent struct {
	queue.Event

	Name string `json:"name"`
}

type repeatedError struct {
	last string
}

func (r *repeatedError) changed(err error) bool {
	text := err.Error()
	if text == r.last {
		return false
	}

	r.last = text

	return true
}

func (r *repeatedError) reset() { r.last = "" }

type queueOutput struct {
	mu      sync.Mutex
	outputs partOutputs
	status  Output
	err     error
}

func newQueueOutput(outputs partOutputs, status Output) *queueOutput {
	return &queueOutput{mu: sync.Mutex{}, outputs: outputs, status: status, err: nil}
}

func (o *queueOutput) event(part string, event queue.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.err = cmp.Or(o.err, o.outputs(part).Event(groupEvent{Event: event, Name: part}))
}

func (o *queueOutput) wakeReleased(msg string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.status.Statusf("%s: %s", queueName, msg)
}

func (o *queueOutput) wakeUnavailable(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.statusLine(err)
}

func (o *queueOutput) reportChanged(repeated *repeatedError, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if repeated.changed(err) {
		o.statusLine(err)
	}
}

func (o *queueOutput) forget(repeated *repeatedError) {
	o.mu.Lock()
	defer o.mu.Unlock()

	repeated.reset()
}

func (o *queueOutput) statusLine(err error) {
	o.status.Statusf("%s: %v", queueName, err)
}

// announce says, once, how every connection without a probe runs its
// workers, and which settings of its groups have no effect there.
func (o *queueOutput) announce(conns []connectionPlan) {
	o.mu.Lock()
	defer o.mu.Unlock()

	for _, conn := range conns {
		if _, probed := conn.workers.Connection.Probed(); probed {
			continue
		}

		o.status.Statusf("%s: %s", queueName, conn.workers.Connection.Route().Note())

		for _, group := range conn.groups {
			if ignored := group.Ignored(); len(ignored) > 0 {
				o.status.Statusf("%s: group %s sets %s, which have no effect with fixed workers",
					queueName, group.Name(), strings.Join(ignored, ", "))
			}
		}
	}
}
