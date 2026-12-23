package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/version"
)

// queueBacklog is the jobs pending on an app's queue connection, or why no
// job on it waits for a worker.
type queueBacklog struct {
	connection string
	pending    int64
	idle       string
}

type backlogReader func(ctx context.Context) (queueBacklog, error)

var errNoBacklog = errors.New("cannot read the backlog")

func queueWorkersCheck(ctx context.Context, status rundir.Status, backlog backlogReader) Check {
	var groups []string

	for _, part := range status.Parts() {
		if stack.IsQueuePart(part.Name) && part.State != rundir.PhaseGaveUp && part.State != rundir.PhaseStopped {
			groups = append(groups, part.Name)
		}
	}

	if len(groups) > 0 {
		return Check{checkWorkers, Pass, "running: " + strings.Join(groups, ", ")}
	}

	read, err := backlog(ctx)
	if err != nil {
		return Check{checkWorkers, Skip, err.Error()}
	}

	if read.idle != "" {
		return Check{checkWorkers, Pass, "no worker needed: " + read.idle}
	}

	if read.pending == 0 {
		return Check{checkWorkers, Pass, "no jobs pending on " + read.connection}
	}

	return Check{checkWorkers, Warn, fmt.Sprintf(
		"%d job(s) pending on %s and no worker group runs — run `%s queue` or `%s`",
		read.pending, read.connection, version.Name, version.Name+" up")}
}

// queueGroups resolves the configured worker groups on conn.
func queueGroups(cfg devconfig.Queue, conn queue.Connection) ([]queue.Group, error) {
	groups := make([]queue.Group, 0, len(cfg.Groups))

	for _, name := range cfg.GroupNames() {
		group, err := cfg.Group(name)
		if err != nil {
			return nil, fmt.Errorf("read queue group %s: %w", name, err)
		}

		resolved, err := queue.NewGroup(name, group, conn)
		if err != nil {
			return nil, fmt.Errorf("resolve queue group %s: %w", name, err)
		}

		groups = append(groups, resolved)
	}

	return groups, nil
}

func probeBacklog(proj *laravel.Project, cfg devconfig.Queue, now time.Time) backlogReader {
	return func(ctx context.Context) (queueBacklog, error) {
		name := queue.ConnectionName(proj, cfg.Connection)

		resolved, err := queue.Resolve(proj, name)
		if err != nil {
			return queueBacklog{}, fmt.Errorf("resolve the queue connection: %w", err)
		}

		backlog := queueBacklog{connection: name, pending: 0, idle: resolved.Idle()}

		for _, conn := range resolved.Workers() {
			probed, ok := conn.Probed()
			if !ok {
				return queueBacklog{}, fmt.Errorf("%w: %s", errNoBacklog, conn.Route().Note())
			}

			groups, err := queueGroups(cfg, probed.Connection())
			if err != nil {
				return queueBacklog{}, err
			}

			probe, err := queue.NewProbe(ctx, proj, probed)
			if err != nil {
				return queueBacklog{}, fmt.Errorf("open the queue probe: %w", err)
			}

			pending, err := pendingIn(ctx, probe, queue.QueuesOf(groups), now)
			if err != nil {
				return queueBacklog{}, err
			}

			backlog.pending += pending
		}

		return backlog, nil
	}
}

// pendingIn is the jobs pending in queues as of now. It closes probe.
func pendingIn(ctx context.Context, probe queue.Probe, queues []string, now time.Time) (int64, error) {
	depths, err := probe.Depths(ctx, queues, now)

	err = errors.Join(err, probe.Close())
	if err != nil {
		return 0, fmt.Errorf("read the queue depths: %w", err)
	}

	return queue.TotalsOf(depths).Pending, nil
}
