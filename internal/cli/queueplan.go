package cli

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/stack"
)

type namedGroup struct {
	name string
	cfg  devconfig.Group
}

type queueRequest struct {
	connection string
	groups     []namedGroup
	// parts keeps only the parts of these names; nil keeps every part.
	parts []string
	grace time.Duration
	wake  bool
}

type queuePlan struct {
	project *laravel.Project
	conns   []connectionPlan
	starts  *groupSet
	grace   time.Duration
	wake    bool
	claims  rundir.Claims
	clock   clock.Clock
	// watch is what drains the workers when it changes.
	watch changeSource
}

// connectionPlan is the groups that run on one queue connection of
// resolved and how their workers start.
type connectionPlan struct {
	resolved queue.Resolved
	groups   []queue.Group
	workers  queue.Workers
	spec     procgroup.Spec
}

func planQueue(env *Env, app loadedApp, cfg devconfig.Queue, req queueRequest) (queuePlan, error) {
	resolved, err := queue.Resolve(
		app.project,
		queue.ConnectionName(app.project, cmp.Or(req.connection, cfg.Connection)),
	)
	if err != nil {
		return queuePlan{}, fmt.Errorf("choose the queue connection: %w", err)
	}

	if idle := resolved.Idle(); idle != "" {
		return queuePlan{}, fmt.Errorf("%w: %s", errNothingToRun, idle)
	}

	command := cfg.Worker
	if command == nil {
		command = laravel.ArtisanCommand(app.php)
	}

	conns, err := planConnections(env, app.root, resolved, command, req)
	if err != nil {
		return queuePlan{}, err
	}

	stateHome, err := rundir.StateHome(env.process.getenv)
	if err != nil {
		return queuePlan{}, fmt.Errorf("locate the state directory: %w", err)
	}

	claims, err := rundir.NewClaims(stateHome, os.Getpid())
	if err != nil {
		return queuePlan{}, fmt.Errorf("record keyspace notification claims: %w", err)
	}

	return queuePlan{
		project: app.project,
		conns:   conns,
		starts:  env.process.groups,
		grace:   req.grace,
		wake:    req.wake,
		claims:  claims,
		clock:   env.process.clock,
		watch:   env.changesOf(app),
	}, nil
}

// planConnections is one plan per connection of resolved that runs a part
// req keeps.
func planConnections(
	env *Env,
	root string,
	resolved queue.Resolved,
	command []string,
	req queueRequest,
) ([]connectionPlan, error) {
	conns := make([]connectionPlan, 0, len(resolved.Workers()))

	for _, conn := range resolved.Workers() {
		workers := queue.Workers{Command: command, Connection: conn, EnvName: env.EnvName()}

		planned, err := planConnection(env, root, resolved, workers, req)
		if err != nil {
			return nil, err
		}

		if len(planned.groups) > 0 {
			conns = append(conns, planned)
		}
	}

	if len(conns) == 0 {
		return nil, fmt.Errorf("%w: no queue part of %s is selected", errNothingToRun, strings.Join(req.parts, ", "))
	}

	return conns, nil
}

// planConnection is the groups of req on workers' connection whose parts req
// keeps, and the spec their workers start with.
func planConnection(
	env *Env,
	root string,
	resolved queue.Resolved,
	workers queue.Workers,
	req queueRequest,
) (connectionPlan, error) {
	var groups []queue.Group

	for _, named := range req.groups {
		group, err := queue.NewGroup(named.name, named.cfg, workers.Connection)
		if err != nil {
			return connectionPlan{}, fmt.Errorf("%s: %w", devconfig.FileName, err)
		}

		if req.parts == nil ||
			slices.Contains(req.parts, stack.QueuePartOn(resolved, group.Name(), workers.Connection)) {
			groups = append(groups, group)
		}
	}

	spec := childSpec(env, root, nil, nil)
	spec.Env = workers.Env(spec.Env)

	return connectionPlan{resolved: resolved, groups: groups, workers: workers, spec: spec}, nil
}

// partName is the name of the part running group.
func (c connectionPlan) partName(group queue.Group) string {
	return stack.QueuePartOn(c.resolved, group.Name(), c.workers.Connection)
}

func selectGroups(args []string, cfg devconfig.Queue) ([]namedGroup, error) {
	if len(args) == 0 {
		args = cfg.GroupNames()
	}

	groups := make([]namedGroup, 0, len(args))

	for _, name := range args {
		if slices.ContainsFunc(groups, func(g namedGroup) bool { return g.name == name }) {
			continue
		}

		group, err := cfg.Group(name)
		if err != nil {
			return nil, fmt.Errorf("select the queue groups: %w", err)
		}

		groups = append(groups, namedGroup{name: name, cfg: group})
	}

	return groups, nil
}

func (p queuePlan) part() plannedPart {
	var parts []rundir.Part

	for _, conn := range p.conns {
		for _, group := range conn.groups {
			parts = append(parts, rundir.Starting(conn.partName(group)))
		}
	}

	return plannedPart{parts: parts, watching: watchSet{include: nil, exclude: nil}, run: p.run}
}
