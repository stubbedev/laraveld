package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/workspace/workspacetest"
)

const (
	testQueue = "queue:default"
	testRoot  = "/app"
)

var errTestProbe = errors.New("probe down")

func TestQueueWorkersCheck(t *testing.T) {
	t.Parallel()

	running := rundir.Status{Root: testRoot, Running: true, Commands: []rundir.State{{
		Root: testRoot, PID: 1, Command: "up", StartedAt: time.Time{},
		Parts: []rundir.Part{rundir.Starting(testQueue).Start(1)},
	}}}
	stopped := rundir.Status{Root: testRoot, Running: false, Commands: nil}
	unread := func(context.Context) (queueBacklog, error) {
		t.Error("the backlog was read while a worker group runs")

		return queueBacklog{connection: "", pending: 0, idle: ""}, nil
	}
	backlog := func(pending int64, err error) backlogReader {
		return func(context.Context) (queueBacklog, error) {
			return queueBacklog{connection: "redis", pending: pending, idle: ""}, err
		}
	}
	idle := func(context.Context) (queueBacklog, error) {
		return queueBacklog{connection: "sync", pending: 0, idle: "the sync driver runs each job as it is pushed"}, nil
	}

	cases := []struct {
		name   string
		status rundir.Status
		read   backlogReader
		want   Status
	}{
		{name: "a group runs", status: running, read: unread, want: Pass},
		{name: "jobs wait for no worker", status: stopped, read: backlog(3, nil), want: Warn},
		{name: "nothing waits", status: stopped, read: backlog(0, nil), want: Pass},
		{name: "the driver needs no worker", status: stopped, read: idle, want: Pass},
		{
			name:   "the queue is unreadable",
			status: stopped,
			read:   backlog(0, errTestProbe),
			want:   Skip,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := queueWorkersCheck(t.Context(), tc.status, tc.read); got.Status != tc.want {
				t.Fatalf("check %+v, want status %s", got, tc.want)
			}
		})
	}
}

func TestProbeBacklogSaysWhyADriverNeedsNoWorker(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.Files{
		laravel.AppConfigFile("queue"): `<?php return ['default' => 'later', ` +
			`'connections' => ['later' => ['driver' => 'deferred']]];`,
	})

	read, err := probeBacklog(proj, devconfig.Defaults().Queue, workspacetest.Now())(t.Context())
	if err != nil || !strings.Contains(read.idle, `"later" uses the deferred driver`) {
		t.Fatalf("backlog %+v, %v; want why the deferred driver needs no worker", read, err)
	}
}

func TestProbeBacklogCannotReadADriverWithoutAProbe(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.Files{
		laravel.AppConfigFile("queue"): `<?php return ['default' => 'rabbit', ` +
			`'connections' => ['rabbit' => ['driver' => 'rabbitmq']]];`,
	})

	_, err := probeBacklog(proj, devconfig.Defaults().Queue, workspacetest.Now())(t.Context())
	if !errors.Is(err, errNoBacklog) || !strings.Contains(err.Error(), "rabbitmq") {
		t.Fatalf("backlog error %v, want errNoBacklog naming the rabbitmq driver", err)
	}
}
