package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/lazy"
	"github.com/stubbedev/laraveld/internal/portprobe"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/watch"
	"github.com/stubbedev/laraveld/version"
)

func lazyHelp() string {
	return "A lazy part (serve.lazy, ws.lazy, processes.<name>.lazy in " + devconfig.FileName + ") is " +
		string(rundir.PhaseIdle) + " until the first connection to its port: " + version.Name + " holds the port, " +
		"starts the server on a loopback port of its own and proxies to it, and stops it once no connection has " +
		"been open for the idle period (idle, default " + devconfig.Defaults().Idle.String() + ")."
}

type partRunner func(ctx context.Context, outputs partOutputs, feed stack.Feed) error

// listening is a part whose server listens on the address of its state:
// planned for that address, or, when lazy, started on the first connection
// to it and stopped after idle, planned at each start for a free loopback
// address laraveld proxies the public address to. A lazy part watches files
// only while it runs.
type listening struct {
	state rundir.Part
	lazy  bool
	idle  devconfig.Duration
	clock clock.Clock
	// watching is what the part reacts to, and watch starts watching it.
	watching watchSet
	watch    changeSource
}

func (e *Env) listening(app loadedApp, state rundir.Part, lazily bool) listening {
	return listening{
		state: state, lazy: lazily, idle: app.cfg.Idle, clock: e.process.clock,
		watching: app.watching(), watch: e.changesOf(app),
	}
}

// changesOf watches what app reacts to.
func (e *Env) changesOf(app loadedApp) changeSource {
	return func(ctx context.Context) (<-chan watch.Batch, error) { return app.watching().start(ctx, e, app.root) }
}

func (l listening) part(plan func(server serve.Listen) partRunner) plannedPart {
	parts := []rundir.Part{l.state}
	if !l.lazy {
		return plannedPart{
			parts: parts, watching: l.watching, run: plan(serve.Listen{Host: l.state.Host, Port: l.state.Port}),
		}
	}

	return plannedPart{
		parts: parts, watching: watchSet{include: nil, exclude: nil},
		run: func(ctx context.Context, outputs partOutputs, feed stack.Feed) error {
			return l.runLazily(ctx, outputs, feed.Restarts, plan)
		},
	}
}

func (l listening) runLazily(
	ctx context.Context, outputs partOutputs, restarts <-chan stack.Restart, plan func(server serve.Listen) partRunner,
) error {
	out := outputs(l.state.Name)

	out.Statusf("lazy on %s, starts on the first connection, stops after %s idle", l.where(), l.idle)

	events := newEventSink(out)
	err := lazy.Serve(ctx, lazy.Part{
		Name:   l.state.Name,
		Public: l.state.Address(),
		Watch:  l.watch,
		Plan: func(ctx context.Context) (lazy.Server, error) {
			port, err := portprobe.Probe(ctx, serve.DefaultHost, portprobe.AnyPort)
			if err != nil {
				return lazy.Server{}, fmt.Errorf("pick the port of the lazy server: %w", err)
			}

			listen := serve.Listen{Host: serve.DefaultHost, Port: port}
			run := plan(listen)

			return lazy.Server{
				Address: listen.Address(),
				Run:     func(ctx context.Context, feed stack.Feed) error { return run(ctx, outputs, feed) },
			}, nil
		},
	}, lazy.Deps{
		Listen:       lazy.Listen,
		Dial:         lazy.Dial,
		Clock:        l.clock,
		Idle:         time.Duration(l.idle),
		StartTimeout: lazy.StartTimeout,
		Events:       func(event lazy.Event) { events.report(event) },
	}, restarts)

	return errors.Join(err, events.err)
}

func (l listening) where() string {
	if l.state.URL != "" {
		return l.state.URL
	}

	return l.state.Address()
}
