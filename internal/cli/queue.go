package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/queue/scaling"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/version"
)

const (
	queueName      = stack.QueueName
	adHocGroup     = devconfig.DefaultGroupName
	queueGrace     = 30 * time.Second
	queuesFlag     = "queues"
	minFlag        = "min"
	maxFlag        = "max"
	connectionFlag = "connection"
	noWakeFlag     = "no-wake"
	settingWordSep = "_"
	flagWordSep    = "-"
	adHocUsage     = "ad-hoc group: "
	wakeLost       = "watch redis for pushes"
)

var (
	errGroupsAndAdHoc = errors.New("group names and the ad-hoc group flags cannot be combined")
	errNothingToRun   = errors.New("nothing to run")
)

type queueFlags struct {
	group      devconfig.Group
	adHoc      []groupFlag
	connection string
	noWatch    watchSwitch
	noWake     bool
	grace      time.Duration
}

type groupFlag struct {
	devconfig.GroupSetting

	name string
}

func newQueueCmd(env *Env) *cobra.Command {
	flags := newQueueFlags()

	cmd := new(cobra.Command)
	cmd.Use = queueName + " [group...]"
	cmd.Short = "Run queue workers, scaled to the backlog and down to zero"
	cmd.Long = "Run queue:work workers per queue group, as many as the backlog needs and none while idle.\n\n" +
		"With group names, run those groups of " + devconfig.FileName + "; without, all of its groups. With none " +
		"configured, an app with " + laravel.HorizonPackage + " gets one group per supervisor of " +
		queue.HorizonConfigFile() + " merged over " + queue.HorizonPackageConfigFile() +
		" (alone when the config is not published) for its environment, any other one group " + strconv.Quote(adHocGroup) +
		" on the connection's default queue. A connection whose driver runs no worker (" + driversWith(scaling.None) +
		") has nothing to run: the command says why and exits 1. A driver laraveld has no probe for (it has one for " +
		driversWith(
			scaling.Auto,
		) + "; not for a package's driver) runs each group's min workers, at " +
		"least one, without autoscaling or wake, says so once at start, and marks its status " +
		strconv.Quote(string(scaling.Fixed)) + "; " + strings.Join(devconfig.AutoscalingKeys(), ", ") +
		" have no effect there, and a group that sets them is warned about. A " + string(queue.DriverFailover) +
		" connection pushes to the first of its connections that takes a job, so each group runs on every " +
		"connection it lists, as that connection's driver allows, as the part " + queueName +
		":<group>:<connection>.\n" +
		"Every group setting is a flag too (" + flagList(flags.adHoc) + "); any of them defines one ad-hoc group " +
		strconv.Quote(adHocGroup) + " instead, the settings it does not give at their defaults.\n\n" +
		"With the redis driver, a push to a watched queue starts the first worker at once and idle groups read " +
		"their backlog every " + queue.WakeIdlePoll.String() + ", unless --" + noWakeFlag + " or queue.wake is false.\n" +
		"A code change drains every worker (it finishes its current job) unless --" + noWatchFlag + ". " +
		"Workers get " + childMarker + ".\nSIGINT, SIGTERM or SIGHUP sends SIGTERM to every worker, waits --" + graceFlag +
		", kills what is left and exits 0."
	cmd.Example = "  " + version.Name + " " + queueName + "\n" +
		"  " + version.Name + " " + queueName + " default mail\n" +
		"  " + version.Name + " " + queueName + " --" + queuesFlag + " default,mail --" + maxFlag + " 3"
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return flags.run(cmd, env, args) }

	flags.register(cmd.Flags())

	return cmd
}

func driversWith(mode scaling.Mode) string {
	drivers := queue.DriversWith(mode)

	names := make([]string, len(drivers))
	for i, driver := range drivers {
		names[i] = string(driver)
	}

	return strings.Join(names, ", ")
}

func newQueueFlags() *queueFlags {
	flags := new(queueFlags)
	flags.group = devconfig.DefaultGroup()
	flags.adHoc = groupFlags(&flags.group)

	return flags
}

func groupFlags(group *devconfig.Group) []groupFlag {
	settings := devconfig.GroupSettings(group)

	flags := make([]groupFlag, len(settings))
	for i, setting := range settings {
		flags[i] = groupFlag{GroupSetting: setting, name: strings.ReplaceAll(setting.Key, settingWordSep, flagWordSep)}
	}

	return flags
}

func flagList(flags []groupFlag) string {
	names := make([]string, len(flags))
	for i, flag := range flags {
		names[i] = "--" + flag.name
	}

	return strings.Join(names, ", ")
}

func (f *queueFlags) register(flags *pflag.FlagSet) {
	for _, flag := range f.adHoc {
		registered := flags.VarPF(flag.Value, flag.name, "", adHocUsage+flagUsage(flag.Description))
		if flag.Value.IsBool() {
			registered.NoOptDefVal = strconv.FormatBool(true)
		}
	}

	flags.StringVar(
		&f.connection,
		connectionFlag,
		"",
		"the queue connection; default: queue.connection of "+devconfig.FileName+
			", else the app's "+queue.DefaultConnectionKey,
	)
	f.noWatch.register(flags, "do not drain workers on code changes")
	flags.BoolVar(&f.noWake, noWakeFlag, false,
		"poll on the group's interval instead of starting workers as Redis announces pushes")
	flags.DurationVar(&f.grace, graceFlag, queueGrace, "how long shutdown waits after SIGTERM before SIGKILL")
}

func flagUsage(description string) string {
	sentence := strings.TrimSuffix(description, ".")

	return strings.ToLower(sentence[:1]) + sentence[1:]
}

func (f *queueFlags) run(cmd *cobra.Command, env *Env, args []string) error {
	if f.grace < 0 {
		return usageError(cmd, errNegativeGrace)
	}

	given := f.adHocGiven(cmd.Flags())
	if len(given) > 0 && len(args) > 0 {
		return usageError(cmd, fmt.Errorf("%w: %s", errGroupsAndAdHoc, flagList(given)))
	}

	app, err := env.loadApp()
	if err != nil {
		return err
	}

	plan, err := f.plan(cmd, env, app, args)
	if err != nil {
		return err
	}

	return runPart(
		cmd.Context(),
		env,
		partRun{root: app.root, command: queueName, watching: f.noWatch.of(app), part: plan.part()},
	)
}

func (f *queueFlags) adHocGiven(flags *pflag.FlagSet) []groupFlag {
	return slices.DeleteFunc(slices.Clone(f.adHoc), func(flag groupFlag) bool { return !flags.Changed(flag.name) })
}

func (f *queueFlags) plan(cmd *cobra.Command, env *Env, app loadedApp, args []string) (queuePlan, error) {
	if len(f.adHocGiven(cmd.Flags())) > 0 {
		return f.planAdHoc(cmd, env, app)
	}

	return f.planGroups(env, app, args)
}

func (f *queueFlags) planGroups(env *Env, app loadedApp, args []string) (queuePlan, error) {
	cfg, err := app.queueConfig()
	if err != nil {
		return queuePlan{}, err
	}

	named, err := selectGroups(args, cfg)
	if err != nil {
		return queuePlan{}, err
	}

	return planQueue(env, app, cfg, f.request(cfg, named))
}

func (f *queueFlags) planAdHoc(cmd *cobra.Command, env *Env, app loadedApp) (queuePlan, error) {
	cfg, err := app.queueConfig()
	if err != nil {
		return queuePlan{}, err
	}

	group, err := f.group.WithQueuesFrom(queue.AppFileReader(app.project))
	if err != nil {
		return queuePlan{}, flagError(cmd, err, f.adHocPointers())
	}

	named := []namedGroup{{name: adHocGroup, cfg: group}}

	plan, err := planQueue(env, app, cfg, f.request(cfg, named))
	if err != nil {
		return queuePlan{}, flagError(cmd, err, f.adHocPointers())
	}

	return plan, nil
}

func (f *queueFlags) request(cfg devconfig.Queue, named []namedGroup) queueRequest {
	return queueRequest{
		connection: f.connection,
		groups:     named,
		parts:      nil,
		grace:      f.grace,
		wake:       cfg.Wake && !f.noWake,
	}
}

func (f *queueFlags) adHocPointers() map[string]string {
	pointers := make(map[string]string, len(f.adHoc))
	for _, flag := range f.adHoc {
		pointers[flag.Pointer()] = flag.name
	}

	return pointers
}
