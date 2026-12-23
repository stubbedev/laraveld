package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/watch"
)

// drainTarget is the drain requests of the part called name.
type drainTarget struct {
	name   string
	drains chan<- struct{}
}

// queueUnit is the groups of one connection: their drain targets, and what
// runs them until ctx ends, calling fail when a group cannot go on.
type queueUnit struct {
	targets []drainTarget
	run     func(ctx context.Context, fail context.CancelFunc) error
}

// workerStarter is what starts the workers of a group, each as spec says and
// writing to output.
type workerStarter func(spec procgroup.Spec, output Output) startWorker

func (p queuePlan) run(ctx context.Context, outputs partOutputs, feed stack.Feed) error {
	first := p.conns[0]
	out := newQueueOutput(outputs, outputs(first.partName(first.groups[0])))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	watching := newWorkerWatch(p.watch)
	start := func(spec procgroup.Spec, output Output) startWorker {
		return watching.watched(ctx, p.starter(spec, output))
	}

	units, err := p.units(ctx, out, start)
	if err != nil {
		return err
	}

	out.announce(p.conns)

	var (
		running sync.WaitGroup
		targets []drainTarget
	)

	errs := make([]error, len(units))

	for slot, unit := range units {
		targets = append(targets, unit.targets...)

		running.Go(func() { errs[slot] = unit.run(ctx, cancel) })
	}

	dispatchErr := dispatch(ctx, feed.Restarts, watching.changes, targets)

	cancel()
	running.Wait()

	stopErrs := make([]error, len(targets))
	for i, target := range targets {
		stopErrs[i] = outputs(target.name).Event(partEvent(p.clock, supervise.Stopped, target.name))
	}

	return errors.Join(dispatchErr, errors.Join(errs...), out.err, errors.Join(stopErrs...))
}

// units is one unit per connection: autoscaled on the probe of a probed
// connection, fixed otherwise. It opens every probe first, so a connection
// that cannot be read starts no worker anywhere.
func (p queuePlan) units(ctx context.Context, out *queueOutput, start workerStarter) ([]queueUnit, error) {
	units := make([]queueUnit, 0, len(p.conns))
	probes := make([]queue.Probe, 0, len(p.conns))

	for _, conn := range p.conns {
		probed, ok := conn.workers.Connection.Probed()
		if !ok {
			units = append(units, p.fixedUnit(conn, out, start))

			continue
		}

		probe, err := queue.NewProbe(ctx, p.project, probed)
		if err != nil {
			closeErrs := make([]error, len(probes))
			for slot, opened := range probes {
				closeErrs[slot] = opened.Close()
			}

			return nil, errors.Join(
				fmt.Errorf("read the backlog of %s: %w", probed.Connection().Name(), err),
				errors.Join(closeErrs...),
			)
		}

		probes = append(probes, probe)
		units = append(units, p.probedUnit(conn, probe, out, start))
	}

	return units, nil
}

func (p queuePlan) fixedUnit(conn connectionPlan, out *queueOutput, start workerStarter) queueUnit {
	targets := make([]drainTarget, len(conn.groups))
	runs := make([]func(ctx context.Context) error, len(conn.groups))

	for slot, group := range conn.groups {
		part := conn.partName(group)
		drains := make(chan struct{}, 1)
		fixed := queue.NewFixed(group, conn.workers, queue.Deps{
			Start: start(conn.spec, out.outputs(part)),
			Clock: p.clock,
			Emit:  func(event queue.Event) { out.event(part, event) },
		})

		targets[slot] = drainTarget{name: part, drains: drains}
		runs[slot] = func(ctx context.Context) error {
			return errors.Join(fixed.Run(ctx, drains), fixed.Shutdown(context.WithoutCancel(ctx), p.grace))
		}
	}

	return queueUnit{targets: targets, run: func(ctx context.Context, fail context.CancelFunc) error {
		return runAll(ctx, fail, runs)
	}}
}

func (p queuePlan) probedUnit(
	conn connectionPlan, probe queue.Probe, out *queueOutput, start workerStarter,
) queueUnit {
	idled := make(chan struct{}, 1)
	runs := make([]*groupRun, len(conn.groups))
	targets := make([]drainTarget, len(conn.groups))

	for i, group := range conn.groups {
		runs[i] = p.groupRun(conn, group, out, idled, start)
		targets[i] = drainTarget{name: runs[i].part, drains: runs[i].drains}
	}

	poll := newPoller(probe, runs, out, p.clock, idled)

	return queueUnit{targets: targets, run: func(ctx context.Context, fail context.CancelFunc) error {
		scale := make([]func(ctx context.Context) error, 0, len(runs)+1)
		for _, run := range runs {
			scale = append(scale, func(ctx context.Context) error {
				return errors.Join(
					run.scaler.Run(ctx, run.readings, run.drains),
					run.scaler.Shutdown(context.WithoutCancel(ctx), p.grace),
				)
			})
		}

		if wake, ok := p.newWake(conn, poll); ok {
			ended := make(chan error, 1)

			scale = append(scale, func(ctx context.Context) error {
				ended <- wake.Run(ctx)

				return nil
			})

			return errors.Join(runWhile(ctx, fail, scale, func(ctx context.Context) {
				poll.run(ctx, pollFeeds{wakes: wake.Wakes(), ended: ended})
			}), probe.Close())
		}

		return errors.Join(runWhile(ctx, fail, scale, func(ctx context.Context) {
			poll.run(ctx, pollFeeds{wakes: nil, ended: nil})
		}), probe.Close())
	}}
}

// runAll runs every one of runs until ctx ends, calling fail as soon as one
// of them fails.
func runAll(ctx context.Context, fail context.CancelFunc, runs []func(ctx context.Context) error) error {
	return runWhile(ctx, fail, runs, func(ctx context.Context) { <-ctx.Done() })
}

// runWhile runs every one of runs, and lead alongside them, until ctx ends;
// it calls fail as soon as one of runs fails, then waits for all of them.
func runWhile(
	ctx context.Context,
	fail context.CancelFunc,
	runs []func(ctx context.Context) error,
	lead func(ctx context.Context),
) error {
	var running sync.WaitGroup

	errs := make([]error, len(runs))

	for slot, run := range runs {
		running.Go(func() {
			errs[slot] = run(ctx)
			if errs[slot] != nil {
				fail()
			}
		})
	}

	lead(ctx)
	running.Wait()

	return errors.Join(errs...)
}

func (p queuePlan) newWake(conn connectionPlan, poll *poller) (*queue.Wake, bool) {
	if !p.wake {
		return nil, false
	}

	return queue.NewWake(p.project, conn.workers.Connection, queue.QueuesOf(conn.groups), queue.WakeDeps{
		Clock:    p.clock,
		Lost:     poll.wakeLost,
		Claims:   p.claims,
		Released: poll.out.wakeReleased,
	})
}

func (p queuePlan) starter(spec procgroup.Spec, output Output) startWorker {
	spec.Stdout = output.ChildStdout()
	spec.Stderr = output.ChildStderr()

	return func(argv []string) (queue.Process, error) {
		spec.Argv = argv

		group, err := p.starts.start(spec)
		if err != nil {
			return nil, err
		}

		return group, nil
	}
}

func (p queuePlan) groupRun(
	conn connectionPlan,
	group queue.Group,
	out *queueOutput,
	idled chan<- struct{},
	start workerStarter,
) *groupRun {
	part := conn.partName(group)
	run := &groupRun{
		group:    group,
		part:     part,
		scaler:   nil,
		readings: make(chan queue.Reading),
		drains:   make(chan struct{}, 1),
		idle:     atomic.Bool{},
		polled:   time.Time{},
		nextDue:  time.Time{},
	}
	run.scaler = queue.NewScaler(group, conn.workers, queue.Deps{
		Start: start(conn.spec, out.outputs(part)),
		Clock: p.clock,
		Emit:  run.emitTo(out, idled),
	})

	return run
}

// dispatch drains the parts a restart names, and every part on a change,
// until ctx ends or watching for changes fails.
func dispatch(
	ctx context.Context, restarts <-chan stack.Restart, changes <-chan watch.Batch, targets []drainTarget,
) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case restart := <-restarts:
			drain(slices.DeleteFunc(slices.Clone(targets), func(target drainTarget) bool {
				return target.name != restart.Name
			}))
			close(restart.Done)
		case batch := <-changes:
			if batch.Err != nil {
				return fmt.Errorf("watch for changes: %w", batch.Err)
			}

			drain(targets)
		}
	}
}

func drain(targets []drainTarget) {
	for _, target := range targets {
		select {
		case target.drains <- struct{}{}:
		default:
		}
	}
}
