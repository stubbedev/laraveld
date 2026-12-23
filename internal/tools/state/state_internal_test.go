package state

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/beanstalk/beanstalktest"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn/dbconntest"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/queue/scaling"
	"github.com/stubbedev/laraveld/internal/resp/resptest"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/workspace"
	"github.com/stubbedev/laraveld/internal/workspace/workspacetest"
)

// decodeState reads the page list answers with as a client does.
func decodeState(t *testing.T, list listing, out any) {
	t.Helper()

	raw, err := json.Marshal(list.showing(list.rows))
	if err != nil {
		t.Fatal(err)
	}

	err = json.Unmarshal(raw, out)
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

func queueArgs(connection, queues string) stateArgs {
	args := stateArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(),
		Kind: kindQueue, Key: "", Store: "", Connection: connection, Queue: queues, Limit: stateListed,
	}

	return args
}

func cacheArgs(store, key string) stateArgs {
	return stateArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(),
		Kind: kindCache, Key: key, Store: store, Connection: "", Queue: "", Limit: stateListed,
	}
}

func TestStateQueueCountsDelayedRedisJobsDueByTheClockAsPending(t *testing.T) {
	t.Parallel()

	const queueName = "default"

	now := workspacetest.Now()
	nextDue := now.Add(time.Minute)

	srv := resptest.Start(t)
	srv.ZAdd("queues:"+queueName+":delayed", float64(now.Add(-time.Minute).Unix()), `{"job":"due"}`)
	srv.ZAdd("queues:"+queueName+":delayed", float64(nextDue.Unix()), `{"job":"later"}`)

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "config"))
	testfs.Write(t, filepath.Join(dir, "config", "queue.php"), `<?php return ['connections' => [
    'redis' => ['driver' => 'redis', 'connection' => 'default', 'queue' => 'default'],
]];`)
	testfs.Write(t, filepath.Join(dir, "config", "database.php"), `<?php return ['redis' => [
    'default' => ['host' => '`+serve.DefaultHost+`', 'port' => '`+srv.Port()+`'],
]];`)

	proj := laraveltest.New(t, dir, laravel.Options{EnvName: "", PHP: nil, Cache: nil, ProcessEnv: nil})

	answer, err := stateQueue(t.Context(), queueReader{proj: proj, now: now}, queueArgs(string(queue.DriverRedis), ""))
	if err != nil {
		t.Fatal(err)
	}

	var out struct {
		Queues []queue.Depth `json:"queues"`
	}

	decodeState(t, answer, &out)

	want := queue.Depth{Queue: queueName, Pending: 1, Reserved: 0, Delayed: 1, NextDue: nextDue}
	if len(out.Queues) != 1 || out.Queues[0].Queue != want.Queue || out.Queues[0].Pending != want.Pending ||
		out.Queues[0].Reserved != want.Reserved || out.Queues[0].Delayed != want.Delayed ||
		!out.Queues[0].NextDue.Equal(want.NextDue) {
		t.Errorf("queues = %+v, want [%+v]\n%v", out.Queues, want, answer.answer)
	}
}

const (
	testFailedTable  = "app_failed_jobs"
	testFailedDriver = "database"
	testFailedConn   = "failed_db"
	testJobsTable    = "jobs"
	testCacheTable   = "cache"
	testOtherQueue   = "emails"
	testDefaultQueue = "default"
	jobsQueueIndex   = "jobs_queue_index"
	sqliteTempBTree  = "USE TEMP B-TREE"
	sqliteSearch     = "SEARCH "
	sqliteScan       = "SCAN "
)

func testConfigFile(name string) string {
	return laravel.AppConfigFile(name)
}

func createJobsTable(table string) []string {
	return []string{
		`CREATE TABLE "` + table + `" ("id" integer primary key autoincrement not null, "queue" varchar not null, ` +
			`"payload" text not null, "attempts" integer not null, "reserved_at" integer, ` +
			`"available_at" integer not null, "created_at" integer not null)`,
		`CREATE INDEX "` + jobsQueueIndex + `" on "` + table + `" ("queue")`,
	}
}

func createFailedJobsTable(table string) []string {
	return []string{
		`CREATE TABLE "` + table + `" ("id" integer primary key autoincrement not null, "uuid" varchar not null, ` +
			`"connection" text not null, "queue" text not null, "payload" text not null, "exception" text not null, ` +
			`"failed_at" datetime not null default CURRENT_TIMESTAMP)`,
		`CREATE UNIQUE INDEX "` + table + `_uuid_unique" on "` + table + `" ("uuid")`,
	}
}

func createCacheTable(table string) []string {
	return []string{
		`CREATE TABLE "` + table + `" ("key" varchar not null, "value" text not null, ` +
			`"expiration" integer not null, primary key ("key"))`,
	}
}

func insertFailedJobs(t *testing.T, sqlDB *sql.DB, table string, uuids ...string) {
	t.Helper()

	for _, uuid := range uuids {
		//nolint:gosec // G202: table is the test's own constant
		_, err := sqlDB.ExecContext(t.Context(), `INSERT INTO "`+table+`" ("uuid", "connection", "queue", "payload", `+
			`"exception") VALUES (?, 'database', 'default', '{}', '')`, uuid)
		if err != nil {
			t.Fatal(err)
		}
	}
}

type stateQueueResult struct {
	Driver          queue.Driver     `json:"driver"`
	Scaling         scaling.Mode     `json:"scaling"`
	Note            string           `json:"note"`
	ConnectionError string           `json:"connection_error"`
	Queues          []queue.Depth    `json:"queues"`
	Failed          int              `json:"failed"`
	FailedCapped    bool             `json:"failed_capped"`
	FailedSample    []map[string]any `json:"failed_sample"`
	FailedError     string           `json:"failed_error"`
	Sample          []map[string]any `json:"sample"`
}

func runStateQueue(t *testing.T, proj *laravel.Project, connection string) stateQueueResult {
	t.Helper()

	answer, err := stateQueue(
		t.Context(),
		queueReader{proj: proj, now: workspacetest.Now()},
		queueArgs(connection, testOtherQueue+","+testDefaultQueue),
	)
	if err != nil {
		t.Fatal(err)
	}

	var out stateQueueResult

	decodeState(t, answer, &out)

	return out
}

func TestStateQueueSaysWhyItReadsNoBacklog(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("queue"): `<?php return ['connections' => [` +
			`'forked' => ['driver' => 'background'], 'rabbit' => ['driver' => 'rabbitmq']]];`,
	})

	cases := map[string]struct {
		driver queue.Driver
		mode   scaling.Mode
		note   string
	}{
		"forked": {driver: queue.DriverBackground, mode: scaling.None, note: "background PHP process"},
		"null":   {driver: queue.DriverNull, mode: scaling.None, note: "discards every job"},
		"rabbit": {driver: "rabbitmq", mode: scaling.Fixed, note: "has no probe in laraveld"},
	}

	for connection, want := range cases {
		out := runStateQueue(t, proj, connection)
		if out.Driver != want.driver || out.Scaling != want.mode || !strings.Contains(out.Note, want.note) ||
			out.Queues != nil {
			t.Errorf("state queue %s = %+v, want %+v and no depths", connection, out, want)
		}
	}
}

func TestStateQueueReportsEachConnectionOfAFailoverConnection(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	srv.RPush("queues:"+testDefaultQueue, `{"job":"a"}`, `{"job":"b"}`)

	path, _ := dbconntest.SQLite(t, createJobsTable(testJobsTable)...)
	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("queue"): `<?php return ['connections' => [
    'failover' => ['driver' => 'failover', 'connections' => ['redis', 'database', 'sync']],
    'redis' => ['driver' => 'redis', 'connection' => 'default'],
    'database' => ['driver' => 'database', 'connection' => 'sqlite', 'table' => '` + testJobsTable + `'],
    'sync' => ['driver' => 'sync'],
]];`,
		testConfigFile("database"): `<?php return ['connections' => ['sqlite' => ['driver' => 'sqlite', 'database' => '` +
			path + `']], 'redis' => ['default' => ['host' => '` + serve.DefaultHost + `', 'port' => '` + srv.Port() + `']]];`,
	})

	answer, err := stateQueue(t.Context(), queueReader{proj: proj, now: workspacetest.Now()}, queueArgs("failover", ""))
	if err != nil {
		t.Fatal(err)
	}

	var out struct {
		Driver      queue.Driver       `json:"driver"`
		Connections []stateQueueResult `json:"connections"`
	}

	decodeState(t, answer, &out)

	got := make([]string, len(out.Connections))
	for i, conn := range out.Connections {
		got[i] = string(conn.Driver) + " " + string(conn.Scaling)
		if len(conn.Queues) == 1 {
			got[i] += " " + strconv.FormatInt(conn.Queues[0].Pending, 10)
		}
	}

	want := []string{"redis autoscaled 2", "database autoscaled 0", "sync none"}
	if out.Driver != queue.DriverFailover || !slices.Equal(got, want) {
		t.Fatalf("state queue failover = %s %q, want failover %q\n%v", out.Driver, got, want, answer.answer)
	}
}

func TestStateQueueReportsAnUnconfiguredConnection(t *testing.T) {
	t.Parallel()

	proj := laraveltest.Project(t, laraveltest.Files{testConfigFile("queue"): `<?php return ['connections' => []];`})

	out := runStateQueue(t, proj, "redis")
	if !strings.Contains(out.ConnectionError, "not configured") || out.Driver != "" {
		t.Fatalf("state queue = %+v, want the unconfigured connection reported", out)
	}
}

func sampleColumn(rows []map[string]any, col string) []any {
	out := make([]any, len(rows))
	for i, row := range rows {
		out[i] = row[col]
	}

	return out
}

func TestStateFailedJobsReadsQueueFailedTableAndConnection(t *testing.T) {
	t.Parallel()

	path, sqlDB := dbconntest.SQLite(t, createFailedJobsTable(testFailedTable)...)
	insertFailedJobs(t, sqlDB, testFailedTable, "a", "b", "c")

	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("queue"): `<?php return [
    'connections' => ['sync' => ['driver' => 'sync']],
    'failed' => ['driver' => 'database-uuids', 'database' => '` + testFailedConn + `', 'table' => '` +
			testFailedTable + `'],
];`,
		testConfigFile("database"): `<?php return ['default' => 'mysql', 'connections' => [
    '` + testFailedConn + `' => ['driver' => 'sqlite', 'database' => '` + path + `'],
]];`,
	})

	out := runStateQueue(t, proj, string(queue.DriverSync))

	if out.FailedError != "" || out.Failed != 3 || out.FailedCapped {
		t.Fatalf("failed = %d (capped %t), error %q; want 3 from %s on %s",
			out.Failed, out.FailedCapped, out.FailedError, testFailedTable, testFailedConn)
	}

	if got, want := sampleColumn(out.FailedSample, "uuid"), []any{"c", "b", "a"}; !reflect.DeepEqual(got, want) {
		t.Errorf("failed sample uuids = %v, want the latest first %v", got, want)
	}
}

func TestStateFailedJobsDefaultsToTheFrameworkConfig(t *testing.T) {
	t.Parallel()

	const defaultFailedTable = "failed_jobs"

	path, sqlDB := dbconntest.SQLite(t, createFailedJobsTable(defaultFailedTable)...)
	insertFailedJobs(t, sqlDB, defaultFailedTable, "a")

	files := laraveltest.FrameworkConfig(t, "queue")
	files[laravel.DotEnv] = "DB_CONNECTION=sqlite\n"
	files[testConfigFile("database")] = `<?php return ['connections' => ['sqlite' => ['driver' => 'sqlite', ` +
		`'database' => '` + path + `']]];`

	out := runStateQueue(t, laraveltest.Project(t, files), string(queue.DriverSync))

	if out.FailedError != "" || out.Failed != 1 {
		t.Errorf("failed = %d, error %q; want 1 from the framework's queue.failed", out.Failed, out.FailedError)
	}
}

func TestStateFailedJobsCountIsCapped(t *testing.T) {
	t.Parallel()

	tests := []struct {
		rows       int
		wantCapped bool
	}{
		{rows: stateFailedCountLimit, wantCapped: false},
		{rows: stateFailedCountLimit + 1, wantCapped: true},
	}
	for _, test := range tests {
		t.Run(strconv.Itoa(test.rows), func(t *testing.T) {
			t.Parallel()

			path, sqlDB := dbconntest.SQLite(t, createFailedJobsTable(testFailedTable)...)

			_, err := sqlDB.ExecContext(t.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n `+
				`WHERE i < ?) INSERT INTO "`+testFailedTable+`" ("uuid", "connection", "queue", "payload", "exception") `+
				`SELECT i, 'database', 'default', '{}', '' FROM n`, test.rows)
			if err != nil {
				t.Fatal(err)
			}

			proj := laraveltest.Project(t, laraveltest.Files{
				testConfigFile("queue"): `<?php return ['connections' => ['sync' => ['driver' => 'sync']],
    'failed' => ['database' => 'sqlite', 'table' => '` + testFailedTable + `']];`,
				testConfigFile("database"): `<?php return ['connections' => ['sqlite' => ['driver' => 'sqlite', ` +
					`'database' => '` + path + `']]];`,
			})

			out := runStateQueue(t, proj, string(queue.DriverSync))

			if out.FailedError != "" || out.Failed != stateFailedCountLimit || out.FailedCapped != test.wantCapped {
				t.Errorf("failed = %d (capped %t), error %q; want %d (capped %t)", out.Failed, out.FailedCapped,
					out.FailedError, stateFailedCountLimit, test.wantCapped)
			}
		})
	}
}

type failedJobsReadCase struct {
	name    string
	config  map[string]any
	wantErr error
}

func failedJobsReadCases() []failedJobsReadCase {
	return []failedJobsReadCase{
		{
			name:    "null driver",
			config:  map[string]any{laravel.DriverKey: nil, laravel.TableKey: testFailedTable},
			wantErr: errFailedNotInDatabase,
		},
		{
			name:    "'null' driver",
			config:  map[string]any{laravel.DriverKey: string(failedNull), laravel.TableKey: testFailedTable},
			wantErr: errFailedNotInDatabase,
		},
		{
			name:    "file driver",
			config:  map[string]any{laravel.DriverKey: string(failedFile)},
			wantErr: errFailedNotInDatabase,
		},
		{
			name:    "dynamodb driver",
			config:  map[string]any{laravel.DriverKey: string(failedDynamoDB)},
			wantErr: errFailedNotInDatabase,
		},
		{
			name:    "no table",
			config:  map[string]any{laravel.DriverKey: testFailedDriver},
			wantErr: errFailedNotInDatabase,
		},
		{
			name:    "uuids without table",
			config:  map[string]any{laravel.DriverKey: string(failedDatabaseUUIDs)},
			wantErr: errFailedNoTable,
		},
		{name: "no queue.failed", config: nil, wantErr: errFailedNotInDatabase},
		{
			name:    "database driver",
			config:  map[string]any{laravel.DriverKey: testFailedDriver, laravel.TableKey: testFailedTable},
			wantErr: nil,
		},
		{
			name:    "no driver",
			config:  map[string]any{laravel.TableKey: testFailedTable, keyDatabase: testFailedConn},
			wantErr: nil,
		},
	}
}

func TestFailedJobsReadFollowsTheFailer(t *testing.T) {
	t.Parallel()

	for _, test := range failedJobsReadCases() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			read, err := failedJobsRead(test.config, latestFailed, stateLatestFailed)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}

			if err == nil &&
				(read.table != testFailedTable || read.conn != laravel.PHPString(test.config[keyDatabase])) {
				t.Errorf(
					"read %s on %q, want %s on %q",
					read.table,
					read.conn,
					testFailedTable,
					test.config[keyDatabase],
				)
			}
		})
	}
}

func TestStateQueueSampleIsOrderedByQueueAndID(t *testing.T) {
	t.Parallel()

	path, sqlDB := dbconntest.SQLite(
		t,
		slices.Concat(createJobsTable(testJobsTable), createFailedJobsTable(testFailedTable))...)

	for _, queueName := range []string{testOtherQueue, testDefaultQueue, testOtherQueue, testDefaultQueue} {
		_, err := sqlDB.ExecContext(t.Context(), `INSERT INTO "jobs" ("queue", "payload", "attempts", "available_at", `+
			`"created_at") VALUES (?, '{}', 0, 0, 0)`, queueName)
		if err != nil {
			t.Fatal(err)
		}
	}

	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("queue"): `<?php return ['connections' => [
    'database' => ['driver' => 'database', 'connection' => 'sqlite', 'table' => '` + testJobsTable + `'],
], 'failed' => ['database' => 'sqlite', 'table' => '` + testFailedTable + `']];`,
		testConfigFile("database"): `<?php return ['connections' => ['sqlite' => ['driver' => 'sqlite', 'database' => '` +
			path + `']]];`,
	})

	out := runStateQueue(t, proj, string(queue.DriverDatabase))

	got := sampleColumn(out.Sample, jobIDColumn)
	if want := []any{float64(2), float64(4), float64(1), float64(3)}; !reflect.DeepEqual(got, want) {
		t.Errorf("sample ids = %v, want %v (by queue, then id)", got, want)
	}
}

func TestStateCacheDatabaseLooksTheKeyUpByEquality(t *testing.T) {
	t.Parallel()

	const (
		prefix  = "app_"
		entries = 600
	)

	path, sqlDB := dbconntest.SQLite(t, createCacheTable(testCacheTable)...)

	_, err := sqlDB.ExecContext(t.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n `+
		`WHERE i < ?) INSERT INTO "`+testCacheTable+`" SELECT ? || printf('k%04d', i), 'v' || i, 0 FROM n`,
		entries, prefix)
	if err != nil {
		t.Fatal(err)
	}

	proj := laraveltest.Project(t, laraveltest.Files{
		"config/cache.php": `<?php return ['default' => 'database', 'prefix' => '` + prefix + `', 'stores' => [
    'database' => ['driver' => 'database', 'connection' => 'sqlite', 'table' => '` + testCacheTable + `'],
]];`,
		testConfigFile("database"): `<?php return ['connections' => ['sqlite' => ['driver' => 'sqlite', 'database' => '` +
			path + `']]];`,
	})

	tests := []struct {
		key       string
		wantFound bool
		wantValue string
	}{
		{key: "k0599", wantFound: true, wantValue: "v599"},
		{key: prefix + "k0001", wantFound: true, wantValue: "v1"},
		{key: "k05", wantFound: false, wantValue: ""},
	}
	for _, test := range tests {
		t.Run(test.key, func(t *testing.T) {
			t.Parallel()

			out := runStateCache(t, proj, cacheArgs("", test.key))

			if out.Found != test.wantFound || out.Value != test.wantValue {
				t.Errorf("found %t, value %q; want %t, %q", out.Found, out.Value, test.wantFound, test.wantValue)
			}
		})
	}
}

type stateCacheResult struct {
	Found bool   `json:"found"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

func runStateCache(t *testing.T, proj *laravel.Project, args stateArgs) stateCacheResult {
	t.Helper()

	answer, err := stateCache(t.Context(), proj, args)
	if err != nil {
		t.Fatal(err)
	}

	var out stateCacheResult

	decodeState(t, answer, &out)

	return out
}

func cachePrefixBackends(t *testing.T, entries ...string) (string, *resptest.Server) {
	t.Helper()

	path, sqlDB := dbconntest.SQLite(t, createCacheTable(testCacheTable)...)
	srv := resptest.Start(t)

	for _, entry := range entries {
		_, err := sqlDB.ExecContext(t.Context(), `INSERT INTO "`+testCacheTable+`" VALUES (?, ?, 0)`, entry, entry)
		if err != nil {
			t.Fatal(err)
		}

		srv.Set(entry, entry)
	}

	return path, srv
}

func TestStateCacheUsesTheStorePrefixBeforeCachePrefix(t *testing.T) {
	t.Parallel()

	const (
		key          = "k"
		globalPrefix = "global_"
		ownPrefix    = "own_"
	)

	path, srv := cachePrefixBackends(t, key, globalPrefix+key, ownPrefix+key)

	tests := []struct {
		name      string
		storeConf string
		wantKey   string
	}{
		{name: "no store prefix", storeConf: "", wantKey: globalPrefix + key},
		{name: "null store prefix", storeConf: `, 'prefix' => null`, wantKey: globalPrefix + key},
		{name: "store prefix", storeConf: `, 'prefix' => '` + ownPrefix + `'`, wantKey: ownPrefix + key},
		{name: "empty store prefix", storeConf: `, 'prefix' => ''`, wantKey: key},
	}
	for _, store := range []cacheDriver{cacheDatabase, cacheRedis} {
		for _, test := range tests {
			t.Run(string(store)+"/"+test.name, func(t *testing.T) {
				t.Parallel()

				proj := laraveltest.Project(t, laraveltest.Files{
					testConfigFile("cache"): `<?php return ['prefix' => '` + globalPrefix + `', 'stores' => [
    'database' => ['driver' => 'database', 'connection' => 'sqlite', 'table' => '` + testCacheTable + `'` +
						test.storeConf + `],
    'redis' => ['driver' => 'redis', 'connection' => 'cache'` + test.storeConf + `],
]];`,
					testConfigFile("database"): `<?php return [
    'connections' => ['sqlite' => ['driver' => 'sqlite', 'database' => '` + path + `']],
    'redis' => ['cache' => ['host' => '` + serve.DefaultHost + `', 'port' => '` + srv.Port() + `']],
];`,
				})

				out := runStateCache(t, proj, cacheArgs(string(store), key))

				if !out.Found || out.Key != test.wantKey || out.Value != test.wantKey {
					t.Errorf("found %t, key %q, value %q; want %q", out.Found, out.Key, out.Value, test.wantKey)
				}
			})
		}
	}
}

func TestStateCacheKeepsAnEmptyCachePrefix(t *testing.T) {
	t.Parallel()

	const (
		key       = "k"
		envPrefix = "env_"
	)

	path, srv := cachePrefixBackends(t, key, envPrefix+key)

	for _, store := range []cacheDriver{cacheDatabase, cacheRedis} {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			proj := laraveltest.Project(t, laraveltest.Files{
				laravel.DotEnv: "CACHE_PREFIX=" + envPrefix + "\n",
				testConfigFile("cache"): `<?php return ['prefix' => '', 'stores' => [
    'database' => ['driver' => 'database', 'connection' => 'sqlite', 'table' => '` + testCacheTable + `'],
    'redis' => ['driver' => 'redis', 'connection' => 'cache'],
]];`,
				testConfigFile("database"): `<?php return [
    'connections' => ['sqlite' => ['driver' => 'sqlite', 'database' => '` + path + `']],
    'redis' => ['cache' => ['host' => '` + serve.DefaultHost + `', 'port' => '` + srv.Port() + `']],
];`,
			})

			out := runStateCache(t, proj, cacheArgs(string(store), key))

			if !out.Found || out.Key != key || out.Value != key {
				t.Errorf("found %t, key %q, value %q; want %q", out.Found, out.Key, out.Value, key)
			}
		})
	}
}

type stateQueryPlanCase struct {
	name   string
	query  statement
	search string
}

func stateQueryPlanCases(t *testing.T) []stateQueryPlanCase {
	t.Helper()

	failedRead, err := failedJobsRead(
		map[string]any{laravel.TableKey: testFailedTable},
		latestFailed+1,
		stateLatestFailed,
	)
	if err != nil {
		t.Fatal(err)
	}

	store := cacheStore{name: testCacheTable, config: map[string]any{laravel.TableKey: testCacheTable}}

	count, err := countQuery(dbconn.SQLite, testFailedTable, failedRead.order, stateFailedCountLimit)
	if err != nil {
		t.Fatal(err)
	}

	jobs, jobsArgs := waitingQuery(dbconn.SQLite, testJobsTable, waitingRead{
		proj: nil, conn: queue.Connection{}, names: []string{testDefaultQueue, testOtherQueue},
		from: jobPosition{Queue: 0, After: 1}, limit: stateListed,
	})
	cacheIndex := testCacheTable + " USING INDEX sqlite_autoindex_" + testCacheTable + "_1"

	return []stateQueryPlanCase{
		{
			name:   "jobs",
			query:  statement{text: jobs, args: jobsArgs},
			search: sqliteSearch + "jobs_table USING INDEX " + jobsQueueIndex + " (queue=? AND rowid>?)",
		},
		{
			name:   "failed jobs",
			query:  sqliteSampleQuery(t, testFailedTable, failedRead),
			search: sqliteSearch + testFailedTable + " USING INTEGER PRIMARY KEY (rowid<?)",
		},
		{
			name:   "failed jobs count",
			query:  statement{text: count, args: nil},
			search: sqliteScan + testFailedTable,
		},
		{
			name:   "first cache entries",
			query:  sqliteSampleQuery(t, testCacheTable, databaseCacheRead(store, "", stateListed)),
			search: sqliteScan + cacheIndex,
		},
		{
			name:   "further cache entries",
			query:  sqliteSampleQuery(t, testCacheTable, databaseCacheRead(store, "key", stateListed)),
			search: sqliteSearch + cacheIndex + " (key>?)",
		},
		{
			name:   "cache lookup",
			query:  sqliteSampleQuery(t, testCacheTable, databaseCacheLookupRead(store, []string{"app_key", "key"})),
			search: sqliteSearch + cacheIndex + " (key=?)",
		},
	}
}

func TestStateQueriesReadInIndexOrder(t *testing.T) {
	t.Parallel()

	_, sqlDB := dbconntest.SQLite(t, slices.Concat(
		createJobsTable(testJobsTable), createFailedJobsTable(testFailedTable), createCacheTable(testCacheTable),
	)...)

	for _, test := range stateQueryPlanCases(t) {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			plan := sqlitePlan(t, sqlDB, test.query)

			sorts := slices.ContainsFunc(plan, func(d string) bool { return strings.Contains(d, sqliteTempBTree) })
			if sorts {
				t.Errorf("plan %q sorts instead of reading in index order", plan)
			}

			if test.search != "" &&
				!slices.ContainsFunc(plan, func(d string) bool { return strings.HasPrefix(d, test.search) }) {
				t.Errorf("plan %q does not %s", plan, test.search)
			}
		})
	}
}

type statement struct {
	text string
	args []any
}

func sqliteSampleQuery(t *testing.T, table string, read tableRead) statement {
	t.Helper()

	query, args, err := sampleQuery(dbconn.SQLite, table, read)
	if err != nil {
		t.Fatal(err)
	}

	return statement{text: query, args: args}
}

func sqlitePlan(t *testing.T, sqlDB *sql.DB, query statement) []string {
	t.Helper()

	rows, err := sqlDB.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query.text, query.args...)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = rows.Close() }()

	var plan []string

	for rows.Next() {
		var (
			id, parent, unused int
			detail             string
		)

		err = rows.Scan(&id, &parent, &unused, &detail)
		if err != nil {
			t.Fatal(err)
		}

		plan = append(plan, detail)
	}

	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}

	return plan
}

func TestStateQueueReadsBeanstalkdTubesAndPeeksTheirHeads(t *testing.T) {
	t.Parallel()

	srv := beanstalktest.Start(t)
	srv.Put(testDefaultQueue, `{"job":"first"}`)
	srv.Put(testDefaultQueue, `{"job":"second"}`)
	srv.PutDelayed(testOtherQueue, `{"job":"later"}`)

	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("queue"): `<?php return ['connections' => ['` + string(queue.DriverBeanstalkd) + `' => [` +
			`'driver' => 'beanstalkd', 'host' => '` + srv.Host() + `', 'port' => ` + srv.Port() + `]]];`,
	})

	out := runStateQueue(t, proj, string(queue.DriverBeanstalkd))

	wantQueues := []queue.Depth{
		{Queue: testOtherQueue, Pending: 0, Reserved: 0, Delayed: 1, NextDue: time.Time{}},
		{Queue: testDefaultQueue, Pending: 2, Reserved: 0, Delayed: 0, NextDue: time.Time{}},
	}
	if out.Driver != queue.DriverBeanstalkd || out.Scaling != scaling.Auto ||
		!reflect.DeepEqual(out.Queues, wantQueues) {
		t.Errorf("state queue = %+v, want auto scaling and queues %+v", out, wantQueues)
	}

	wantSample := []map[string]any{{jobQueueColumn: testDefaultQueue, jobPayloadColumn: map[string]any{"job": "first"}}}
	if !reflect.DeepEqual(out.Sample, wantSample) {
		t.Errorf("sample = %+v, want %+v", out.Sample, wantSample)
	}
}
