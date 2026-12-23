package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/stubbedev/laraveld/internal/beanstalk"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/resp"
)

// failedDriver is a queue.failed.driver value: the provider Laravel's
// queue.failer stores failed jobs with.
type failedDriver string

// The queue.failed drivers QueueServiceProvider tells apart.
const (
	failedDatabaseUUIDs failedDriver = "database-uuids"
	failedFile          failedDriver = "file"
	failedDynamoDB      failedDriver = "dynamodb"
	failedNull          failedDriver = "null"
)

func stateQueue(ctx context.Context, proj *laravel.Project, args map[string]any) (toolResult, error) {
	name := queue.ConnectionName(proj, argString(args, laravel.ConnectionKey))
	out := map[string]any{laravel.ConnectionKey: name}

	resolved, err := queue.Resolve(proj, name)
	if err != nil {
		out[stateKeyConnectionError] = err.Error()
	} else {
		maps.Copy(out, stateQueueRoutes(ctx, proj, resolved, argString(args, stateArgQueue)))
	}

	maps.Copy(out, stateFailedJobs(ctx, proj))

	return jsonResult(ctx, out), nil
}

// stateQueueRoutes is the state of the one connection resolved runs on, or,
// when resolved stands for several, its driver and the state of each.
func stateQueueRoutes(ctx context.Context, proj *laravel.Project, resolved queue.Resolved, arg string) map[string]any {
	routes := make([]map[string]any, len(resolved.Routes()))
	for i, route := range resolved.Routes() {
		routes[i] = stateQueueRoute(ctx, proj, route, arg)
	}

	if !resolved.Expanded() {
		return routes[0]
	}

	return map[string]any{laravel.DriverKey: resolved.Driver(), stateKeyConnections: routes}
}

// stateQueueRoute is the driver of route, how laraveld runs its workers and,
// when laraveld reads its backlog, the depths and first waiting jobs of the
// queues named in arg.
func stateQueueRoute(ctx context.Context, proj *laravel.Project, route queue.Route, arg string) map[string]any {
	out := map[string]any{
		laravel.ConnectionKey: route.Connection,
		laravel.DriverKey:     route.Driver,
		stateKeyScaling:       route.Scaling,
	}

	probed, ok := route.Probed()
	if !ok {
		out[keyNote] = route.Note()

		return out
	}

	maps.Copy(out, stateQueueJobs(ctx, proj, probed, arg))

	return out
}

// stateFailedJobs is the count, up to stateFailedCountLimit, and the latest of
// the failed jobs.
func stateFailedJobs(ctx context.Context, proj *laravel.Project) map[string]any {
	read, err := failedJobsRead(proj.ConfigMap(failedJobsConfigKey))
	if err != nil {
		return map[string]any{stateKeyFailedError: err.Error()}
	}

	sqlDB, table, err := openTable(ctx, proj, read)
	if err != nil {
		return map[string]any{stateKeyFailedError: err.Error()}
	}
	defer func() { _ = sqlDB.Close() }()

	count, err := countRows(ctx, sqlDB, table, read.order, stateFailedCountLimit)
	if err != nil {
		return map[string]any{stateKeyFailedError: err.Error()}
	}

	res, err := sampleRows(ctx, sqlDB, table, read)
	if err != nil {
		return map[string]any{stateKeyFailedError: err.Error()}
	}

	return map[string]any{
		stateKeyFailed:       count.rows,
		stateKeyFailedCapped: count.capped,
		stateKeyFailedSample: decodePayloads(rowsToMaps(res), stateQueueSampleSize),
	}
}

// failedJobsRead is the read of the table Laravel's queue.failer keeps failed
// jobs in, picked from the queue.failed config the way
// QueueServiceProvider::registerFailedJobServices picks its provider: none for
// the null, file and dynamodb drivers, else the database table queue.failed
// names, on its database connection (the default one when unset).
func failedJobsRead(config map[string]any) (tableRead, error) {
	rawDriver, hasDriver := config[laravel.DriverKey]
	driver := failedDriver(laravel.PHPString(rawDriver))
	table := laravel.PHPString(config[laravel.TableKey])

	switch {
	case hasDriver && (rawDriver == nil || driver == failedNull), driver == failedFile, driver == failedDynamoDB:
		return tableRead{}, fmt.Errorf("%w: %s.%s is %q",
			errFailedNotInDatabase, failedJobsConfigKey, laravel.DriverKey, cmp.Or(driver, failedNull))
	case table == "" && driver == failedDatabaseUUIDs:
		return tableRead{}, fmt.Errorf(
			"%s.%s is %q: %w",
			failedJobsConfigKey,
			laravel.DriverKey,
			driver,
			errFailedNoTable,
		)
	case table == "":
		return tableRead{}, fmt.Errorf(
			"%w: %s.%s is not set",
			errFailedNotInDatabase,
			failedJobsConfigKey,
			laravel.TableKey,
		)
	default:
		return tableRead{
			conn:   laravel.PHPString(config[keyDatabase]),
			table:  table,
			filter: nil,
			order:  sortKey{col: jobIDColumn, dir: sortDescending},
			limit:  stateQueueSampleSize,
		}, nil
	}
}

// stateQueueJobs is the depths and the first waiting jobs of the queues named
// in arg, comma-separated; of the connection's own queue when arg names none.
func stateQueueJobs(ctx context.Context, proj *laravel.Project, probed queue.Probed, arg string) map[string]any {
	conn := probed.Connection()
	names := queueNames(arg, conn.Queue())
	out := map[string]any{}

	depths, err := queueDepths(ctx, proj, probed, names)
	if err != nil {
		out[stateKeyDepthsError] = err.Error()
	} else {
		out[stateKeyQueues] = depths
	}

	sample, err := queueSample(ctx, proj, conn, names)
	if err != nil {
		out[stateKeySampleError] = err.Error()
	} else {
		out[stateKeySample] = sample
	}

	return out
}

// queueNames splits the comma-separated queue argument, defaulting to
// fallback.
func queueNames(arg, fallback string) []string {
	var names []string

	for name := range strings.SplitSeq(arg, ",") {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			names = append(names, trimmed)
		}
	}

	if len(names) == 0 {
		return []string{fallback}
	}

	return names
}

// probeDepths reads the depths of queues through probe at the call's now,
// which decides which delayed jobs are due.
func probeDepths(ctx context.Context, probe queue.Probe, queues []string) ([]queue.Depth, error) {
	now, err := toolNow(ctx)
	if err != nil {
		return nil, err
	}

	depths, err := probe.Depths(ctx, queues, now)
	if err != nil {
		return nil, fmt.Errorf("read the queue depths: %w", err)
	}

	return depths, nil
}

// queueDepths is the pending, reserved and delayed counts of each queue.
func queueDepths(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Probed,
	names []string,
) ([]queue.Depth, error) {
	probe, err := queue.NewProbe(ctx, proj, conn)
	if err != nil {
		return nil, fmt.Errorf("open the queue probe: %w", err)
	}
	defer func() { _ = probe.Close() }()

	return probeDepths(ctx, probe, names)
}

// queueSampler reads the first waiting jobs of a connection's queues.
type queueSampler func(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error)

// queueSamplers is the sampler of every queue driver the state tool lists
// waiting jobs of.
//
//nolint:gochecknoglobals // the driver table queueSample looks up
var queueSamplers = map[queue.Driver]queueSampler{
	queue.DriverRedis:      queueSampleRedis,
	queue.DriverDatabase:   queueSampleDatabase,
	queue.DriverBeanstalkd: queueSampleBeanstalkd,
}

// queueSample is the first waiting jobs of the queues.
func queueSample(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	sample, ok := queueSamplers[conn.Driver()]
	if !ok {
		return nil, fmt.Errorf("%w %q", errNoQueueSample, conn.Driver())
	}

	return sample(ctx, proj, conn, names)
}

// queueSampleDatabase is the first jobs of a database queue's table.
func queueSampleDatabase(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	res, err := readTable(ctx, proj, tableRead{
		conn:   conn.DatabaseConnection(),
		table:  conn.JobsTable(),
		filter: &tableFilter{col: jobQueueColumn, vals: names},
		order:  sortKey{col: jobIDColumn, dir: sortAscending},
		limit:  stateQueueSampleSize,
	})
	if err != nil {
		return nil, err
	}

	return decodePayloads(rowsToMaps(res), stateQueueSampleSize), nil
}

// queueSampleRedis is the head of each redis queue's ready list, read in as
// few transactions as the store allows.
func queueSampleRedis(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	store, keys, err := conn.OpenRedis(proj)
	if err != nil {
		return nil, fmt.Errorf("the queue's redis: %w", err)
	}
	defer func() { _ = store.Close() }()

	last := strconv.Itoa(stateQueueSampleSize - 1)

	cmds := make([][]string, len(names))
	for i, name := range names {
		cmds[i] = []string{resp.CommandLRange, keys.List(name), "0", last}
	}

	replies, err := store.Transact(ctx, cmds)
	if err != nil {
		return nil, fmt.Errorf("read the queue heads: %w", err)
	}

	sample := make([]map[string]any, 0, stateQueueSampleSize)

	for idx, reply := range replies {
		items, isList := reply.([]any)
		if !isList {
			return nil, fmt.Errorf("%w: %s %s replied %v", errQueueHead, resp.CommandLRange, cmds[idx][1], reply)
		}

		for _, item := range items {
			sample = append(
				sample,
				map[string]any{jobQueueColumn: names[idx], jobPayloadColumn: decodeMaybe(fmt.Sprint(item))},
			)
		}
	}

	return sample[:min(len(sample), stateQueueSampleSize)], nil
}

// queueSampleBeanstalkd is the job at the head of each beanstalkd queue's
// ready jobs, peeked in one pipelined round trip.
func queueSampleBeanstalkd(
	ctx context.Context,
	_ *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	addr, err := conn.BeanstalkdAddr()
	if err != nil {
		return nil, fmt.Errorf("locate the queue's beanstalkd: %w", err)
	}

	client, err := beanstalk.Dial(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("connect to the queue's beanstalkd: %w", err)
	}
	defer func() { _ = client.Close() }()

	jobs, err := client.PeekReady(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("read the queue heads: %w", err)
	}

	sample := make([]map[string]any, 0, min(len(jobs), stateQueueSampleSize))
	for _, job := range jobs[:min(len(jobs), stateQueueSampleSize)] {
		sample = append(
			sample,
			map[string]any{jobQueueColumn: job.Tube, jobPayloadColumn: decodeMaybe(string(job.Body))},
		)
	}

	return sample, nil
}

// decodePayloads turns each row's JSON `payload` column into a nested object for
// readability, capping the count.
func decodePayloads(rows []map[string]any, limit int) []map[string]any {
	rows = rows[:min(len(rows), limit)]

	for _, m := range rows {
		if pv, ok := m[jobPayloadColumn]; ok {
			m[jobPayloadColumn] = decodeMaybe(fmt.Sprint(pv))
		}
	}

	return rows
}

// decodeMaybe parses raw as JSON when it looks like JSON, else returns it as is.
func decodeMaybe(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw
	}

	var parsed any

	err := json.Unmarshal([]byte(trimmed), &parsed)
	if err == nil {
		return parsed
	}

	return raw
}
