// Package dbconn opens a Laravel app's database and Redis connections from its
// config/database.php, falling back to the .env variables Laravel's stock
// config reads.
package dbconn

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	// Registered with database/sql for the connections Open hands out.
	"github.com/ajitpratap0/GoSQLX/pkg/sql/keywords"
	"github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	_ "modernc.org/sqlite"             // registers the "sqlite" database/sql driver

	"github.com/stubbedev/laraveld/internal/laravel"
)

// Driver is a normalized database driver name, as Laravel's config spells it.
type Driver string

// The drivers Open supports.
const (
	MySQL  Driver = "mysql"
	PgSQL  Driver = "pgsql"
	SQLite Driver = "sqlite"
)

// sqlServerDriver is Laravel's SQL Server driver. Open does not support it, but
// profilers record the queries of apps that use it.
const sqlServerDriver = "sqlsrv"

var (
	errDBNameMissing       = errors.New("database name not configured (config/database.php or DB_DATABASE)")
	errDBUnsupportedDriver = errors.New("unsupported database driver")
)

// sqliteDirPerm is the mode of a database directory Open has to create:
// owner and group only, since it holds the app's data.
const sqliteDirPerm = 0o750

// sqliteDir and sqliteFile are where Laravel's stock config keeps the SQLite
// database, relative to the app root.
const (
	sqliteDir  = "database"
	sqliteFile = "database.sqlite"
)

// stockHost is where Laravel's stock config points when DB_HOST or
// REDIS_HOST is unset.
const stockHost = "127.0.0.1"

// Keys of config('database') this package reads.
const (
	defaultConnectionKey = "database.default"
	connectionsKey       = "database.connections."
	redisConfigKey       = "database.redis."
)

// Connection settings keys in config/database.php.
const (
	keyDatabase = "database"
	keyUsername = "username"
	keyPassword = "password"
)

// DB is an open handle on one of the app's databases. The caller owns it and
// must Close it.
type DB struct {
	*sql.DB

	Driver Driver
	// Schema is the schema name used for introspection.
	Schema string
	// Prefix is the connection's table prefix; empty when it has none.
	Prefix string
}

// Open opens a named database connection, or the default one when connection
// is empty. Settings come from config/database.php (fully parsed,
// env-resolved); when that can't be read they come from the DB_* .env
// variables.
func Open(ctx context.Context, proj *laravel.Project, connection string) (*DB, error) {
	return connect(ctx, proj, connection, sqliteReadWrite)
}

// sqliteAccess is the part of a SQLite data source name that says what its
// connections may do.
type sqliteAccess string

const (
	sqliteReadWrite sqliteAccess = ""
	sqliteReadOnly  sqliteAccess = "?_pragma=query_only(1)"
)

func connect(ctx context.Context, proj *laravel.Project, connection string, access sqliteAccess) (*DB, error) {
	settings := resolveSettings(ctx, proj, connection)
	driver := settingsDriver(settings)

	var (
		sqlDB  *sql.DB
		schema string
		err    error
	)

	switch driver {
	case MySQL:
		sqlDB, schema, err = openMySQL(settings)
	case PgSQL:
		sqlDB, schema, err = openPgSQL(settings)
	case SQLite:
		sqlDB, schema, err = openSQLite(proj, settings, access)
	default:
		return nil, fmt.Errorf(
			"%w %q (supported: mysql, mariadb, pgsql, sqlite)",
			errDBUnsupportedDriver,
			driver,
		)
	}

	if err != nil {
		return nil, err
	}

	return &DB{
		DB:     sqlDB,
		Driver: driver,
		Schema: schema,
		Prefix: laravel.PHPString(settings[laravel.PrefixKey]),
	}, nil
}

// OpenPinged opens a connection like Open and verifies it is reachable. On any
// failure the handle is closed and a descriptive error returned.
func OpenPinged(ctx context.Context, proj *laravel.Project, connection string) (*DB, error) {
	handle, err := Open(ctx, proj, connection)
	if err != nil {
		return nil, err
	}

	return handle.pinged(ctx)
}

// OpenReadOnly is OpenPinged for a handle whose SQLite connections refuse
// writes. The other servers refuse them in a read-only transaction.
func OpenReadOnly(ctx context.Context, proj *laravel.Project, connection string) (*DB, error) {
	handle, err := connect(ctx, proj, connection, sqliteReadOnly)
	if err != nil {
		return nil, err
	}

	return handle.pinged(ctx)
}

// pinged is db once its server answers; it is closed when that fails.
func (db *DB) pinged(ctx context.Context) (*DB, error) {
	err := db.PingContext(ctx)
	if err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("could not connect to database: %w", err)
	}

	return db, nil
}

// openMySQL opens a MySQL/MariaDB connection; the schema is the database name.
func openMySQL(settings map[string]any) (*sql.DB, string, error) {
	name := laravel.PHPString(settings[keyDatabase])
	if name == "" {
		return nil, "", errDBNameMissing
	}

	host := cmp.Or(laravel.PHPString(settings[laravel.HostKey]), stockHost)
	port := cmp.Or(laravel.PHPString(settings[laravel.PortKey]), "3306")
	mysqlCfg := mysql.NewConfig()
	mysqlCfg.User = laravel.PHPString(settings[keyUsername])
	mysqlCfg.Passwd = laravel.PHPString(settings[keyPassword])
	mysqlCfg.Net = "tcp"
	mysqlCfg.Addr = net.JoinHostPort(host, port)
	mysqlCfg.DBName = name
	mysqlCfg.ParseTime = true

	sqlDB, err := sql.Open(string(MySQL), mysqlCfg.FormatDSN())
	if err != nil {
		return nil, "", fmt.Errorf("open mysql connection: %w", err)
	}

	return sqlDB, name, nil
}

// openPgSQL opens a Postgres connection; the schema is the first
// of the search_path.
func openPgSQL(settings map[string]any) (*sql.DB, string, error) {
	name := laravel.PHPString(settings[keyDatabase])
	if name == "" {
		return nil, "", errDBNameMissing
	}

	host := cmp.Or(laravel.PHPString(settings[laravel.HostKey]), stockHost)
	port := cmp.Or(laravel.PHPString(settings[laravel.PortKey]), "5432")
	ssl := cmp.Or(laravel.PHPString(settings["sslmode"]), "prefer")
	schema := cmp.Or(laravel.PHPString(settings["search_path"]), "public")

	var dsn url.URL

	dsn.Scheme = "postgres"
	dsn.User = url.UserPassword(
		laravel.PHPString(settings[keyUsername]),
		laravel.PHPString(settings[keyPassword]),
	)
	dsn.Host = net.JoinHostPort(host, port)
	dsn.Path = "/" + name
	dsn.RawQuery = url.Values{"sslmode": {ssl}, "search_path": {schema}}.Encode()

	sqlDB, err := sql.Open("pgx", dsn.String())
	if err != nil {
		return nil, "", fmt.Errorf("open pgsql connection: %w", err)
	}

	first, _, _ := strings.Cut(schema, ",")

	return sqlDB, strings.Trim(first, `" `), nil
}

// openSQLite opens the app's SQLite file, creating its directory if needed.
func openSQLite(proj *laravel.Project, settings map[string]any, access sqliteAccess) (*sql.DB, string, error) {
	path := laravel.PHPString(settings[keyDatabase])
	if path == "" || path == ":memory:" {
		path = proj.Path(sqliteDir, sqliteFile)
	} else if !filepath.IsAbs(path) {
		path = proj.Path(path)
	}

	err := os.MkdirAll(filepath.Dir(path), sqliteDirPerm)
	if err != nil {
		return nil, "", fmt.Errorf("create sqlite database directory: %w", err)
	}

	sqlDB, err := sql.Open(string(SQLite), path+string(access))
	if err != nil {
		return nil, "", fmt.Errorf("open sqlite database: %w", err)
	}

	return sqlDB, "main", nil
}

// settingsFromConfig looks up one connection's settings in
// config/database.php, falling back to a PHP eval for connections defined via
// spreads or dynamic code.
func settingsFromConfig(ctx context.Context, proj *laravel.Project, connection string) (map[string]any, bool) {
	defaultConn, _ := proj.LookupConfigString(defaultConnectionKey)

	conn := cmp.Or(connection, defaultConn)
	if conn == "" {
		return nil, false
	}

	if static, _ := proj.Config(connectionsKey + conn); static.Found {
		if m, ok := static.Value.(map[string]any); ok {
			return m, true
		}
	}

	viaPHP, err := proj.ConfigViaPHP(ctx, connectionsKey+conn)
	if err != nil || !viaPHP.Found {
		return nil, false
	}

	m, ok := viaPHP.Value.(map[string]any)

	return m, ok
}

// resolveSettings returns the settings for one connection, preferring
// config/database.php and falling back to EnvSettings.
func resolveSettings(ctx context.Context, proj *laravel.Project, connection string) map[string]any {
	if settings, ok := settingsFromConfig(ctx, proj, connection); ok {
		return settings
	}

	return EnvSettings(proj, connection)
}

// EnvSettings synthesizes a connection's settings from the DB_* .env
// variables, as Laravel's stock config/database.php does. An empty connection
// means DB_CONNECTION, else mysql.
func EnvSettings(proj *laravel.Project, connection string) map[string]any {
	conn := connection
	if conn == "" {
		conn = proj.EnvOr("DB_CONNECTION", string(MySQL))
	}

	return map[string]any{
		laravel.DriverKey: conn,
		laravel.HostKey:   proj.EnvOr("DB_HOST", ""),
		laravel.PortKey:   proj.EnvOr("DB_PORT", ""),
		keyDatabase:       proj.EnvOr("DB_DATABASE", ""),
		keyUsername:       proj.EnvOr("DB_USERNAME", ""),
		keyPassword:       proj.EnvOr("DB_PASSWORD", ""),
	}
}

// ConnectionDriver is the driver a named connection, or the default one when
// connection is empty, is configured with. It does not connect.
func ConnectionDriver(ctx context.Context, proj *laravel.Project, connection string) Driver {
	return settingsDriver(resolveSettings(ctx, proj, connection))
}

func settingsDriver(settings map[string]any) Driver {
	return normalizeDriver(laravel.PHPString(settings[laravel.DriverKey]))
}

func normalizeDriver(name string) Driver {
	switch name {
	case string(MySQL), "mariadb":
		return MySQL
	case string(PgSQL), "postgres", "postgresql":
		return PgSQL
	case string(SQLite), "sqlite3":
		return SQLite
	default:
		return Driver(name)
	}
}

// Dialect is the SQL dialect the driver's server speaks.
func (d Driver) Dialect() (keywords.SQLDialect, error) {
	switch d {
	case MySQL:
		return keywords.DialectMySQL, nil
	case PgSQL:
		return keywords.DialectPostgreSQL, nil
	case SQLite:
		return keywords.DialectSQLite, nil
	case sqlServerDriver:
		return keywords.DialectSQLServer, nil
	default:
		return "", fmt.Errorf("%w %q: no known SQL dialect", errDBUnsupportedDriver, d)
	}
}
