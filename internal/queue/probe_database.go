package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/stubbedev/storm/orm"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

const (
	// defaultJobsTable is the table Laravel's database queue uses when the
	// connection names none.
	defaultJobsTable = "jobs"
)

// DatabaseConnection is the database connection a database queue's table
// lives on; empty means the app's default connection.
func (c Connection) DatabaseConnection() string {
	return laravel.PHPString(c.config[laravel.ConnectionKey])
}

// JobsTable is a database queue's table, without the connection's prefix.
func (c Connection) JobsTable() string {
	return cmp.Or(laravel.PHPString(c.config[laravel.TableKey]), defaultJobsTable)
}

// queryCloser is the slice of a database handle the probe uses.
type queryCloser interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	Close() error
}

// databaseProbe counts the rows of Laravel's jobs table. Times are unix
// seconds, as Laravel stores available_at and reserved_at.
type databaseProbe struct {
	db     queryCloser
	driver dbconn.Driver
	table  string
	cut    cutoffs
}

func openDatabaseProbe(ctx context.Context, p *laravel.Project, conn Connection) (*databaseProbe, error) {
	handle, err := dbconn.Open(ctx, p, conn.DatabaseConnection())
	if err != nil {
		return nil, fmt.Errorf("open queue database: %w", err)
	}

	table := handle.Prefix + conn.JobsTable()

	return &databaseProbe{db: handle, driver: handle.Driver, table: table, cut: conn.cut}, nil
}

// Depths counts every queue in one statement, each queue an equality lookup
// on Laravel's jobs_queue_index on (queue).
func (d *databaseProbe) Depths(ctx context.Context, queues []string, now time.Time) ([]Depth, error) {
	if len(queues) == 0 {
		return []Depth{}, nil
	}

	query, args, err := d.driver.SQL(depthQuery(d.table, queues, d.cut, now))
	if err != nil {
		return nil, fmt.Errorf("count jobs in %s: %w", d.table, err)
	}

	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("count jobs in %s: %w", d.table, err)
	}

	counts, err := scanDepths(rows)
	if err != nil {
		return nil, fmt.Errorf("count jobs in %s: %w", d.table, err)
	}

	return depthsInOrder(queues, counts), nil
}

// Close closes the database handle.
func (d *databaseProbe) Close() error {
	err := d.db.Close()
	if err != nil {
		return fmt.Errorf("close queue database: %w", err)
	}

	return nil
}

// jobState is what a job counts as in a queue's Depth.
type jobState string

const (
	jobPending  jobState = "pending"
	jobReserved jobState = "reserved"
	jobDelayed  jobState = "delayed"
)

// jobStates is how many states a job can count as.
const jobStates = 3

// depthQuery counts, per queue and state, the rows a worker could take now
// (available and due, or reserved at or before expiredBy), the rows reserved
// after liveAfter, and the available rows not due yet. Each count is its own
// UNION ALL branch with an equality on queue, so every branch reads only its
// queue's rows through jobs_queue_index.
func depthQuery(table string, queues []string, cut cutoffs, now time.Time) orm.RowQuery {
	jobs := JobsNamed(table)
	available := jobs.ReservedAt.IsNull()

	count := func(queue string, state jobState, counted orm.Cond[Job]) orm.RowQuery {
		return orm.FromTable(jobs).
			SelectCols(
				orm.Val[Job](queue).As("queue"),
				orm.Val[Job](string(state)).As("state"),
				orm.Count[Job]().As("jobs"),
			).
			WhereCond(orm.And(jobs.Queue.Eq(queue), counted))
	}

	counts := make([]orm.RowQuery, 0, len(queues)*jobStates)

	for _, queue := range queues {
		counts = append(counts,
			count(queue, jobPending, orm.Or(
				orm.And(available, jobs.AvailableAt.Lte(now.Unix())),
				jobs.ReservedAt.Lte(cut.expiredBy(now)),
			)),
			count(queue, jobReserved, jobs.ReservedAt.Gt(cut.liveAfter(now))),
			count(queue, jobDelayed, orm.And(available, jobs.AvailableAt.Gt(now.Unix()))),
		)
	}

	query := counts[0]
	for _, other := range counts[1:] {
		query = query.UnionAll(other)
	}

	return query
}

func scanDepths(rows *sql.Rows) (map[string]Depth, error) {
	counts, err := readDepths(rows)
	closeErr := rows.Close()

	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}

	return counts, nil
}

var errJobState = errors.New("the depth query counted an unknown state")

func readDepths(rows *sql.Rows) (map[string]Depth, error) {
	counts := map[string]Depth{}

	for rows.Next() {
		var (
			queue string
			state jobState
			jobs  int64
		)

		err := rows.Scan(&queue, &state, &jobs)
		if err != nil {
			return nil, fmt.Errorf("scan queue depth: %w", err)
		}

		depth := counts[queue]
		depth.Queue = queue

		switch state {
		case jobPending:
			depth.Pending = jobs
		case jobReserved:
			depth.Reserved = jobs
		case jobDelayed:
			depth.Delayed = jobs
		default:
			return nil, fmt.Errorf("%w %q", errJobState, state)
		}

		counts[queue] = depth
	}

	err := rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read queue depths: %w", err)
	}

	return counts, nil
}
