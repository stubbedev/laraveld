package queue

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stubbedev/storm/orm"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

const (
	mysqlDSNEnv = "LARAVELD_TEST_MYSQL_DSN"
	pgsqlDSNEnv = "LARAVELD_TEST_PGSQL_DSN"

	backlogRows       = 100_000
	insertBatchRows   = 5_000
	coldQueues        = 17
	coldQueuePattern  = "cold-%d"
	percent           = 100
	inFlightAge       = 30
	readyOffset       = -60
	delayedOffset     = 600
	planSchemaPattern = "laraveld_plan_%s"

	mysqlCreateJobs = "create table `jobs` (`id` bigint unsigned not null auto_increment primary key, " +
		"`queue` varchar(255) not null, `payload` longtext not null, `attempts` tinyint unsigned not null, " +
		"`reserved_at` int unsigned null, `available_at` int unsigned not null, `created_at` int unsigned not null) " +
		"default character set utf8mb4 collate 'utf8mb4_unicode_ci'"
	mysqlCreateJobsIndex = "alter table `jobs` add index `" + jobsQueueIndex + "`(`queue`)"
	mysqlAnalyzeJobs     = "analyze table `jobs`"
	mysqlExplain         = "EXPLAIN FORMAT=JSON "
	mysqlAccessRef       = "ref"

	pgsqlCreateJobs = `create table "jobs" ("id" bigserial not null primary key, ` +
		`"queue" varchar(255) not null, "payload" text not null, "attempts" smallint not null, ` +
		`"reserved_at" integer null, "available_at" integer not null, "created_at" integer not null)`
	pgsqlCreateJobsIndex = `create index "` + jobsQueueIndex + `" on "jobs" ("queue")`
	pgsqlAnalyzeJobs     = `analyze "jobs"`
	pgsqlExplain         = "EXPLAIN (FORMAT JSON) "
	pgsqlSeqScan         = "Seq Scan"
	pgsqlSort            = "Sort"
)

func testCutoffs() cutoffs {
	return cutoffs{retryAfter: shortRetryAfter * time.Second, staleAfter: staleAfter}
}

func coldQueue(n int) string { return fmt.Sprintf(coldQueuePattern, n) }

func envOrSkip(t *testing.T, name string) string {
	t.Helper()

	value := os.Getenv(name)
	if value == "" {
		t.Skipf("%s is not set", name)
	}

	return value
}

func insertJobs(t *testing.T, conn *sql.Conn, driver dbconn.Driver, jobs []job) {
	t.Helper()

	ctx, name := driver.Bind(t.Context(), conn)

	for batch := range slices.Chunk(jobs, insertBatchRows) {
		rows := make([]map[string]any, len(batch))
		for i, j := range batch {
			rows[i] = map[string]any{
				"queue": j.queue, "payload": "{}", "attempts": 0,
				"reserved_at": j.reservedAt, "available_at": testNow + j.availableAt, "created_at": testNow,
			}
		}

		err := orm.From(defaultJobsTable).On(name).WithContext(ctx).Insert(rows...)
		if err != nil {
			t.Fatalf("insert %d jobs: %v", len(batch), err)
		}
	}
}

func backlogQueue(row int) string {
	switch share := row % percent; {
	case share < 50:
		return testQueue
	case share < 75:
		return testHashTagged
	case share < 90:
		return testOtherQueue
	default:
		return coldQueue(row % coldQueues)
	}
}

func backlog() ([]job, map[string]Depth) {
	jobs := make([]job, 0, backlogRows)
	want := map[string]Depth{}

	for row := range backlogRows {
		queue := backlogQueue(row)
		depth := want[queue]
		depth.Queue = queue

		switch row % 10 {
		case 0:
			jobs = append(jobs, job{queue: queue, reservedAt: testNow - inFlightAge, availableAt: readyOffset})
			depth.Reserved++
		case 1:
			jobs = append(jobs, job{queue: queue, reservedAt: testNow - 2*shortRetryAfter, availableAt: readyOffset})
			depth.Pending++
		case 2, 3:
			jobs = append(jobs, job{queue: queue, reservedAt: nil, availableAt: delayedOffset})
			depth.Delayed++
		default:
			jobs = append(jobs, job{queue: queue, reservedAt: nil, availableAt: readyOffset})
			depth.Pending++
		}

		want[queue] = depth
	}

	return jobs, want
}

// jobStates is how many states a job can count as, each its own lookup.
const jobStates = 3

type planServer struct {
	driver  dbconn.Driver
	isolate func(schema string) []string
	drop    func(schema string) string
	create  []string
	analyze string
	explain string
	check   func(t *testing.T, plan any, queues []string)
}

func backlogConn(t *testing.T, db *sql.DB, server planServer) (*sql.Conn, map[string]Depth) {
	t.Helper()

	t.Cleanup(func() { _ = db.Close() })

	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatalf("connect to %s: %v", server.driver, err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	schema := fmt.Sprintf(planSchemaPattern, rand.Text())

	for _, stmt := range server.isolate(schema) {
		_, err = conn.ExecContext(t.Context(), stmt)
		if err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), testWait)
		defer cancel()

		_, dropErr := conn.ExecContext(ctx, server.drop(schema))
		if dropErr != nil {
			t.Errorf("drop %s: %v", schema, dropErr)
		}
	})

	jobs, want := backlog()

	for _, stmt := range server.create {
		_, err = conn.ExecContext(t.Context(), stmt)
		if err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	insertJobs(t, conn, server.driver, jobs)

	_, err = conn.ExecContext(t.Context(), server.analyze)
	if err != nil {
		t.Fatalf("%s: %v", server.analyze, err)
	}

	return conn, want
}

func probedQueueSets() [][]string {
	return [][]string{
		{testQueue, testHashTagged, testOtherQueue},
		{testHashTagged, coldQueue(3)},
		{coldQueue(1), coldQueue(2), testEmptyQueue},
		{testQueue},
		{testEmptyQueue, testQueue, coldQueue(4)},
	}
}

func testBacklogPlans(t *testing.T, db *sql.DB, server planServer) {
	t.Helper()

	conn, want := backlogConn(t, db, server)
	probe := &databaseProbe{db: conn, driver: server.driver, table: defaultJobsTable, cut: testCutoffs()}

	for _, queues := range probedQueueSets() {
		server.check(t, explainDepthQuery(t, conn, server, queues), queues)

		got, err := probe.Depths(t.Context(), queues, testTime())
		if err != nil {
			t.Fatalf("Depths(%q): %v", queues, err)
		}

		if wantDepths := depthsInOrder(queues, want); !reflect.DeepEqual(got, wantDepths) {
			t.Errorf("Depths(%q) =\n%+v\nwant\n%+v", queues, got, wantDepths)
		}
	}
}

func explainDepthQuery(t *testing.T, conn *sql.Conn, server planServer, queues []string) any {
	t.Helper()

	query, args, err := server.driver.SQL(depthQuery(defaultJobsTable, queues, testCutoffs(), testTime()))
	if err != nil {
		t.Fatal(err)
	}

	var raw []byte

	err = conn.QueryRowContext(t.Context(), server.explain+query, args...).Scan(&raw)
	if err != nil {
		t.Fatalf("explain the depth query for %q: %v", queues, err)
	}

	var plan any

	err = json.Unmarshal(raw, &plan)
	if err != nil {
		t.Fatalf("parse plan %s: %v", raw, err)
	}

	return plan
}

func jsonValues(node any, key string) []any {
	var out []any

	switch typed := node.(type) {
	case map[string]any:
		for _, field := range slices.Sorted(maps.Keys(typed)) {
			if field == key {
				out = append(out, typed[field])
			}

			out = append(out, jsonValues(typed[field], key)...)
		}
	case []any:
		for _, item := range typed {
			out = append(out, jsonValues(item, key)...)
		}
	default:
	}

	return out
}

func wantEach(t *testing.T, plan any, key string, want any, count int) {
	t.Helper()

	got := jsonValues(plan, key)
	if len(got) != count || slices.ContainsFunc(got, func(value any) bool { return value != want }) {
		t.Errorf("plan %q values = %v, want %d times %v; plan: %v", key, got, count, want, plan)
	}
}

func wantNone(t *testing.T, plan any, key string, unwanted any) {
	t.Helper()

	if slices.Contains(jsonValues(plan, key), unwanted) {
		t.Errorf("plan has %q = %v: %v", key, unwanted, plan)
	}
}

func TestDatabaseDepthQueryLooksUpEachQueueOnMySQL(t *testing.T) {
	t.Parallel()

	cfg, err := mysql.ParseDSN(envOrSkip(t, mysqlDSNEnv))
	if err != nil {
		t.Fatalf("%s: %v", mysqlDSNEnv, err)
	}

	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatalf("%s: %v", mysqlDSNEnv, err)
	}

	testBacklogPlans(t, sql.OpenDB(connector), planServer{
		driver: dbconn.MySQL,
		isolate: func(schema string) []string {
			return []string{
				"CREATE DATABASE " + "`" + schema + "`",
				"USE " + "`" + schema + "`",
			}
		},
		drop:    func(schema string) string { return "DROP DATABASE " + "`" + schema + "`" },
		create:  []string{mysqlCreateJobs, mysqlCreateJobsIndex},
		analyze: mysqlAnalyzeJobs,
		explain: mysqlExplain,
		check: func(t *testing.T, plan any, queues []string) {
			t.Helper()

			wantEach(t, plan, "access_type", mysqlAccessRef, len(queues)*jobStates)
			wantEach(t, plan, "key", jobsQueueIndex, len(queues)*jobStates)
			wantNone(t, plan, "using_temporary_table", true)
			wantNone(t, plan, "using_filesort", true)
		},
	})
}

func TestDatabaseDepthQueryLooksUpEachQueueOnPgSQL(t *testing.T) {
	t.Parallel()

	cfg, err := pgx.ParseConfig(envOrSkip(t, pgsqlDSNEnv))
	if err != nil {
		t.Fatalf("%s: %v", pgsqlDSNEnv, err)
	}

	testBacklogPlans(t, stdlib.OpenDB(*cfg), planServer{
		driver: dbconn.PgSQL,
		isolate: func(schema string) []string {
			return []string{
				"CREATE SCHEMA " + pgx.Identifier{schema}.Sanitize(),
				"SET search_path TO " + pgx.Identifier{schema}.Sanitize(),
			}
		},
		drop:    func(schema string) string { return "DROP SCHEMA " + pgx.Identifier{schema}.Sanitize() + " CASCADE" },
		create:  []string{pgsqlCreateJobs, pgsqlCreateJobsIndex},
		analyze: pgsqlAnalyzeJobs,
		explain: pgsqlExplain,
		check: func(t *testing.T, plan any, queues []string) {
			t.Helper()

			wantEach(t, plan, "Index Name", jobsQueueIndex, len(queues)*jobStates)
			wantNone(t, plan, "Node Type", pgsqlSeqScan)
			wantNone(t, plan, "Node Type", pgsqlSort)
		},
	})
}
