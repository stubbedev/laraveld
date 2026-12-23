// Package database has the tools that show an app's database: its connections,
// its schema and, through read-only SQL, its rows.
package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// maxQueryRows caps rows returned by db_query to keep results readable.
const maxQueryRows = 500

const (
	// databaseConfig is the config file of the app's connections.
	databaseConfig = "database"
	// keyNote is the result key of a remark on the rest of an answer.
	keyNote = "note"
)

// Register adds the tools to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "db_connections",
		Description: "List every database connection of config/database.php (driver, host, port, database, credentials) " +
			"and which one is the default.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, connectionsArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON()}, connections)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "db_schema",
		Description: "Inspect the database schema by connecting directly. With no `table`, lists all tables. With " +
			"`table`, returns its columns, indexes, and foreign keys. Supports mysql/mariadb, pgsql, and sqlite.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, schemaArgs{connectionArgs: anyConnection(), Table: ""}, schema)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "db_query",
		Description: "Run a READ-ONLY SQL query against the app's database and return rows. Use this instead of shelling " +
			"out to `mysql`/`psql`: it reads the app's own DB config and enforces read-only. Only " +
			"SELECT/SHOW/EXPLAIN/DESCRIBE/WITH/PRAGMA are allowed; any data-modifying statement is refused. Use this for " +
			"live data; use `telescope` for historical query telemetry.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, queryArgs{connectionArgs: anyConnection(), Query: ""}, query)
}

// connectionArgs are the arguments of a tool that opens a connection.
type connectionArgs struct {
	workspace.AppArgs
	mcptool.Rendering

	Connection string `json:"connection,omitzero" jsonschema:"Connection name. Default: the app's own."`
}

func anyConnection() connectionArgs {
	return connectionArgs{AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Connection: ""}
}

type connectionsArgs struct {
	workspace.AppArgs
	mcptool.Rendering
}

func connections(ctx context.Context, proj *laravel.Project, _ connectionsArgs) (mcptool.Result, error) {
	// Prefer the fully-parsed config/database.php (lists every connection).
	if out, ok := connectionsFromConfig(ctx, proj); ok {
		return mcptool.Data(out), nil
	}

	return mcptool.Data(connectionsFromEnv(proj)), nil
}

// connectionsFromConfig lists every connection in config/database.php; false when the config can't be read.
func connectionsFromConfig(ctx context.Context, proj *laravel.Project) (map[string]any, bool) {
	static, err := proj.Config(databaseConfig)
	if err != nil || !static.Found {
		return nil, false
	}

	dbcfg := static.Value
	note := ""
	// If connections are defined via spreads/dynamic code, re-resolve the
	// full set via PHP so none are omitted.
	if static.Lossy {
		viaPHP, phpErr := proj.ConfigViaPHP(ctx, databaseConfig)
		if phpErr == nil && viaPHP.Found {
			dbcfg = viaPHP.Value
		} else {
			note = "some dynamically-defined connections may be omitted; PHP fallback unavailable"
		}
	}

	cfgMap, ok := dbcfg.(map[string]any)
	if !ok {
		return nil, false
	}

	out := map[string]any{
		"default":     cfgMap["default"],
		"connections": loosejson.Map(cfgMap["connections"]),
	}
	if note != "" {
		out[keyNote] = note
	}

	return out, true
}

// connectionsFromEnv is the fallback: the active connection from .env.
func connectionsFromEnv(proj *laravel.Project) map[string]any {
	settings := dbconn.EnvSettings(proj, "")
	conn := laravel.PHPString(settings[laravel.DriverKey])

	return map[string]any{
		"default":     conn,
		"connections": map[string]any{conn: settings},
		keyNote:       "config/database.php could not be read; showing the active connection from .env.",
	}
}

type schemaArgs struct {
	connectionArgs

	Table string `json:"table,omitzero" jsonschema:"Table to describe. Omit to list all tables."`
}

func schema(ctx context.Context, proj *laravel.Project, args schemaArgs) (mcptool.Result, error) {
	sqlDB, err := dbconn.OpenPinged(ctx, proj, args.Connection)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("open the database: %w", err)
	}

	defer func() { _ = sqlDB.Close() }()

	if table := args.Table; table != "" {
		detail, describeErr := describeTableWithPrefix(ctx, sqlDB, table)
		if describeErr != nil {
			return mcptool.Result{}, describeErr
		}

		return mcptool.Data(detail), nil
	}

	tables, err := listTables(ctx, sqlDB)
	if err != nil {
		return mcptool.Result{}, err
	}

	return mcptool.Data(struct {
		Driver dbconn.Driver `json:"driver"`
		Schema string        `json:"schema"`
		Prefix string        `json:"table_prefix,omitempty"`
		Tables []string      `json:"tables"`
		Count  int           `json:"count"`
	}{sqlDB.Driver, sqlDB.Schema, sqlDB.Prefix, tables, len(tables)}), nil
}

// describeTableWithPrefix describes table; for apps with a table prefix it
// retries with the prefix if the bare name matched nothing.
func describeTableWithPrefix(ctx context.Context, sqlDB *dbconn.DB, table string) (*tableDetail, error) {
	detail, err := describeTable(ctx, sqlDB, table)
	if err != nil {
		return nil, err
	}

	prefix := sqlDB.Prefix
	if prefix == "" || hasColumns(detail) || strings.HasPrefix(table, prefix) {
		return detail, nil
	}

	prefixed, err := describeTable(ctx, sqlDB, prefix+table)
	if err == nil && hasColumns(prefixed) {
		return prefixed, nil
	}

	return detail, nil
}

func hasColumns(detail *tableDetail) bool {
	return detail.Columns != nil && len(detail.Columns.Rows) > 0
}

type queryArgs struct {
	connectionArgs

	Query string `json:"query" jsonschema:"A single read-only SQL statement."`
}

func query(ctx context.Context, proj *laravel.Project, args queryArgs) (mcptool.Result, error) {
	sqlDB, err := dbconn.OpenPinged(ctx, proj, args.Connection)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("open the database: %w", err)
	}

	defer func() { _ = sqlDB.Close() }()

	dialect, err := sqlDB.Driver.Dialect()
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("choose the SQL dialect: %w", err)
	}

	err = checkReadOnlyQuery(ctx, args.Query, dialect)
	if err != nil {
		return mcptool.Refusal("Refused: " + err.Error() +
			". db_query only runs read-only statements " +
			"(SELECT/SHOW/EXPLAIN/DESCRIBE/WITH/PRAGMA)."), nil
	}

	res, err := queryReadOnly(ctx, sqlDB, args.Query)
	if err != nil {
		return mcptool.Result{}, err
	}

	truncated := false

	if len(res.Rows) > maxQueryRows {
		res.Rows = res.Rows[:maxQueryRows]
		res.Count = maxQueryRows
		truncated = true
	}

	result := mcptool.Data(res)
	if truncated {
		result = result.WithNote(fmt.Sprintf("(truncated to first %d rows)", maxQueryRows))
	}

	return result, nil
}
