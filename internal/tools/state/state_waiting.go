package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/stubbedev/laraveld/internal/beanstalk"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/resp"
)

// jobPosition is a place in the waiting jobs of some queues: in the one with
// index Queue, after the job After, which is an ID in a database and how many
// jobs precede the place in a Redis list.
type jobPosition struct {
	Queue int64 `json:"queue"`
	After int64 `json:"after"`
}

// waitingJob is a waiting job as the tool shows it and the place after it.
type waitingJob struct {
	shown map[string]any
	after jobPosition
}

// waitingRead asks for up to limit waiting jobs of the queues names of conn,
// from the place from on.
type waitingRead struct {
	proj  *laravel.Project
	conn  queue.Connection
	names []string
	from  jobPosition
	limit int
}

// remaining are the queues with jobs from the place from on.
func (r waitingRead) remaining() []string { return r.names[min(r.from.Queue, int64(len(r.names))):] }

// waitingReaders reads the waiting jobs of every queue driver that can list
// them without taking them.
//
//nolint:gochecknoglobals // the driver table waitingJobs looks up
var waitingReaders = map[queue.Driver]func(context.Context, waitingRead) ([]waitingJob, error){
	queue.DriverRedis:      waitingInRedis,
	queue.DriverDatabase:   waitingInDatabase,
	queue.DriverBeanstalkd: waitingInBeanstalkd,
}

func waitingJobs(ctx context.Context, read waitingRead) ([]waitingJob, error) {
	list, ok := waitingReaders[read.conn.Driver()]
	if !ok {
		return nil, fmt.Errorf("%w %q", errNoQueueSample, read.conn.Driver())
	}

	return list(ctx, read)
}

// waitingInDatabase is the jobs of a database queue's table, by queue and ID.
func waitingInDatabase(ctx context.Context, read waitingRead) ([]waitingJob, error) {
	read.names = slices.Compact(slices.Sorted(slices.Values(read.names)))
	if len(read.remaining()) == 0 {
		return nil, nil
	}

	sqlDB, table, err := openTable(ctx, read.proj, read.conn.DatabaseConnection(), read.conn.JobsTable())
	if err != nil {
		return nil, err
	}
	defer func() { _ = sqlDB.Close() }()

	query, args := waitingQuery(sqlDB.Driver, table, read)

	res, err := dbconn.Query(ctx, sqlDB, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the jobs in %s: %w", table, err)
	}

	jobs := make([]waitingJob, 0, len(res.Values))

	for _, row := range rowsToMaps(res) {
		at := jobPosition{Queue: dbconn.Integer(row[queueIndexColumn]), After: idOf(row)}

		delete(row, queueIndexColumn)

		jobs = append(jobs, waitingJob{shown: row, after: at})
	}

	slices.SortFunc(jobs, func(a, b waitingJob) int {
		return cmp.Or(cmp.Compare(a.after.Queue, b.after.Queue), cmp.Compare(a.after.After, b.after.After))
	})

	return jobs, nil
}

// queueIndexColumn is the column of waitingQuery with the index of the queue a
// row is of.
const queueIndexColumn = "laraveld_queue_index"

// waitingQuery is the statement and arguments that read, of each of read's
// remaining queues, as many jobs as read may return. Each queue is its own
// UNION ALL branch with an equality on queue and no reserved_at, so every
// branch seeks in Laravel's index on queue, or on queue and reserved_at, which
// ends in the ID, and stops at its limit.
func waitingQuery(driver dbconn.Driver, table string, read waitingRead) (string, []any) {
	const argsPerQueue = 2

	names := read.remaining()
	branches := make([]string, len(names))
	args := make([]any, 0, len(names)*argsPerQueue)
	idColumn, reserved := driver.QuoteIdent(jobIDColumn), driver.QuoteIdent(jobReservedColumn)
	after := read.from.After

	for slot, name := range names {
		index := strconv.FormatInt(read.from.Queue+int64(slot), 10)
		// Every column: Laravel's own table, whose columns vary by version.
		//nolint:unqueryvet // openTable validated table; the full row is what the state tool shows
		branches[slot] = "SELECT * FROM (SELECT " + index + " AS " + queueIndexColumn + ", jobs_table.* FROM " +
			table + " AS jobs_table WHERE " + driver.QuoteIdent(jobQueueColumn) + " = ? AND " + reserved +
			" IS NULL AND " + idColumn + " > ? ORDER BY " + idColumn + " LIMIT " +
			strconv.Itoa(read.limit) + ") AS queue_" + index

		args = append(args, name, after)
		after = 0
	}

	return driver.Rebind(strings.Join(branches, " UNION ALL ")), args
}

// waitingInRedis is the ready list of each redis queue, read in as few
// transactions as the store allows.
func waitingInRedis(ctx context.Context, read waitingRead) ([]waitingJob, error) {
	store, keys, err := read.conn.OpenRedis(read.proj)
	if err != nil {
		return nil, fmt.Errorf("the queue's redis: %w", err)
	}
	defer func() { _ = store.Close() }()

	names := read.remaining()
	cmds := make([][]string, len(names))
	starts := make([]int64, len(names))

	for slot, name := range names {
		if slot == 0 {
			starts[slot] = read.from.After
		}

		cmds[slot] = []string{
			resp.CommandLRange, keys.List(name),
			strconv.FormatInt(starts[slot], 10), strconv.FormatInt(starts[slot]+int64(read.limit)-1, 10),
		}
	}

	replies, err := store.Transact(ctx, cmds)
	if err != nil {
		return nil, fmt.Errorf("read the queue heads: %w", err)
	}

	var jobs []waitingJob

	for slot, reply := range replies {
		items, isList := reply.([]any)
		if !isList {
			return nil, fmt.Errorf("%w: %s %s replied %v", errQueueHead, resp.CommandLRange, cmds[slot][1], reply)
		}

		for offset, item := range items {
			jobs = append(jobs, waitingJob{
				shown: map[string]any{jobQueueColumn: names[slot], jobPayloadColumn: item},
				after: jobPosition{Queue: read.from.Queue + int64(slot), After: starts[slot] + int64(offset) + 1},
			})
		}
	}

	return jobs[:min(len(jobs), read.limit)], nil
}

// waitingInBeanstalkd is the job at the head of each beanstalkd queue's ready
// jobs, all it shows without taking them, peeked in one pipelined round trip.
func waitingInBeanstalkd(ctx context.Context, read waitingRead) ([]waitingJob, error) {
	addr, err := read.conn.BeanstalkdAddr()
	if err != nil {
		return nil, fmt.Errorf("locate the queue's beanstalkd: %w", err)
	}

	client, err := beanstalk.Dial(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("connect to the queue's beanstalkd: %w", err)
	}
	defer func() { _ = client.Close() }()

	heads, err := client.PeekReady(ctx, read.remaining())
	if err != nil {
		return nil, fmt.Errorf("read the queue heads: %w", err)
	}

	jobs := make([]waitingJob, len(heads))
	for i, head := range heads {
		jobs[i] = waitingJob{
			shown: map[string]any{jobQueueColumn: head.Tube, jobPayloadColumn: string(head.Body)},
			after: jobPosition{Queue: int64(slices.Index(read.names, head.Tube)) + 1, After: 0},
		}
	}

	return jobs, nil
}

// decodePayload is row with its JSON payload as a nested object.
func decodePayload(row map[string]any) any {
	if payload, ok := row[jobPayloadColumn]; ok {
		row[jobPayloadColumn] = loosejson.Decode(fmt.Sprint(payload))
	}

	return row
}

// idOf is the ID of a row of one of Laravel's job tables.
func idOf(row map[string]any) int64 { return dbconn.Integer(row[jobIDColumn]) }
