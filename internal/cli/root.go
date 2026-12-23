package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/stubbedev/laraveld/version"
)

const suggestionDistance = 2

var (
	errUnknownCommand = errors.New("unknown command")
	errNoCommand      = errors.New("no command given")
)

func newRootCmd(env *Env) *cobra.Command {
	var serve mcpFlags

	root := new(cobra.Command)
	root.Use = version.Name
	root.Short = "Laravel development tooling and MCP server"
	root.Long = version.Name + " is tooling for local Laravel development and an MCP server that exposes it.\n\n" +
		"Without a command and with stdin not a terminal (an MCP client starting it), it serves MCP on stdio " +
		"as `" + version.Name + " " + mcpName + "` does; --" + httpFlag + " and --" + httpPathFlag +
		" are accepted here as spellings of `" + version.Name + " " + mcpName + " --" + httpFlag + "`."
	root.Example = "  " + version.Name + " " + upName + "\n" +
		"  " + version.Name + " " + statusName + "\n" +
		"  " + version.Name + " " + mcpName + " --" + httpFlag + "\n" +
		"  " + version.Name + " --version"
	root.Version = versionString()
	root.SilenceErrors = true
	root.SilenceUsage = true
	root.Args = rejectUnknownCommand
	root.SuggestionsMinimumDistance = suggestionDistance
	root.PersistentPreRunE = func(*cobra.Command, []string) error { return env.validate() }
	root.RunE = func(cmd *cobra.Command, _ []string) error { return runWithoutCommand(cmd, env, &serve) }
	root.SetHelpFunc(func(cmd *cobra.Command, _ []string) {
		err := writeHelp(cmd.OutOrStdout(), cmd, env.stdoutStyle())
		if err != nil {
			env.Output().report(err, classify(err))
		}
	})
	root.SetVersionTemplate("{{.Version}}\n")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error { return usageError(cmd, err) })

	env.registerFlags(root.PersistentFlags())
	serve.register(root.Flags())

	root.AddGroup(commandGroups()...)
	addGrouped(root, runCommands,
		newUpCmd(env), newServeCmd(env), newQueueCmd(env), newWSCmd(env), newRunCmd(env))
	addGrouped(root, controlCommands,
		newStatusCmd(env), newLogsCmd(env), newRestartCmd(env), newStopCmd(env))
	addGrouped(root, setupCommands, newConfigCmd(env), newDoctorCmd(env), newMCPCmd(env))
	root.AddCommand(newVersionCmd(env), newReapCmd(env), newWatcherCmd(), newFrankenPHPShimCmd(env))
	root.SetHelpCommand(newHelpCmd(env))

	return root
}

func runWithoutCommand(cmd *cobra.Command, env *Env, serve *mcpFlags) error {
	if serve.requested(env.process.getenv) || !env.process.stdinTerminal {
		return serve.run(cmd.Context(), env)
	}

	err := writeHelp(env.process.stderr, cmd, env.stderrStyle())
	if err != nil {
		return err
	}

	return &UsageError{
		Alternatives: nil,
		Hints:        []string{"run `" + version.Name + " " + mcpName + "` to serve MCP on stdio"},
		Err:          errNoCommand,
	}
}

func rejectUnknownCommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}

	return usageError(cmd, fmt.Errorf("%w %q", errUnknownCommand, args[0]), cmd.SuggestionsFor(args[0])...)
}

func noArgs(cmd *cobra.Command, args []string) error {
	err := cobra.NoArgs(cmd, args)
	if err != nil {
		return usageError(cmd, err)
	}

	return nil
}

func usageError(cmd *cobra.Command, err error, alternatives ...string) *UsageError {
	return &UsageError{
		Alternatives: alternatives, Hints: []string{"run `" + cmd.CommandPath() + " --help` for usage"},
		Err: err,
	}
}
