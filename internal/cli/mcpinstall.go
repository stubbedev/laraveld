package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stubbedev/laraveld/internal/atomicfile"
	"github.com/stubbedev/laraveld/internal/mcpjson"
	"github.com/stubbedev/laraveld/version"
)

const (
	installName = "install"

	// envComposerBinDir is set by the launchers in Composer's bin directory.
	envComposerBinDir = "COMPOSER_RUNTIME_BIN_DIR"
	envNPMCommand     = "npm_command"
	npmExec           = "exec"
	npmPackage        = "@stubbedev/" + version.Name + "@latest"

	mcpFilePerm = 0o644
)

type mcpInstallResult struct {
	mcpjson.Server

	File    string `json:"file"`
	Changed bool   `json:"changed"`
}

func newMCPInstallCmd(env *Env) *cobra.Command {
	cmd := new(cobra.Command)
	cmd.Use = installName
	cmd.Short = "Add the MCP server to the app's " + mcpjson.FileName
	cmd.Long = "Add " + version.Name + " to the " + mcpjson.FileName + " in the root of the Laravel app, or correct its " +
		"entry there. The other settings in the file stay.\n\n" +
		"The entry starts " + version.Name + " the way this command was started: through Composer's launcher, with a " +
		"path relative to the app, through npx, or as " + version.Name + " on the PATH."
	cmd.Example = "  vendor/bin/" + version.Name + " " + mcpName + " " + installName + "\n" +
		"  " + version.Name + " " + mcpName + " " + installName + " --" + jsonFlag
	cmd.Args = noArgs
	cmd.RunE = func(*cobra.Command, []string) error { return installMCP(env) }

	return cmd
}

func installMCP(env *Env) error {
	root, err := env.Root()
	if err != nil {
		return err
	}

	root, err = filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve the Laravel app: %w", err)
	}

	result := mcpInstallResult{
		Server: mcpServer(root, env.process.getenv), File: filepath.Join(root, mcpjson.FileName), Changed: false,
	}

	result.Changed, err = register(result.File, result.Server)
	if err != nil {
		return fmt.Errorf("add %s to %s: %w", version.Name, result.File, err)
	}

	return env.Output().Result(result, func(stdout io.Writer) {
		outcome := "already starts"
		if result.Changed {
			outcome = "now starts"
		}

		_, _ = fmt.Fprintf(stdout, "%s %s %s\n", result.File, outcome,
			strings.Join(append([]string{result.Command}, result.Args...), " "))
	})
}

func mcpServer(root string, getenv func(string) string) mcpjson.Server {
	binDir := getenv(envComposerBinDir)

	switch {
	case binDir != "":
		return mcpjson.Server{Command: withinApp(root, filepath.Join(binDir, version.Name)), Args: []string{mcpName}}
	case getenv(envNPMCommand) == npmExec:
		return mcpjson.Server{Command: "npx", Args: []string{"-y", npmPackage, mcpName}}
	default:
		return mcpjson.Server{Command: version.Name, Args: []string{mcpName}}
	}
}

// withinApp is path relative to root, so that a committed file works on every
// machine, or path itself when it is outside root.
func withinApp(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(relative) {
		return path
	}

	return relative
}

func register(file string, server mcpjson.Server) (bool, error) {
	perm := fs.FileMode(mcpFilePerm)

	// The rename that replaces the file would replace a link to it as well.
	target, err := filepath.EvalSymlinks(file)
	if errors.Is(err, fs.ErrNotExist) {
		target, err = file, nil
	}

	if err != nil {
		return false, fmt.Errorf("resolve the file: %w", err)
	}

	content, err := os.ReadFile(target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("read the file: %w", err)
	}

	if err == nil {
		info, statErr := os.Stat(target)
		if statErr != nil {
			return false, fmt.Errorf("read the file's permissions: %w", statErr)
		}

		perm = info.Mode().Perm()
	}

	updated, changed, err := mcpjson.Register(content, version.Name, server)
	if err != nil || !changed {
		return false, err //nolint:wrapcheck // the caller names the file
	}

	return true, atomicfile.Write(target, updated, perm) //nolint:wrapcheck // the caller names the file
}
