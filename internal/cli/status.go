package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/clock"
	"github.com/stubbedev/laraveld/internal/queue/scaling"
	"github.com/stubbedev/laraveld/internal/rundir"
	"github.com/stubbedev/laraveld/version"
)

const (
	statusName         = "status"
	waitFlag           = "wait"
	timeoutFlag        = "timeout"
	defaultWaitTimeout = time.Minute
	waitEvery          = 100 * time.Millisecond
	dialTimeout        = time.Second
	noValue            = "-"
)

var (
	errTimeoutWithoutWait = errors.New("--" + timeoutFlag + " needs --" + waitFlag)
	errTimeoutNotPositive = errors.New("--" + timeoutFlag + " must be positive")
	errNotAllUp           = errors.New("not every part is running or idle")
)

type statusFlags struct {
	wait    bool
	timeout time.Duration
	busy    bool
}

func newStatusCmd(env *Env) *cobra.Command {
	var flags statusFlags

	cmd := new(cobra.Command)
	cmd.Use = statusName + " [--" + waitFlag + " [--" + timeoutFlag + " 60s] | --" + busyFlag + "]"
	cmd.Short = "Show what runs for the app and in which state"
	cmd.Long = "Show every part that " + upName + ", " + serveName + ", " + queueName + ", " + wsName + " or " +
		runName + " runs for the app, from another shell: its state, pid or workers (with a queue group's pending " +
		"jobs, or " + strconv.Quote(string(scaling.Fixed)) + " where laraveld has no probe), URL or address, restarts, " +
		"reloads and the reason and age of the last restart or reload. With --" + jsonFlag + ", the state of " +
		"every running command.\n\n" +
		"A lazy part is " + strconv.Quote(string(rundir.PhaseIdle)) + " while it waits for a connection on its port, " +
		"which starts it.\n\n" +
		"Exits 0 when every part is running or idle, 1 when a part is not, and 4 when nothing runs for the app.\n" +
		"--" + waitFlag + " first waits until every part is running or idle and every running listening part " +
		"accepts connections, and exits 5 after --" + timeoutFlag + "; an idle part is not dialled, which would " +
		"start it.\n\n" +
		"--" + busyFlag + " is a quiet predicate for a process manager that stops " + queueName + " when idle: it " +
		"exits 0 when a queue group has work and 1 when none has, also when nothing runs for the app. A group has " +
		"work while it has workers or its last backlog has pending, reserved or delayed jobs; delayed ones count " +
		"because nothing wakes a stopped " + queueName + " when they fall due. A group whose backlog laraveld " +
		"cannot read (no read yet, a failed probe, or fixed workers) has work while it runs; a failed probe is " +
		"reported on stderr. With --" + jsonFlag + ", the verdict of every group."
	cmd.Example = "  " + version.Name + " " + statusName + "\n" +
		"  " + version.Name + " " + statusName + " --" + jsonFlag + "\n" +
		"  " + version.Name + " " + upName + " & " + version.Name + " " + statusName + " --" + waitFlag +
		" && php artisan dusk\n" +
		"  " + version.Name + " " + statusName + " --" + busyFlag + " || echo idle"
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return flags.run(cmd, env) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *statusFlags) register(flags *pflag.FlagSet) {
	flags.BoolVar(&f.wait, waitFlag, false, "wait until every part runs or is idle and accepts connections")
	flags.DurationVar(&f.timeout, timeoutFlag, defaultWaitTimeout, "how long --"+waitFlag+" waits")
	flags.BoolVar(&f.busy, busyFlag, false, "exit 0 when a queue group has work, 1 when none has")
}

func (f *statusFlags) validate(cmd *cobra.Command) error {
	switch {
	case f.busy && f.wait:
		return usageError(cmd, errBusyWithWait)
	case cmd.Flags().Changed(timeoutFlag) && !f.wait:
		return usageError(cmd, errTimeoutWithoutWait)
	case f.timeout <= 0:
		return usageError(cmd, errTimeoutNotPositive)
	}

	return nil
}

func (f *statusFlags) run(cmd *cobra.Command, env *Env) error {
	err := f.validate(cmd)
	if err != nil {
		return err
	}

	app, err := env.appRuntime()
	if err != nil {
		return err
	}

	read := readStatus
	if f.wait {
		read = func(app appRuntime) (rundir.Status, error) {
			return awaitReady(cmd.Context(), env.process.clock, app, f.timeout)
		}
	}

	status, err := read(app)
	if err != nil {
		return err
	}

	if f.busy {
		return writeBusy(env, status)
	}

	if !status.Running {
		return notRunning(app.root)
	}

	err = env.Output().Result(status, func(w io.Writer) { env.statusView().writeStatus(w, status) })
	if err != nil {
		return err
	}

	down := downParts(status.Parts())
	if len(down) > 0 {
		return fmt.Errorf("%w: %s", errNotAllUp, strings.Join(down, ", "))
	}

	return nil
}

func readStatus(app appRuntime) (rundir.Status, error) {
	status, err := rundir.ReadStatus(app.dir, app.root)
	if err != nil {
		return rundir.Status{}, fmt.Errorf("read the state of %s: %w", app.root, err)
	}

	return status, nil
}

func notRunning(root string) error {
	return &NotFoundError{
		Alternatives: nil, Hints: []string{"run `" + version.Name + " " + upName + "` to start it"},
		Err: fmt.Errorf("%s: %w", root, rundir.ErrNotRunning),
	}
}

func awaitReady(ctx context.Context, clk clock.Clock, app appRuntime, timeout time.Duration) (rundir.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		status  rundir.Status
		readErr error
	)

	reached := pollUntil(ctx, clk, func(ctx context.Context) bool {
		status, readErr = readStatus(app)

		return readErr != nil || status.Running && ready(ctx, status.Parts())
	})

	switch {
	case readErr != nil:
		return rundir.Status{}, readErr
	case !reached:
		return rundir.Status{}, &TimeoutError{
			Advice: noAdvice(),
			Err:    fmt.Errorf("wait %v for %s to run: %w", timeout, app.root, ctx.Err()),
		}
	}

	return status, nil
}

// pollUntil checks done, and again waitEvery on clk after each check that
// fails, until it holds, and reports whether it did before ctx ended.
func pollUntil(ctx context.Context, clk clock.Clock, done func(context.Context) bool) bool {
	for !done(ctx) {
		fire, stop := clk.Timer(waitEvery)

		select {
		case <-ctx.Done():
			stop()

			return false
		case <-fire:
		}
	}

	return true
}

func ready(ctx context.Context, parts []rundir.Part) bool {
	return !slices.ContainsFunc(parts, func(part rundir.Part) bool { return !partReady(ctx, part) })
}

// partReady says whether part is running or idle and, when it runs and
// listens, accepts connections; an idle part is not dialled, which would
// start it.
func partReady(ctx context.Context, part rundir.Part) bool {
	address := part.Address()
	if part.State != rundir.PhaseRunning || address == "" {
		return part.State.Up()
	}

	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	conn, err := new(net.Dialer).DialContext(dialCtx, "tcp", address)
	if err != nil {
		return false
	}

	_ = conn.Close()

	return true
}

func downParts(parts []rundir.Part) []string {
	var names []string

	for _, part := range parts {
		if !part.State.Up() {
			names = append(names, part.Name+" ("+string(part.State)+")")
		}
	}

	return names
}

func allUp(parts []rundir.Part) bool {
	return !slices.ContainsFunc(parts, func(part rundir.Part) bool { return !part.State.Up() })
}

type statusView struct {
	paint painter
	now   time.Time
}

func (e *Env) statusView() statusView {
	return statusView{paint: e.stdoutStyle().paint, now: e.process.clock.Now()}
}

func (v statusView) writeStatus(dst io.Writer, status rundir.Status) {
	for _, state := range status.Commands {
		_, _ = fmt.Fprintf(dst, "%s, pid %d, up %s\n",
			v.paint(sgrHeading, state.Command), state.PID, approximate(v.now.Sub(state.StartedAt)))
	}

	_, _ = fmt.Fprintln(dst)

	v.writeParts(dst, status.Parts())
}

func (v statusView) writeParts(dst io.Writer, parts []rundir.Part) {
	header := []string{"NAME", "STATE", "PROCESS", "ADDRESS", "RESTARTS", "RELOADS", "LAST"}
	rows := make([][]cell, 1, len(parts)+1)

	for _, title := range header {
		rows[0] = append(rows[0], cell{text: title, sgr: sgrFaint})
	}

	for _, part := range parts {
		rows = append(rows, []cell{
			plainCell(part.Name),
			{text: string(part.State), sgr: phaseColour(part.State)},
			plainCell(processColumn(part)),
			plainCell(cmp.Or(part.URL, part.Address(), noValue)),
			plainCell(strconv.Itoa(part.Restarts)),
			plainCell(strconv.Itoa(part.Reloads)),
			v.lastColumn(part),
		})
	}

	writeTable(dst, v.paint, rows)
}

func phaseColour(phase rundir.Phase) string {
	switch phase {
	case rundir.PhaseRunning:
		return sgrGood
	case rundir.PhaseStarting, rundir.PhaseBackoff:
		return sgrPending
	case rundir.PhaseGaveUp:
		return sgrBad
	case rundir.PhaseIdle, rundir.PhaseStopped:
		return sgrFaint
	}

	return ""
}

// approximate is a duration for people: its largest unit from seconds to
// days, and the next one below when that is not zero.
func approximate(elapsed time.Duration) string {
	const day = 24 * time.Hour

	units := []struct {
		size time.Duration
		name string
	}{{day, "d"}, {time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}}

	for index, unit := range units {
		if elapsed < unit.size {
			continue
		}

		text := strconv.FormatInt(int64(elapsed/unit.size), 10) + unit.name

		if index+1 < len(units) {
			if rest := elapsed % unit.size / units[index+1].size; rest > 0 {
				text += strconv.FormatInt(int64(rest), 10) + units[index+1].name
			}
		}

		return text
	}

	return "0s"
}

func processColumn(part rundir.Part) string {
	switch {
	case part.QueueCounts == nil:
	case part.QueueBacklog == nil:
		return workerCount(part.Workers) + ", " + string(part.Scaling)
	default:
		return workerCount(part.Workers) + ", " + strconv.FormatInt(part.Pending, 10) + " pending"
	}

	return orNone(part.PID)
}

func workerCount(n int) string {
	if n == 1 {
		return "1 worker"
	}

	return strconv.Itoa(n) + " workers"
}

func (v statusView) lastColumn(part rundir.Part) cell {
	switch {
	case part.Error != "":
		return cell{text: part.Error, sgr: sgrBad}
	case part.QueueCounts != nil && part.ProbeError != "":
		return cell{text: probeFailedFor + part.ProbeError, sgr: sgrBad}
	case !part.NextStartAt.IsZero():
		return cell{text: "next start in " + approximate(part.NextStartAt.Sub(v.now)), sgr: sgrPending}
	case part.LastReloadAt.After(part.LastRestartAt):
		return v.reloadColumn(part)
	case part.LastRestartReason != "":
		return plainCell("restarted: " + part.LastRestartReason + v.ago(part.LastRestartAt))
	}

	return plainCell(noValue)
}

func (v statusView) reloadColumn(part rundir.Part) cell {
	if part.LastReloadError != "" {
		return cell{text: "reload failed: " + part.LastReloadError + v.ago(part.LastReloadAt), sgr: sgrBad}
	}

	return plainCell("reloaded: " + part.LastReloadReason + v.ago(part.LastReloadAt))
}

func (v statusView) ago(at time.Time) string { return " (" + approximate(v.now.Sub(at)) + " ago)" }

func orNone(n int) string {
	if n == 0 {
		return noValue
	}

	return strconv.Itoa(n)
}
