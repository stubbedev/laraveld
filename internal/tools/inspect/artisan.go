package inspect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// noOutput stands in for an empty artisan/tinker result, so the caller can
// tell "ran, printed nothing" from a dropped response.
const noOutput = "(no output)"

// artisanAllowlist is the set of read-only artisan commands the `artisan` tool
// may run, sorted. Anything that mutates state is intentionally excluded
// (schedule:test, for one, runs the chosen task) — use `tinker` for that.
func artisanAllowlist() []string {
	return []string{
		"about",
		"channel:list",
		"config:show",
		"db:monitor",
		"db:show",
		"db:table",
		"env",
		"event:list",
		"migrate:status",
		"model:show",
		"permission:show",
		"queue:failed",
		"queue:monitor",
		"route:list",
		"schedule:list",
	}
}

var (
	errCommandRequired = errors.New("command is required")
	errCodeRequired    = errors.New("code is required")
)

type artisanArgs struct {
	workspace.AppArgs

	Command string   `json:"command"       jsonschema:"The artisan command, e.g. migrate:status."`
	Args    []string `json:"args,omitzero" jsonschema:"Extra arguments and flags, e.g. [\"--json\"]."`
}

func artisan(ctx context.Context, proj *laravel.Project, args artisanArgs) (mcptool.Result, error) {
	command := strings.TrimSpace(args.Command)
	if command == "" {
		return mcptool.Result{}, errCommandRequired
	}

	allowed := artisanAllowlist()
	if !slices.Contains(allowed, command) {
		return mcptool.Refusal(fmt.Sprintf(
			"Refused: %q is not an allowed read-only artisan command. Allowed: %s. For arbitrary commands use `tinker`.",
			command,
			strings.Join(allowed, ", "),
		)), nil
	}

	out, err := proj.Artisan(ctx, slices.Concat([]string{command}, args.Args)...)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("artisan %s: %w", command, err)
	}

	if strings.TrimSpace(out) == "" {
		return mcptool.Text(noOutput), nil
	}

	return mcptool.Text(out), nil
}

type tinkerArgs struct {
	workspace.AppArgs

	Code string `json:"code" jsonschema:"PHP code to execute, e.g. echo User::count();"`
}

func tinker(ctx context.Context, proj *laravel.Project, args tinkerArgs) (mcptool.Result, error) {
	if strings.TrimSpace(args.Code) == "" {
		return mcptool.Result{}, errCodeRequired
	}

	if !proj.HasPackage("laravel/tinker") {
		return mcptool.Refusal(
			"laravel/tinker is not installed. Install it (composer require --dev laravel/tinker) to use this tool.",
		), nil
	}

	out, err := proj.Artisan(ctx, "tinker", "--execute="+args.Code)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("tinker: %w", err)
	}

	if strings.TrimSpace(out) == "" {
		return mcptool.Text(noOutput), nil
	}

	return mcptool.Text(out), nil
}
