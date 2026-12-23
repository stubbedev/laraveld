package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/stubbedev/storm/orm"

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
	Queue uint64 `json:"queue"`
	After uint64 `json:"after"`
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
	limit uint32
}

// remaining are the queues with jobs from the place from on.
func (r waitingRead) remaining() []string { return r.names[min(r.from.Queue, uint64(len(r.names))):] }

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

	res, err := sqlDB.Select(ctx, waitingQuery(table, read))
	if err != nil {
		return nil, fmt.Errorf("read the jobs in %s: %w", table, err)
	}

	jobs := make([]waitingJob, 0, len(res.Values))

	for _, row := range rowsToMaps(res) {
		at := jobPosition{Queue: dbconn.Unsigned(row[queueIndexColumn]), After: idOf(row)}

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

// waitingQuery reads, of each of read's remaining queues, as many jobs as read
// may return. Each queue is its own UNION ALL branch with an equality on queue
// and no reserved_at, so every branch seeks in Laravel's index on queue, or on
// queue and reserved_at, which ends in the ID, and stops at its limit. A limit
// on the first query of a union would hold for all of it, so that one is empty.
func waitingQuery(table string, read waitingRead) orm.RowQuery {
	jobs := queue.JobsNamed(table)
	branch := func(index uint64) orm.RowQuery {
		return orm.FromTable(jobs).SelectCols(
			jobs.ID, jobs.Queue, jobs.Payload, jobs.Attempts, jobs.ReservedAt, jobs.AvailableAt, jobs.CreatedAt,
			orm.Val[queue.Job](strconv.FormatUint(index, 10)).As(queueIndexColumn),
		)
	}

	query := branch(read.from.Queue).WhereIn(jobs.ID.Name())
	after := read.from.After

	for slot, name := range read.remaining() {
		query = query.UnionAll(branch(read.from.Queue+uint64(slot)).
			WhereCond(jobs.Queue.Eq(name), jobs.ReservedAt.IsNull(), jobs.ID.Gt(after)).
			OrderByCol(jobs.ID).
			Limit(int(read.limit)))
		after = 0
	}

	return query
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
	starts := make([]uint64, len(names))

	for slot, name := range names {
		if slot == 0 {
			starts[slot] = read.from.After
		}

		cmds[slot] = []string{
			resp.CommandLRange, keys.List(name),
			strconv.FormatUint(starts[slot], 10), strconv.FormatUint(starts[slot]+uint64(read.limit)-1, 10),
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
				after: jobPosition{Queue: read.from.Queue + uint64(slot), After: starts[slot] + uint64(offset) + 1},
			})
		}
	}

	return jobs[:min(len(jobs), int(read.limit))], nil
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
			after: jobPosition{Queue: uint64(len(read.names[:slices.Index(read.names, head.Tube)+1])), After: 0},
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
func idOf(row map[string]any) uint64 { return dbconn.Unsigned(row[jobIDColumn]) }
