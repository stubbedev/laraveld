package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/queue/scaling"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/internal/stack"
)

func TestStatusLastColumnShowsTheNewerOfRestartAndReload(t *testing.T) {
	t.Parallel()

	restartedAt := time.Date(2026, time.December, 17, 12, 0, 0, 0, time.UTC)
	restarted := rundir.Starting(serveName).Start(1).Restart(2, restartedAt, laravel.DotEnv)

	view := statusView{paint: uncolored, now: restartedAt.Add(65 * time.Second)}

	cases := []struct {
		part rundir.Part
		want string
	}{
		{part: restarted, want: "restarted: " + laravel.DotEnv + " (1m5s ago)"},
		{
			part: restarted.Reload(restartedAt.Add(time.Second), changedPath),
			want: "reloaded: " + changedPath + " (1m4s ago)",
		},
		{
			part: restarted.FailReload(restartedAt.Add(time.Second), changedPath, "exit 1"),
			want: "reload failed: exit 1 (1m4s ago)",
		},
		{
			part: restarted.Reload(restartedAt.Add(-time.Second), changedPath),
			want: "restarted: " + laravel.DotEnv + " (1m5s ago)",
		},
	}

	for _, test := range cases {
		if got := view.lastColumn(test.part).text; got != test.want {
			t.Errorf("last column of %+v = %q, want %q", test.part, got, test.want)
		}
	}

	var table strings.Builder

	view.writeParts(&table, []rundir.Part{cases[1].part})

	if got := strings.Fields(strings.Split(table.String(), "\n")[1]); got[4] != "1" || got[5] != "1" {
		t.Fatalf("status row %q, want one restart and one reload", got)
	}
}

func TestStatusProcessColumnShowsTheQueueGroupsScaling(t *testing.T) {
	t.Parallel()

	part := rundir.Starting(stack.QueuePartName(adHocGroup))

	cases := []struct {
		counts rundir.QueueCounts
		want   string
	}{
		{
			counts: rundir.QueueCounts{
				QueueBacklog: &rundir.QueueBacklog{Pending: 7, Reserved: 1, Delayed: 0},
				Connection:   testRedisConfig, Scaling: scaling.Auto, Workers: 2, Draining: 0, ProbeError: "",
			},
			want: "2 workers, 7 pending",
		},
		{
			counts: rundir.QueueCounts{
				QueueBacklog: nil,
				Connection:   "rabbit",
				Scaling:      scaling.Fixed,
				Workers:      1,
				Draining:     0,
				ProbeError:   "",
			},
			want: "1 worker, fixed",
		},
		{
			counts: rundir.QueueCounts{
				QueueBacklog: &rundir.QueueBacklog{Pending: 1, Reserved: 0, Delayed: 0},
				Connection:   testRedisConfig, Scaling: scaling.Auto, Workers: 0, Draining: 0, ProbeError: "",
			},
			want: "0 workers, 1 pending",
		},
	}

	for _, test := range cases {
		if got := processColumn(part.Measure(test.counts)); got != test.want {
			t.Errorf("process column of %+v = %q, want %q", test.counts, got, test.want)
		}
	}
}

func TestStatusColoursStatesWithoutShiftingColumns(t *testing.T) {
	t.Parallel()

	parts := []rundir.Part{rundir.Starting(serveName), rundir.Starting(wsName).Start(1)}
	render := func(paint painter) string {
		var table strings.Builder

		statusView{paint: paint, now: time.Time{}}.writeParts(&table, parts)

		return table.String()
	}

	coloured := render(colored)
	if !strings.Contains(coloured, colored(sgrGood, string(rundir.PhaseRunning))) {
		t.Errorf("running part is not coloured: %q", coloured)
	}

	if got, want := withoutColours(coloured), render(uncolored); got != want {
		t.Errorf("table without its colours =\n%s\nwant\n%s", got, want)
	}
}

// withoutColours is text without its SGR escape sequences.
func withoutColours(text string) string {
	parts := strings.Split(text, "\x1b[")
	for i, part := range parts[1:] {
		_, parts[i+1], _ = strings.Cut(part, "m")
	}

	return strings.Join(parts, "")
}

func TestApproximateKeepsTheTwoLargestUnits(t *testing.T) {
	t.Parallel()

	for elapsed, want := range map[time.Duration]string{
		-time.Second:                   "0s",
		900 * time.Millisecond:         "0s",
		59 * time.Second:               "59s",
		2 * time.Minute:                "2m",
		61*time.Minute + 5*time.Second: "1h1m",
		50*time.Hour + 30*time.Minute:  "2d2h",
	} {
		if got := approximate(elapsed); got != want {
			t.Errorf("approximate(%v) = %q, want %q", elapsed, got, want)
		}
	}
}
