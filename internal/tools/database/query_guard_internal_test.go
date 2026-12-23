package database

import (
	"errors"
	"testing"

	"github.com/ajitpratap0/GoSQLX/pkg/gosqlx"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

func checkFor(t *testing.T, driver dbconn.Driver, query string) error {
	t.Helper()

	dialect, err := driver.Dialect()
	if err != nil {
		t.Fatal(err)
	}

	return checkReadOnlyQuery(t.Context(), query, dialect)
}

func TestCheckReadOnlyQueryAllows(t *testing.T) {
	t.Parallel()

	allowed := map[dbconn.Driver][]string{
		dbconn.MySQL: {
			"SELECT * FROM users",
			"  select id from posts where id = 1",
			"SHOW TABLES",
			"SHOW CREATE TABLE users",
			"SHOW VARIABLES LIKE 'max%'",
			"EXPLAIN SELECT * FROM users",
			"EXPLAIN ANALYZE SELECT * FROM users",
			"EXPLAIN FORMAT='json' SELECT * FROM users",
			"EXPLAIN FOR CONNECTION 5",
			"DESCRIBE users",
			"DESCRIBE users email",
			"-- a comment\nSELECT 1",
			"/* block */ SELECT 1",
			"SELECT /*+ MAX_EXECUTION_TIME(5) */ 1",
			"SELECT '/*! text */'",
			"SELECT * FROM users;",
			"SELECT * FROM posts WHERE status = 'delete'",
			"SELECT replace(name,'a','b') FROM users",
			"SELECT `comment` FROM posts",
			"SELECT ';' AS sep",
			"SELECT * FROM users WHERE name = 'O’Brien “Bob”'",
			`SELECT * FROM images WHERE owner_type = "App\\Models\\User"`,
			`SELECT 'it\'s'`,
			"(SELECT 1) UNION (SELECT 2)",
			"SELECT id, ROW_NUMBER() OVER (ORDER BY a ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) FROM t",
			"SELECT * FROM (a JOIN b ON a.id = b.id)",
		},
		dbconn.PgSQL: {
			"WITH t AS (SELECT 1) SELECT * FROM t",
			"WITH RECURSIVE t(n) AS (VALUES (1) UNION ALL SELECT n+1 FROM t WHERE n < 5) SELECT * FROM t",
			"EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, FORMAT JSON) SELECT 1",
			"SHOW search_path",
			"SELECT $$; drop table x$$",
		},
		dbconn.SQLite: {
			"PRAGMA table_info(users)",
			`PRAGMA table_info("update")`,
			"PRAGMA main.index_list(users)",
			"PRAGMA journal_mode",
			"PRAGMA JOURNAL_MODE;",
			"EXPLAIN QUERY PLAN SELECT * FROM users",
		},
	}
	for driver, queries := range allowed {
		for _, query := range queries {
			err := checkFor(t, driver, query)
			if err != nil {
				t.Errorf("%s: refused %q: %v", driver, query, err)
			}
		}
	}
}

func wantRefused(t *testing.T, driver dbconn.Driver, refused map[string]error) {
	t.Helper()

	for query, want := range refused {
		err := checkFor(t, driver, query)
		if !errors.Is(err, want) {
			t.Errorf("%s: %q: got %v, want %v", driver, query, err, want)
		}
	}
}

func TestCheckReadOnlyQueryRefusesMySQL(t *testing.T) {
	t.Parallel()

	wantRefused(t, dbconn.MySQL, map[string]error{
		`SELECT "\" -- " INTO OUTFILE '/tmp/x'`:    errQueryEscapedQuote,
		"SELECT 1 AS “ INTO OUTFILE '/tmp/x' -- ”": errQueryInto,
		"SELECT 1 AS « INTO OUTFILE '/tmp/x' -- »": errQueryInto,
		"":                              errQueryEmpty,
		"-- only a comment":             errQueryEmpty,
		"DELETE FROM users":             errQueryNotRead,
		"UPDATE users SET name='x'":     errQueryNotRead,
		"INSERT INTO users VALUES (1)":  errQueryNotRead,
		"DROP TABLE users":              errQueryNotRead,
		"TRUNCATE users":                errQueryNotRead,
		"ALTER TABLE users ADD c INT":   errQueryNotRead,
		"CREATE TABLE x (id int)":       errQueryNotRead,
		"SET @a = 1":                    errQueryNotRead,
		"KILL 5":                        errQueryNotRead,
		"TABLE t INTO OUTFILE '/tmp/x'": errQueryNotRead,
		"EXPLAIN DELETE FROM users":     errQueryNotRead,
		"EXPLAIN ANALYZE DELETE FROM t": errQueryNotRead,
		"WITH a AS (SELECT 1) DELETE t FROM t JOIN a":                    errQueryNotRead,
		"SELECT 1; DROP TABLE users":                                     errQueryMultiple,
		"SELECT 1; SELECT 2":                                             errQueryMultiple,
		"SELECT 1 INTO @a":                                               errQueryInto,
		"SELECT 1 UNION SELECT 2 INTO OUTFILE '/tmp/x'":                  errQueryInto,
		"SELECT * INTO OUTFILE '/tmp/x' FROM users":                      errQueryInto,
		"EXPLAIN SELECT 1 INTO OUTFILE '/tmp/x'":                         errQueryInto,
		"SELECT * FROM t FOR UPDATE":                                     errQueryLocks,
		"SELECT * FROM t LOCK IN SHARE MODE":                             errQueryLocks,
		"SELECT 1 WHERE 1 IN (SELECT id FROM t FOR UPDATE)":              errQueryLocks,
		"/*!50000 SELECT 1 INTO OUTFILE '/tmp/x' FROM ( */ SELECT 1 ) t": errQueryExecutableComment,
		"SELECT 1 /*!999999 INTO OUTFILE '/tmp/x' */":                    errQueryExecutableComment,
		"SELECT 1 /*M!100100 INTO OUTFILE '/tmp/x' */":                   errQueryExecutableComment,
		"(SELECT 1) INTO OUTFILE '/tmp/x'":                               gosqlx.ErrSyntax,
	})
}

func TestCheckReadOnlyQueryRefusesPgSQL(t *testing.T) {
	t.Parallel()

	wantRefused(t, dbconn.PgSQL, map[string]error{
		"WITH t AS (DELETE FROM users RETURNING *) SELECT * FROM t": errQueryNotRead,
		"EXPLAIN (ANALYZE, BUFFERS) DELETE FROM t":                  errQueryNotRead,
		"COPY t TO '/tmp/x'":                               errQueryNotRead,
		"EXPLAIN ANALYZE CREATE TABLE x AS SELECT 1":       errQueryExplainOption,
		"EXPLAIN (ANALYZE) CREATE TABLE x (a) AS SELECT 1": errQueryExplainOption,
		"SELECT * INTO copied FROM users":                  errQueryInto,
		"SELECT * FROM t FOR SHARE":                        errQueryLocks,
		`SELECT '\' ; DROP TABLE x --'`:                    errQueryMultiple,
	})
}

func TestCheckReadOnlyQueryRefusesSQLite(t *testing.T) {
	t.Parallel()

	wantRefused(t, dbconn.SQLite, map[string]error{
		"SELECT 1 AS “; DROP TABLE t; --”":  errQueryMultiple,
		"PRAGMA journal_mode = DELETE":      errPragmaAssignment,
		"PRAGMA user_version = 5":           errPragmaAssignment,
		"PRAGMA query_only = 0":             errPragmaAssignment,
		`PRAGMA user_version = ""`:          errPragmaAssignment,
		"PRAGMA journal_mode(WAL)":          errPragmaValue,
		`PRAGMA user_version("")`:           errPragmaValue,
		"PRAGMA optimize":                   errPragmaNotAllowed,
		"PRAGMA wal_checkpoint(TRUNCATE)":   errPragmaNotAllowed,
		"PRAGMA user_version; DROP TABLE x": errQueryMultiple,
		"ATTACH 'x' AS y":                   errQueryNotRead,
	})
}

func TestCheckStringEscapes(t *testing.T) {
	t.Parallel()

	const hidesOutfile = `SELECT '\' INTO OUTFILE "/tmp/x" -- '`

	cases := []struct {
		query, sqlMode string
		want           error
	}{
		{hidesOutfile, "", nil},
		{hidesOutfile, "STRICT_TRANS_TABLES,NO_ZERO_DATE", nil},
		{hidesOutfile, "STRICT_TRANS_TABLES,NO_BACKSLASH_ESCAPES", errQueryBackslash},
		{"SELECT 'plain'", "NO_BACKSLASH_ESCAPES", nil},
	}
	for _, tc := range cases {
		err := checkStringEscapes(tc.query, tc.sqlMode)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s under %q: got %v, want %v", tc.query, tc.sqlMode, err, tc.want)
		}
	}
}
