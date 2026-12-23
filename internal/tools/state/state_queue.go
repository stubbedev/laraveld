package state

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/queue"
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

func stateQueue(ctx context.Context, reader queueReader, args stateArgs) (listing, error) {
	from, err := mcptool.Resume(args.Paging, jobPosition{Queue: 0, After: 0})
	if err != nil {
		return listing{}, fmt.Errorf("resume the jobs: %w", err)
	}

	name := queue.ConnectionName(reader.proj, args.Connection)
	list := unlisted(map[string]any{})

	resolved, err := queue.Resolve(reader.proj, name)
	if err != nil {
		list.answer[stateKeyConnectionError] = err.Error()
	} else {
		list = reader.routes(ctx, resolved, jobList{queues: args.Queue, from: from, limit: args.Limit})
	}

	if _, named := list.answer[laravel.ConnectionKey]; !named {
		list.answer[laravel.ConnectionKey] = name
	}

	latest, err := stateFailedJobs(ctx, reader.proj, latestFailed, stateLatestFailed)
	if err != nil {
		list.answer[stateKeyFailedError] = err.Error()
	} else {
		maps.Copy(list.answer, latest.showing(latest.rows))
	}

	return list, nil
}

// jobList selects waiting jobs: up to limit of the comma-separated queues,
// from the place from on.
type jobList struct {
	queues string
	from   jobPosition
	limit  uint32
}

// routes is the state of the one connection resolved runs on, or,
// when resolved stands for several, its driver and the state of each.
func (r queueReader) routes(ctx context.Context, resolved queue.Resolved, jobs jobList) listing {
	if !resolved.Expanded() {
		return r.route(ctx, resolved.Routes()[0], jobs)
	}

	routes := make([]map[string]any, len(resolved.Routes()))

	for i, route := range resolved.Routes() {
		list := r.route(ctx, route, jobs)
		routes[i] = list.showing(list.rows)
	}

	return unlisted(map[string]any{laravel.DriverKey: resolved.Driver(), stateKeyConnections: routes})
}

// route is the driver of route, how laraveld runs its workers and,
// when laraveld reads its backlog, the depths and waiting jobs of the queues
// jobs names.
func (r queueReader) route(ctx context.Context, route queue.Route, jobs jobList) listing {
	out := map[string]any{
		laravel.ConnectionKey: route.Connection,
		laravel.DriverKey:     route.Driver,
		stateKeyScaling:       route.Scaling,
	}

	probed, ok := route.Probed()
	if !ok {
		out[keyNote] = route.Note()

		return unlisted(out)
	}

	return r.jobs(ctx, probed, jobs, out)
}

// latestFailed is the position of the failed jobs that starts at the latest.
const latestFailed uint64 = 0

// stateFailed is the failed jobs, a page of them after args' cursor.
func stateFailed(ctx context.Context, proj *laravel.Project, args stateArgs) (listing, error) {
	before, err := mcptool.Resume(args.Paging, latestFailed)
	if err != nil {
		return listing{}, fmt.Errorf("resume the failed jobs: %w", err)
	}

	return stateFailedJobs(ctx, proj, before, args.Limit)
}

// stateFailedJobs is the count of the failed jobs, up to
// stateFailedCountLimit, and the latest limit of them before the ID before.
func stateFailedJobs(ctx context.Context, proj *laravel.Project, before uint64, limit uint32) (listing, error) {
	read, err := failedJobsRead(proj.ConfigMap(failedJobsConfigKey), before, limit+1)
	if err != nil {
		return listing{}, err
	}

	sqlDB, table, err := openTable(ctx, proj, read.conn, read.table)
	if err != nil {
		return listing{}, err
	}
	defer func() { _ = sqlDB.Close() }()

	count, err := sqlDB.CountUpTo(
		ctx,
		stateFailedCountLimit,
		read.keys(table),
	)
	if err != nil {
		return listing{}, fmt.Errorf("count the failed jobs in %s: %w", table, err)
	}

	res, err := sampleRows(ctx, sqlDB, table, read)
	if err != nil {
		return listing{}, err
	}

	return listed(
		map[string]any{stateKeyFailed: count.Rows, stateKeyFailedCapped: count.Capped},
		stateKeyFailedSample, rowsToMaps(res), limit, decodePayload,
		func(row map[string]any) any { return idOf(row) },
	), nil
}

// failedJobsRead is the read of the table Laravel's queue.failer keeps failed
// jobs in, picked from the queue.failed config the way
// QueueServiceProvider::registerFailedJobServices picks its provider: none for
// the null, file and dynamodb drivers, else the database table queue.failed
// names, on its database connection (the default one when unset). It reads up
// to limit jobs, the latest first, before the ID before.
func failedJobsRead(config map[string]any, before uint64, limit uint32) (tableRead, error) {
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
		read := tableRead{
			conn:  laravel.PHPString(config[keyDatabase]),
			table: table,
			oneOf: nil,
			order: sortKey{col: jobIDColumn, dir: sortDescending},
			after: nil,
			limit: limit,
		}
		if before != latestFailed {
			read.after = before
		}

		return read, nil
	}
}

// jobs adds to out the depths and the waiting jobs of the queues list names,
// or of the connection's own queue when it names none.
func (r queueReader) jobs(ctx context.Context, probed queue.Probed, list jobList, out map[string]any) listing {
	conn := probed.Connection()
	names := queueNames(list.queues, conn.Queue())

	depths, err := r.depths(ctx, probed, names)
	if err != nil {
		out[stateKeyDepthsError] = err.Error()
	} else {
		out[stateKeyQueues] = depths
	}

	waiting, err := waitingJobs(ctx, waitingRead{
		proj: r.proj, conn: conn, names: names, from: list.from, limit: list.limit + 1,
	})
	if err != nil {
		out[stateKeySampleError] = err.Error()

		return unlisted(out)
	}

	return listed(out, stateKeySample, waiting, list.limit,
		func(job waitingJob) any { return decodePayload(job.shown) },
		func(job waitingJob) any { return job.after })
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
