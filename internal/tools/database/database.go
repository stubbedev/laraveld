// Package database has the tools that show an app's database: its connections,
// its schema and, through read-only SQL, its rows.
package database

import (
	"context"
	"fmt"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// maxQueryRows caps rows returned by db_query to keep results readable.
// defaultQueryRows is how many rows db_query returns unless asked for more.
const defaultQueryRows = 200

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
	}, schemaArgs{connectionArgs: anyConnection(), Table: ""}, describe)

	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "db_query",
		Description: "Run a READ-ONLY SQL query against the app's database and return rows. Use this instead of shelling " +
			"out to `mysql`/`psql`: it reads the app's own DB config and enforces read-only. Only " +
			"SELECT/SHOW/EXPLAIN/DESCRIBE/WITH/PRAGMA are allowed; any data-modifying statement is refused. Use this for " +
			"live data; use `telescope` for historical query telemetry. Further pages run the query again, so give it a " +
			"unique ORDER BY; on a large table continue with WHERE id > the last id instead of `cursor`.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, queryArgs{connectionArgs: anyConnection(), Paging: mcptool.FirstPage(), Query: "", Limit: defaultQueryRows}, query)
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

func describe(ctx context.Context, proj *laravel.Project, args schemaArgs) (mcptool.Result, error) {
	sqlDB, err := dbconn.OpenPinged(ctx, proj, args.Connection)
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("open the database: %w", err)
	}

	defer func() { _ = sqlDB.Close() }()

	if table := args.Table; table != "" {
		detail, describeErr := describeNamed(ctx, sqlDB, table)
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

type queryArgs struct {
	connectionArgs
	mcptool.Paging

	Query string `json:"query"          jsonschema:"A single read-only SQL statement."`
	Limit int    `json:"limit,omitzero" jsonschema:"Most rows to return."              maximum:"5000" minimum:"1"`
}

func query(ctx context.Context, proj *laravel.Project, args queryArgs) (mcptool.Result, error) {
	sqlDB, err := dbconn.OpenReadOnly(ctx, proj, args.Connection)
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

	skip, err := mcptool.Resume(args.Paging, uint64(0))
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the query: %w", err)
	}

	rows, err := queryReadOnly(ctx, sqlDB, args.Query, dbconn.Window{Skip: skip, Limit: args.Limit})
	if err != nil {
		return mcptool.Result{}, err
	}

	if len(rows.Values) == 0 {
		return mcptool.Data(emptyResult{Count: 0, Columns: rows.Columns}), nil
	}

	return mcptool.Paged(args.Paging, mcptool.Page[dbconn.Record]{
		Rows: rows.Records(), More: rows.More,
		After: func(shown uint64) any { return skip + shown },
		Answer: func(records []dbconn.Record) mcptool.Result {
			return mcptool.Data(queryResult{Count: len(records), Rows: records})
		},
	}), nil
}

type queryResult struct {
	Count int             `json:"count"`
	Rows  []dbconn.Record `json:"rows"`
}

// emptyResult still tells which columns a query without rows selects.
type emptyResult struct {
	Count   int      `json:"count"`
	Columns []string `json:"columns"`
}
