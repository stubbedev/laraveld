package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/tools/doctor"
	"github.com/stubbedev/laraveld/version"
)

const (
	doctorName  = "doctor"
	noAuditFlag = "no-audit"
)

var errChecksFailed = errors.New("checks failed")

func newDoctorCmd(env *Env) *cobra.Command {
	var noAudit bool

	cmd := new(cobra.Command)
	cmd.Use = doctorName
	cmd.Short = "Check the app for what commonly breaks it"
	cmd.Long = "Check the app for what commonly breaks it: the env file, its keys against .env.example and APP_KEY, " +
		devconfig.FileName + ", stale config, event and route caches, the database connection, pending migrations, " +
		"vulnerable Composer packages, and queued jobs no worker runs for. Nothing is changed. The " + doctorName +
		" tool of `" + version.Name + " " + mcpName + "` runs the same checks.\n\n" +
		"A check is ok, warn, error, or skip when it could not run, such as without php or a database.\n" +
		"Exits 1 when a check is an error; warnings and skipped checks exit 0."
	cmd.Example = "  " + version.Name + " " + doctorName + "\n" +
		"  " + version.Name + " " + doctorName + " --" + noAuditFlag + "\n" +
		"  " + version.Name + " " + doctorName + " --" + envFlag + " testing --" + jsonFlag
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return runDoctor(cmd.Context(), env, !noAudit) }

	cmd.Flags().BoolVar(&noAudit, noAuditFlag, false, "skip composer audit, which needs the network")

	return cmd
}

func runDoctor(ctx context.Context, env *Env, audit bool) error {
	root, err := env.Root()
	if err != nil {
		return err
	}

	root, err = filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve the Laravel app: %w", err)
	}

	report, err := env.process.doctor(
		ctx,
		env.workspaceProcess(),
		doctor.Request{Root: root, EnvName: env.EnvName(), Audit: audit},
	)
	if err != nil {
		return fmt.Errorf("check %s: %w", root, err)
	}

	if ctx.Err() != nil {
		return fmt.Errorf("check %s: %w", root, ctx.Err())
	}

	err = env.Output().Result(report, func(w io.Writer) { writeChecks(w, report.Checks, env.stdoutStyle()) })
	if err != nil {
		return err
	}

	var failed []string

	for _, check := range report.Checks {
		if check.Status == doctor.Fail {
			failed = append(failed, check.Name)
		}
	}

	if len(failed) > 0 {
		return fmt.Errorf("%w: %s", errChecksFailed, strings.Join(failed, ", "))
	}

	return nil
}

func writeChecks(dst io.Writer, checks []doctor.Check, look style) {
	statusWidth, nameWidth := 0, 0
	for _, check := range checks {
		statusWidth = max(statusWidth, textWidth(string(check.Status)))
		nameWidth = max(nameWidth, textWidth(check.Name))
	}

	indent := strings.Repeat(" ", statusWidth+nameWidth+2*len(tableGap))
	rows := make([][]cell, len(checks))

	for i, check := range checks {
		rows[i] = []cell{{text: string(check.Status), sgr: checkColour(check.Status)}, plainCell(check.Name)}

		if check.Detail != "" {
			rows[i] = append(rows[i], plainCell(wrap(check.Detail, look.width-len(indent), indent)))
		}
	}

	writeTable(dst, look.paint, rows)
}

func checkColour(status doctor.Status) string {
	switch status {
	case doctor.Pass:
		return sgrGood
	case doctor.Warn:
		return sgrPending
	case doctor.Fail:
		return sgrBad
	case doctor.Skip:
		return sgrFaint
	}

	return ""
}
