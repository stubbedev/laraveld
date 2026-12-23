package state

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/beanstalk"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/loosejson"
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

// queueReader reads the queues of proj as of now, which decides which delayed
// jobs are due.
type queueReader struct {
	proj *laravel.Project
	now  time.Time
}

func stateQueue(ctx context.Context, reader queueReader, args stateArgs) map[string]any {
	name := queue.ConnectionName(reader.proj, args.Connection)
	out := map[string]any{laravel.ConnectionKey: name}

	resolved, err := queue.Resolve(reader.proj, name)
	if err != nil {
		out[stateKeyConnectionError] = err.Error()
	} else {
		maps.Copy(out, reader.routes(ctx, resolved, args.Queue))
	}

	maps.Copy(out, stateFailedJobs(ctx, reader.proj))

	return out
}

// routes is the state of the one connection resolved runs on, or,
// when resolved stands for several, its driver and the state of each.
func (r queueReader) routes(ctx context.Context, resolved queue.Resolved, arg string) map[string]any {
	routes := make([]map[string]any, len(resolved.Routes()))
	for i, route := range resolved.Routes() {
		routes[i] = r.route(ctx, route, arg)
	}

	if !resolved.Expanded() {
		return routes[0]
	}

	return map[string]any{laravel.DriverKey: resolved.Driver(), stateKeyConnections: routes}
}

// route is the driver of route, how laraveld runs its workers and,
// when laraveld reads its backlog, the depths and first waiting jobs of the
// queues named in arg.
func (r queueReader) route(ctx context.Context, route queue.Route, arg string) map[string]any {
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

	maps.Copy(out, r.jobs(ctx, probed, arg))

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

// jobs is the depths and the first waiting jobs of the queues named
// in arg, comma-separated; of the connection's own queue when arg names none.
func (r queueReader) jobs(ctx context.Context, probed queue.Probed, arg string) map[string]any {
	conn := probed.Connection()
	names := queueNames(arg, conn.Queue())
	out := map[string]any{}

	depths, err := r.depths(ctx, probed, names)
	if err != nil {
		out[stateKeyDepthsError] = err.Error()
	} else {
		out[stateKeyQueues] = depths
	}

	sample, err := queueSample(ctx, r.proj, conn, names)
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

// depths is the pending, reserved and delayed counts of each queue.
func (r queueReader) depths(ctx context.Context, conn queue.Probed, names []string) ([]queue.Depth, error) {
	probe, err := queue.NewProbe(ctx, r.proj, conn)
	if err != nil {
		return nil, fmt.Errorf("open the queue probe: %w", err)
	}
	defer func() { _ = probe.Close() }()

	depths, err := probe.Depths(ctx, names, r.now)
	if err != nil {
		return nil, fmt.Errorf("read the queue depths: %w", err)
	}

	return depths, nil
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
				map[string]any{jobQueueColumn: names[idx], jobPayloadColumn: loosejson.Decode(fmt.Sprint(item))},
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
			map[string]any{jobQueueColumn: job.Tube, jobPayloadColumn: loosejson.Decode(string(job.Body))},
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
			m[jobPayloadColumn] = loosejson.Decode(fmt.Sprint(pv))
		}
	}

	return rows
}
