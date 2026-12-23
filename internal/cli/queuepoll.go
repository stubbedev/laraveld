package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/queue"
)

// pacing is how often an idle group reads its backlog: on its own poll
// interval, or stretched to queue.WakeIdlePoll while a wake source announces
// pushes.
type pacing int

const (
	pollOnInterval pacing = iota
	pollStretched
)

type groupRun struct {
	group    queue.Group
	part     string
	scaler   *queue.Scaler
	readings chan queue.Reading
	drains   chan struct{}
	idle     atomic.Bool
	polled   time.Time
	nextDue  time.Time
}

func (r *groupRun) emitTo(out *queueOutput, idled chan<- struct{}) func(queue.Event) {
	return func(event queue.Event) {
		out.event(r.part, event)

		if event.Status == nil {
			return
		}

		idle := event.Idle()
		if r.idle.Swap(idle) == idle {
			return
		}

		select {
		case idled <- struct{}{}:
		default:
		}
	}
}

func (r *groupRun) interval(pace pacing) time.Duration {
	if pace == pollStretched && r.idle.Load() {
		return max(queue.WakeIdlePoll, r.group.Poll())
	}

	return r.group.Poll()
}

func (r *groupRun) due(pace pacing) time.Time {
	next := r.polled.Add(r.interval(pace))
	if !r.nextDue.IsZero() && r.nextDue.Before(next) {
		return r.nextDue
	}

	return next
}

func (r *groupRun) polledAt(now time.Time, pace pacing, depths []queue.Depth) {
	beat := r.polled.Add(r.interval(pace))
	r.nextDue = earliestDue(depths, now)
	r.polled = now

	if !now.Before(beat) && now.Sub(beat) < r.interval(pace) {
		r.polled = beat
	}
}

func (r *groupRun) owns(queues []string) bool {
	return slices.ContainsFunc(r.group.Queues(), func(name string) bool { return slices.Contains(queues, name) })
}

func earliestDue(depths []queue.Depth, now time.Time) time.Time {
	var due time.Time

	for _, depth := range depths {
		if depth.NextDue.After(now) && (due.IsZero() || depth.NextDue.Before(due)) {
			due = depth.NextDue
		}
	}

	return due
}

type pollFeeds struct {
	wakes <-chan []string
	ended <-chan error
}

type poller struct {
	probe    queue.Probe
	runs     []*groupRun
	timeout  time.Duration
	out      *queueOutput
	clock    clock.Clock
	idled    <-chan struct{}
	probeErr repeatedError
	wakeErr  repeatedError
}

func newPoller(
	probe queue.Probe,
	runs []*groupRun,
	out *queueOutput,
	clk clock.Clock,
	idled <-chan struct{},
) *poller {
	shortest := slices.MinFunc(runs, func(a, b *groupRun) int { return cmp.Compare(a.group.Poll(), b.group.Poll()) })

	return &poller{
		probe:    probe,
		runs:     runs,
		timeout:  shortest.group.Poll(),
		out:      out,
		clock:    clk,
		idled:    idled,
		probeErr: repeatedError{last: ""},
		wakeErr:  repeatedError{last: ""},
	}
}

func (p *poller) run(ctx context.Context, feeds pollFeeds) {
	for ctx.Err() == nil {
		fired, stop := p.clock.Timer(p.earliest(feeds.pacing()).Sub(p.clock.Now()))

		feeds = p.step(ctx, fired, feeds)

		stop()
	}
}

func (f pollFeeds) pacing() pacing {
	if f.wakes != nil {
		return pollStretched
	}

	return pollOnInterval
}

func (p *poller) step(ctx context.Context, fired <-chan time.Time, feeds pollFeeds) pollFeeds {
	pace := feeds.pacing()

	select {
	case <-ctx.Done():
	case <-fired:
		now := p.clock.Now()
		p.poll(ctx, p.selectRuns(func(run *groupRun) bool { return !run.due(pace).After(now) }), pace)
	case queues := <-feeds.wakes:
		p.out.forget(&p.wakeErr)
		p.poll(ctx, p.selectRuns(func(run *groupRun) bool { return run.owns(queues) }), pace)
	case err := <-feeds.ended:
		return p.wakeEnded(feeds, err)
	case <-p.idled:
	}

	return feeds
}

func (p *poller) wakeLost(err error) {
	p.out.reportChanged(&p.wakeErr, fmt.Errorf("%s: %w", wakeLost, err))
}

func (p *poller) wakeEnded(feeds pollFeeds, err error) pollFeeds {
	if err != nil {
		p.out.wakeUnavailable(err)
	}

	feeds.wakes, feeds.ended = nil, nil

	return feeds
}

func (p *poller) earliest(pace pacing) time.Time {
	return slices.MinFunc(p.runs, func(a, b *groupRun) int {
		return a.due(pace).Compare(b.due(pace))
	}).due(pace)
}

func (p *poller) selectRuns(keep func(*groupRun) bool) []*groupRun {
	return slices.DeleteFunc(slices.Clone(p.runs), func(run *groupRun) bool { return !keep(run) })
}

func (p *poller) poll(ctx context.Context, runs []*groupRun, pace pacing) {
	if len(runs) == 0 {
		return
	}

	groups := make([]queue.Group, len(runs))
	for i, run := range runs {
		groups[i] = run.group
	}

	names := queue.QueuesOf(groups)
	now := p.clock.Now()
	probeCtx, cancel := context.WithTimeout(ctx, p.timeout)
	depths, err := p.probe.Depths(probeCtx, names, now)

	cancel()

	if ctx.Err() != nil {
		return
	}

	if err != nil {
		p.out.reportChanged(&p.probeErr, err)
	} else {
		p.out.forget(&p.probeErr)
	}

	byQueue := make(map[string]queue.Depth, len(depths))
	for _, depth := range depths {
		byQueue[depth.Queue] = depth
	}

	for _, run := range runs {
		reading := queue.Reading{Depths: nil, Err: err}
		if err == nil {
			reading.Depths = depthsOf(run.group.Queues(), byQueue)
		}

		run.polledAt(now, pace, reading.Depths)

		select {
		case run.readings <- reading:
		case <-ctx.Done():
			return
		}
	}
}

func depthsOf(names []string, byQueue map[string]queue.Depth) []queue.Depth {
	depths := make([]queue.Depth, len(names))
	for i, name := range names {
		depths[i] = byQueue[name]
	}

	return depths
}
