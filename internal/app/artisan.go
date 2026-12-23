package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

func artisan(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	command := strings.TrimSpace(argString(args, "command"))
	if command == "" {
		return toolResult{}, errCommandRequired
	}

	allowed := artisanAllowlist()
	if !slices.Contains(allowed, command) {
		return toolErrResult(fmt.Sprintf(
			"Refused: %q is not an allowed read-only artisan command. Allowed: %s. For arbitrary commands use `tinker`.",
			command,
			strings.Join(allowed, ", "),
		)), nil
	}

	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return toolResult{}, err
	}

	out, err := proj.Artisan(ctx, slices.Concat([]string{command}, argStrSlice(args, "args"))...)
	if err != nil {
		return toolResult{}, fmt.Errorf("artisan %s: %w", command, err)
	}

	if strings.TrimSpace(out) == "" {
		return textResult(noOutput), nil
	}

	return textResult(out), nil
}

func tinker(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	code := argString(args, "code")
	if code == "" {
		return toolResult{}, errCodeRequired
	}

	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return toolResult{}, err
	}

	if !proj.HasPackage("laravel/tinker") {
		return toolErrResult(
			"laravel/tinker is not installed. Install it (composer require --dev laravel/tinker) to use this tool.",
		), nil
	}

	out, err := proj.Artisan(ctx, "tinker", "--execute="+code)
	if err != nil {
		return toolResult{}, fmt.Errorf("tinker: %w", err)
	}

	if strings.TrimSpace(out) == "" {
		return textResult(noOutput), nil
	}

	return textResult(out), nil
}
