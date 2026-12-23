package mcpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn/dbconntest"
	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
)

const (
	toolDBQuery        = "db_query"
	toolDBSchema       = "db_schema"
	toolLogs           = "logs"
	toolRoutes         = "routes"
	toolTelescope      = "telescope"
	toolTelescopePrune = "telescope_prune"
	sourceBrowser      = "browser"
	appLogFile         = "storage/logs/laravel.log"
	browserLogFile     = "storage/logs/browser.log"
	usersTable         = "users"
)

func sqliteConfig(path string) string {
	return `<?php return ['default' => 'sqlite', 'connections' => ['sqlite' => ['driver' => 'sqlite', 'database' => '` +
		path + `', 'password' => 'hunter2']]];`
}

func lockedPackage(name, version string) laraveltest.Files {
	return laraveltest.Files{
		laravel.ComposerLockFile: `{"packages":[{"name":"` + name + `","version":"` + version + `"}]}`,
	}
}

func databaseApp(t *testing.T, stmts ...string) laraveltest.Files {
	t.Helper()

	path, _ := dbconntest.SQLite(t, stmts...)

	return laraveltest.Files{laravel.AppConfigFile("database"): sqliteConfig(path)}
}

func TestConfigShowsSecretsOfTheLocalApp(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		laravel.AppConfigFile("app"):      `<?php return ['key' => 'base64:local', 'name' => 'Acme'];`,
		laravel.AppConfigFile("database"): sqliteConfig("db.sqlite"),
	}).check(t, map[string]toolCase{
		"one key":     ask("config", `{"key": "app.key"}`).shows("base64:local"),
		"whole file":  ask("config", `{"key": "app"}`).shows("base64:local", "Acme"),
		"listing":     ask("config", `{}`).shows("app", "database"),
		"connections": ask("db_connections", `{}`).shows("hunter2"),
	})
}

func TestConnectionsComeFromTheEnvWithoutADatabaseConfig(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		laravel.DotEnv: "DB_CONNECTION=mysql\nDB_DATABASE=acme\nDB_PASSWORD=hunter2\n",
	}).check(t, map[string]toolCase{
		"env": ask("db_connections", `{}`).shows("mysql", "acme", "hunter2", "could not be read"),
	})
}

func TestDatabaseToolsReadTheAppsDatabase(t *testing.T) {
	t.Parallel()

	newToolClient(t, databaseApp(t,
		`CREATE TABLE teams (id integer primary key)`,
		`CREATE TABLE users (id integer primary key, email varchar not null, team_id integer references teams (id))`,
		`CREATE INDEX users_email_index ON users (email)`,
		`INSERT INTO users (id, email) VALUES (1, 'ada@example.test')`,
	)).check(t, map[string]toolCase{
		"rows": ask(toolDBQuery, `{"query": "SELECT id, email FROM users"}`).
			shows("count: 1", "rows[1]{id,email}:", "1,ada@example.test"),
		"repeated column": ask(toolDBQuery, `{"query": "SELECT id, id FROM users"}`).shows("{id,id_2}"),
		"no rows": ask(
			toolDBQuery,
			`{"query": "SELECT email FROM users WHERE id = 2"}`,
		).shows("count: 0", "email"),
		"write refused": ask(toolDBQuery, `{"query": "DELETE FROM users"}`).shows("Refused", "DELETE").fails(),
		"second statement refused": ask(toolDBQuery, `{"query": "SELECT 1; DROP TABLE users"}`).
			shows("Refused").fails(),
		"query missing": ask(toolDBQuery, `{}`).shows("query").fails(),
		"unknown table": ask(toolDBQuery, `{"query": "SELECT id FROM missing"}`).shows("no such table").fails(),
		"tables":        ask(toolDBSchema, `{}`).shows(usersTable, "teams", "count: 2"),
		"one table": ask(toolDBSchema, `{"table": "users"}`).
			shows("email,varchar,false", "name: users_email_index", "foreign_table: teams"),
		"similar tables": ask(
			toolDBSchema,
			`{"table": "user"}`,
		).shows("no such table: user", "similar: users").
			fails(),
		"nothing similar": ask(toolDBSchema, `{"table": "orders"}`).shows("omit `table` to list all 2").fails(),
	})
}

func TestDBSchemaAddsTheTablePrefix(t *testing.T) {
	t.Parallel()

	path, _ := dbconntest.SQLite(t, `CREATE TABLE app_users (id integer primary key)`)

	newToolClient(t, laraveltest.Files{
		laravel.AppConfigFile("database"): `<?php return ['default' => 'sqlite', 'connections' => ['sqlite' => [` +
			`'driver' => 'sqlite', 'prefix' => 'app_', 'database' => '` + path + `']]];`,
	}).check(t, map[string]toolCase{
		"without prefix": ask(toolDBSchema, `{"table": "users"}`).shows("table: app_users"),
		"with prefix":    ask(toolDBSchema, `{"table": "app_users"}`).shows("table: app_users"),
	})
}

func TestDBQueryStopsAtTheRowLimit(t *testing.T) {
	t.Parallel()

	newToolClient(t, databaseApp(t)).check(t, map[string]toolCase{
		"truncated": ask(
			toolDBQuery,
			`{"query": "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 600) SELECT i FROM n"}`,
		).shows("count: 200", "next_cursor").
			hides("201"),
	})
}

const appLogText = `[2026-03-04 05:00:00] local.INFO: first
[2026-03-04 05:01:00] local.ERROR: broken
#0 /app/Broken.php(12)
[2026-03-04 05:02:00] local.INFO: last
`

func TestLogsReadsEachSource(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		appLogFile:     appLogText,
		browserLogFile: "one\ntwo\nthree\n",
	}).check(t, map[string]toolCase{
		"newest log": ask(toolLogs, `{}`).shows("[3]{timestamp,level,channel,message}:", "broken (+1 lines)", "last").
			hides("Broken.php(12)"),
		"full":              ask(toolLogs, `{"full": true}`).shows("Broken.php(12)"),
		"search":            ask(toolLogs, `{"search": "broken.PHP"}`).shows("broken").hides("first", "last"),
		"no match":          ask(toolLogs, `{"search": "nope"}`).shows("No matching log entries"),
		"browser search":    ask(toolLogs, `{"source": "browser", "search": "w"}`).shows("two").hides("one", "three"),
		"level":             ask(toolLogs, `{"level": "warning"}`).shows("broken").hides("first", "last"),
		"last only":         ask(toolLogs, `{"limit": 1}`).shows("last").hides("first", "broken"),
		"error":             ask(toolLogs, `{"source": "error"}`).shows("broken", "Broken.php(12)").hides("last"),
		sourceBrowser:       ask(toolLogs, `{"source": "browser", "limit": 2}`).shows("two\nthree").hides("one"),
		"dev without a run": ask(toolLogs, `{"source": "dev"}`).shows("nothing ever ran"),
		"unknown source":    ask(toolLogs, `{"source": "syslog"}`).shows("source").fails(),
	})
}

func TestLogsFollowsTheConfiguredChannel(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		laravel.AppConfigFile("logging"): `<?php return ['default' => 'stack', 'channels' => [
    'stack' => ['driver' => 'stack', 'channels' => ['daily']],
    'daily' => ['driver' => 'daily', 'path' => storage_path('logs/acme.log')],
]];`,
		"storage/logs/acme-2026-03-04.log": "[2026-03-04 05:00:00] local.INFO: from acme\n",
		appLogFile:                         "[2026-03-04 05:00:00] local.INFO: from laravel\n",
	}).check(t, map[string]toolCase{
		"daily": ask(toolLogs, `{}`).shows("from acme").hides("from laravel"),
	})
}

func TestLogsSaysWhenThereIsNone(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{}).check(t, map[string]toolCase{
		"no file":     ask(toolLogs, `{}`).shows("No application log"),
		sourceBrowser: ask(toolLogs, `{"source": "browser"}`).shows("No browser log"),
	})
}

const (
	userController = "app/Http/Controllers/UserController.php"
	routeListJSON  = `[
  {"domain":null,"method":"GET|HEAD","uri":"login","name":"login","action":"Closure","middleware":["web"]},
  {"domain":null,"method":"GET|HEAD","uri":"users/{user}","name":"users.show",
   "action":"App\\Http\\Controllers\\UserController@show","middleware":["web"]},
  {"domain":null,"method":"POST","uri":"api/users","name":"api.users.store",
   "action":"App\\Http\\Controllers\\UserController@store","middleware":["api"]}
]`
)

func TestAppInfoListsThePackagesTheAppRequires(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		laravel.ComposerManifestFile: `{"require": {"laravel/framework": "^12"}, "require-dev": {"pestphp/pest": "*"}}`,
		laravel.ComposerLockFile: `{"packages": [{"name": "laravel/framework", "version": "v12.3.0"},
			{"name": "psr/log", "version": "3.0.0"}], "packages-dev": [{"name": "pestphp/pest", "version": "v4.0.0"}]}`,
	}).check(t, map[string]toolCase{
		"required": ask("app_info", `{}`).
			shows("laravel_version: v12.3.0", "packages_installed: 3", "pestphp/pest,v4.0.0").hides("psr/log"),
		"transitive": ask("app_info", `{"transitive": true}`).shows("psr/log,3.0.0", "pestphp/pest"),
	})
}

func routesClient(t *testing.T) toolClient {
	t.Helper()

	return newToolClient(t, laraveltest.Files{
		devconfig.FileName:           scriptedPHP(t, "route:list --json", routeListJSON),
		laravel.ComposerManifestFile: `{"autoload":{"psr-4":{"App\\":"app/"}}}`,
		laravel.DotEnv:               "APP_URL=https://acme.test/\n",
		userController:               "<?php\nclass UserController\n{\n    public function show()\n    {\n    }\n}\n",
	})
}

func TestRoutesFiltersAndLocatesActions(t *testing.T) {
	t.Parallel()

	routesClient(t).check(t, map[string]toolCase{
		"all": ask(toolRoutes, `{}`).
			shows("total: 3", "routes[3]{method,uri,name,action,action_file,domain}:", "users.show", "api.users.store"),
		"first": ask(
			toolRoutes,
			`{"limit": 1}`,
		).shows("total: 3", "next_cursor", "login").
			hides("users.show"),
		"leading slash": ask(toolRoutes, `{"path": "/users"}`).shows("total: 2", "users.show", "api.users.store"),
		"whole path":    ask(toolRoutes, `{"path": "/login"}`).shows("total: 1", "login"),
		"action":        ask(toolRoutes, `{"action": "UserController@store"}`).shows("total: 1", "api.users.store"),
		"middleware":    ask(toolRoutes, `{"name": "login", "middleware": true}`).shows("web"),
		"path":          ask(toolRoutes, `{"path": "API/"}`).shows("api.users.store").hides("users.show", "login"),
		"method":        ask(toolRoutes, `{"method": "post"}`).shows("api.users.store").hides("users.show"),
		"name":          ask(toolRoutes, `{"name": "users.show"}`).shows(userController + ":4").hides("login"),
	})
}

func TestAbsoluteURL(t *testing.T) {
	t.Parallel()

	routesClient(t).check(t, map[string]toolCase{
		"root":          ask("absolute_url", `{}`).shows("https://acme.test/"),
		"path":          ask("absolute_url", `{"path": "/a/b"}`).shows("https://acme.test/a/b"),
		"route":         ask("absolute_url", `{"route": "login"}`).shows("https://acme.test/login"),
		"unknown route": ask("absolute_url", `{"route": "nope"}`).shows(`"nope" not found`).fails(),
	})
}

func TestArtisanRunsOnlyAllowlistedCommands(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{devconfig.FileName: scriptedPHP(t, "artisan about --only=cache", "Cache ok")}).
		check(t, map[string]toolCase{
			"allowed": ask("artisan", `{"command": "about", "args": ["--only=cache"]}`).shows("Cache ok"),
			"failure": ask("artisan", `{"command": "about"}`).shows("unexpected: artisan about").fails(),
			"refused": ask("artisan", `{"command": "migrate:fresh"}`).shows("Refused").fails(),
		})
}

func TestTinkerRunsCodeWhenInstalled(t *testing.T) {
	t.Parallel()

	php := scriptedPHP(t, "tinker --execute=echo 1;", "1")
	run := ask("tinker", `{"code": "echo 1;"}`).shows("1")

	installed := lockedPackage("laravel/tinker", "v2.10.0")
	installed[devconfig.FileName] = php
	newToolClient(t, installed).check(t, map[string]toolCase{"installed": run})

	newToolClient(t, laraveltest.Files{devconfig.FileName: php}).check(t, map[string]toolCase{
		"missing": ask("tinker", `{"code": "echo 1;"}`).shows("composer require --dev laravel/tinker").fails(),
	})
}

func TestModelsListsAndDescribes(t *testing.T) {
	t.Parallel()

	newToolClient(t, laraveltest.Files{
		"app/Models/User.php": `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class User extends Model
{
    protected $fillable = ['email'];
    public function posts() { return $this->hasMany(Post::class); }
}`,
		"app/Models/Post.php": `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class Post extends Model { protected $table = 'articles'; }`,
		"app/Models/UserSetting.php": `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class UserSetting extends Model {}`,
	}).check(t, map[string]toolCase{
		"list":            ask("models", `{}`).shows("User", "articles", "count: 3").hides("email"),
		"detail":          ask("models", `{"model": "user"}`).shows("email", "posts", "hasMany").hides("UserSetting"),
		"part of a class": ask("models", `{"model": "models"}`).shows("posts", "articles"),
		"unknown":         ask("models", `{"model": "Nope"}`).shows("No model matching"),
	})

	newToolClient(t, laraveltest.Files{}).check(t, map[string]toolCase{
		"without any": ask("models", `{}`).shows("No Eloquent models"),
	})
}

func telescopeApp(t *testing.T) laraveltest.Files {
	t.Helper()

	return databaseApp(t,
		`CREATE TABLE telescope_entries (sequence integer primary key, uuid varchar, batch_id varchar, type varchar, `+
			`content text, created_at datetime)`,
		`CREATE TABLE telescope_entries_tags (entry_uuid varchar, tag varchar)`,
		`INSERT INTO telescope_entries (uuid, batch_id, type, content, created_at) VALUES
('r-old', 'b-old', 'request',
 '{"method":"GET","uri":"/old","response_status":200,"duration":5}', '2026-03-01 00:00:00'),
('r-new', 'b-new', 'request',
 '{"method":"GET","uri":"/new","response_status":200,"duration":7}', '2026-03-04 05:00:00'),
('q-1', 'b-new', 'query',
 '{"sql":"select id from users where id = 1","time":"1.00","slow":false}', '2026-03-04 05:00:00'),
('q-2', 'b-new', 'query',
 '{"sql":"select id from users where id = 2","time":"250.00","slow":true}', '2026-03-04 05:00:00'),
('l-1', 'b-other', 'log', '{"level":"info","message":"later"}', '2026-03-04 05:01:00')`,
		`INSERT INTO telescope_entries_tags (entry_uuid, tag) VALUES ('q-1', 'Auth:1'), ('q-2', 'slow')`,
	)
}

func TestTelescopeListsAndFiltersEntries(t *testing.T) {
	t.Parallel()

	newToolClient(t, telescopeApp(t)).check(t, map[string]toolCase{
		"newest first": ask(toolTelescope, `{"type": "requests", "limit": 1}`).shows("r-new").hides("r-old"),
		"since":        ask(toolTelescope, `{"type": "requests", "since_hours": 2}`).shows("r-new").hides("r-old"),
		"slow":         ask(toolTelescope, `{"type": "queries", "slow": true}`).shows("q-2").hides("q-1"),
		"tag":          ask(toolTelescope, `{"type": "queries", "tag": "Auth:1"}`).shows("q-1").hides("q-2"),
		"request": ask(
			toolTelescope,
			`{"type": "requests", "request_id": "b-old"}`,
		).shows("r-old").
			hides("r-new"),
		"by id":               ask(toolTelescope, `{"type": "requests", "id": "r-old"}`).shows("/old"),
		"unknown id":          ask(toolTelescope, `{"type": "requests", "id": "nope"}`).shows("No Telescope entry"),
		"none":                ask(toolTelescope, `{"type": "mail"}`).shows("No matching Telescope"),
		"slow past the limit": ask(toolTelescope, `{"slow": true, "limit": 1}`).shows("q-2"),
		"whole request": ask(
			toolTelescope,
			`{"request_id": "b-new"}`,
		).shows("r-new", "q-1", "q-2").
			hides("r-old"),
		"unknown type": ask(toolTelescope, `{"type": "nope"}`).shows("type").fails(),
	})
}

func TestTelescopePruneDeletesOnlyOldEntries(t *testing.T) {
	t.Parallel()

	client := newToolClient(t, telescopeApp(t))

	got := client.call(t, toolTelescopePrune, `{"hours": 24}`)
	if got.isError || !strings.Contains(got.text, "Pruned 1 ") {
		t.Fatalf("telescope_prune = %+v, want one entry pruned", got)
	}

	client.check(t, map[string]toolCase{
		"rest": ask(toolTelescope, `{"type": "requests"}`).shows("r-new").hides("r-old"),
	})
}

func TestTelescopePruneDeletesMoreThanOneBatch(t *testing.T) {
	t.Parallel()

	app := databaseApp(t,
		`CREATE TABLE telescope_entries (sequence integer primary key, uuid varchar, batch_id varchar, type varchar, `+
			`content text, created_at datetime)`,
		`INSERT INTO telescope_entries (uuid, batch_id, type, content, created_at)
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2500)
SELECT 'u-' || i, 'b', 'log', '{}', '2026-03-01 00:00:00' FROM n`,
	)

	newToolClient(t, app).check(t, map[string]toolCase{
		"all": ask(toolTelescopePrune, `{}`).shows("Pruned 2500 "),
	})
}

func TestTelescopeSaysWhenItIsNotAvailable(t *testing.T) {
	t.Parallel()

	newToolClient(t, databaseApp(t)).check(t, map[string]toolCase{
		"list":  ask(toolTelescope, `{"type": "requests"}`).shows("not installed"),
		"prune": ask(toolTelescopePrune, `{}`).shows("not installed"),
	})
}

func TestProfileReadsEachRecorder(t *testing.T) {
	t.Parallel()

	newToolClient(t, telescopeApp(t)).check(t, map[string]toolCase{
		toolTelescope: ask(
			"profile",
			`{"limit": 1}`,
		).shows(toolTelescope, "/new", "n_plus_one", "250").
			hides("/old"),
		"no clockwork files": ask("profile", `{"source": "clockwork"}`).shows("No clockwork recordings"),
	})

	newToolClient(t, laraveltest.Files{
		"storage/clockwork/index": "",
		"storage/clockwork/1.json": `{"id":"1","method":"GET","uri":"/clock","responseDuration":3,` +
			`"databaseQueries":[{"query":"select 1","duration":1}]}`,
	}).check(t, map[string]toolCase{
		"detected clockwork": ask("profile", `{}`).shows("clockwork", "/clock"),
	})
}

func TestDocsSearchSendsTheInstalledPackages(t *testing.T) {
	t.Parallel()

	var body strings.Builder

	docs := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/docs" {
			http.NotFound(writer, req)

			return
		}

		_ = req.Write(&body)
		_, _ = writer.Write([]byte("# Queues"))
	}))
	t.Cleanup(docs.Close)

	client := newToolClientIn(
		t, lockedPackage(laravel.FrameworkPackage, "v12.3.0"), map[string]string{"LARAVELD_DOCS_URL": docs.URL},
	)

	got := client.call(t, "docs_search", `{"queries": ["queues", "*"], "query": "jobs"}`)
	if got.isError || got.text != "# Queues" {
		t.Fatalf("docs_search = %+v", got)
	}

	if !strings.Contains(body.String(), `"queries":["queues","jobs"]`) {
		t.Errorf("request = %s, want both queries and no *", body.String())
	}

	if want := `{"name":"` + laravel.FrameworkPackage + `","version":"12.x"}`; !strings.Contains(body.String(), want) {
		t.Errorf("request = %s, want it to contain %s", body.String(), want)
	}

	docs.Close()

	if got := client.call(t, "docs_search", `{"query": "jobs"}`); !got.isError {
		t.Errorf("docs_search without a server = %+v, want an error", got)
	}

	if got := client.call(t, "docs_search", `{}`); !got.isError {
		t.Errorf("docs_search without a query = %+v, want an error", got)
	}
}

type authCase struct {
	configured, header, value string
	want                      int
}

func TestAuthMiddlewareAdmitsOnlyTheToken(t *testing.T) {
	t.Parallel()

	const (
		token  = "s3cret"
		bearer = "Authorization"
	)

	next := http.HandlerFunc(
		func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusTeapot) },
	)

	for name, test := range map[string]authCase{
		"no token configured": {configured: "", header: "", value: "", want: http.StatusTeapot},
		"bearer":              {configured: token, header: bearer, value: "Bearer " + token, want: http.StatusTeapot},
		"token header":        {configured: token, header: "X-Mcp-Token", value: token, want: http.StatusTeapot},
		"none":                {configured: token, header: "", value: "", want: http.StatusUnauthorized},
		"wrong":               {configured: token, header: bearer, value: "Bearer nope", want: http.StatusUnauthorized},
		"prefix of the token": {configured: token, header: bearer, value: "Bearer s3c", want: http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, DefaultHTTPPath, nil)
			if test.header != "" {
				req.Header.Set(test.header, test.value)
			}

			got := httptest.NewRecorder()
			authMiddleware(test.configured, next).ServeHTTP(got, req)

			if got.Code != test.want {
				t.Errorf("status = %d, want %d", got.Code, test.want)
			}
		})
	}
}

func TestDoctorSkipsTheAuditOnlyWhenAskedTo(t *testing.T) {
	t.Parallel()

	newToolClient(t, databaseApp(t)).check(t, map[string]toolCase{
		"off": ask("doctor", `{"audit": false}`).shows("composer_audit", "not asked for"),
		"on":  ask("doctor", `{}`).shows("composer_audit").hides("not asked for"),
	})
}
