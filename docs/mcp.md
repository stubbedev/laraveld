# MCP server

`laraveld mcp` is a fast, low-footprint MCP server for local Laravel
development. It consolidates and replaces
[laravel/boost](https://github.com/laravel/boost) and
[laravel-telescope-mcp](https://github.com/lucianotonet/laravel-telescope-mcp),
with no PHP package to install in your app.

- **stdio and HTTP** transports.
- **MCP roots** (and the `X-Mcp-Root` HTTP header) so one instance can serve
  many repos and worktrees.
- **Go-native** where possible: reads `.env`, `composer.lock`, `config/*.php`
  (parsed via a PHP AST, no PHP execution), log files, and talks to the database
  directly (mysql, mariadb, pgsql, sqlite). Falls back to `php` / `php artisan`
  only where the live app is unavoidable: `routes`, `artisan`, `tinker`,
  named-route `absolute_url`, and `config` / `db_connections` when a config uses
  array spreads or other dynamic code. Those run the PHP command of the app's
  `laraveld.yaml` (`php` by default, `LARAVELD_PHP` overrides it), read per
  app root and environment; while `laraveld.yaml` is invalid, a tool call on
  the app fails with its file, line and JSON pointer, and `doctor` reports it.
  `doctor` additionally runs `composer audit` when `composer` is present. Everything else, including `telescope_prune` (a direct
  `DELETE`), is pure Go.
- **Works without Telescope**: Telescope-backed tools degrade with a clear
  message; everything else keeps working.

### Client configuration

npm:

```json
{
  "mcpServers": {
    "laraveld": {
      "command": "npx",
      "args": ["-y", "@stubbedev/laraveld@latest", "mcp"]
    }
  }
}
```

Installed binary (Homebrew, Nix, Go, release archive):

```json
{
  "mcpServers": {
    "laraveld": {
      "command": "laraveld",
      "args": ["mcp"]
    }
  }
}
```

Composer:

```json
{
  "mcpServers": {
    "laraveld": {
      "command": "vendor/bin/laraveld",
      "args": ["mcp"]
    }
  }
}
```

`laraveld mcp install` writes the entry into the app's `.mcp.json`, in the form that
matches how you ran it: `vendor/bin/laraveld mcp install` writes the Composer
entry, `npx -y @stubbedev/laraveld@latest mcp install` the npm one. It keeps the
other settings in the file and corrects an entry that is out of date. The
Composer path is relative to the app, so the committed file works for every
teammate.

Configurations that start `laraveld` without a command keep working: with stdin
not a terminal, as an MCP client starts it, `laraveld` serves MCP on stdio, and
a top-level `--http` / `--http-path` is a spelling of `mcp --http`.

HTTP (several repos; the client names the project per request):

```sh
laraveld mcp --http                     # 127.0.0.1:8765/mcp
laraveld mcp --http=0.0.0.0:9000 --http-path=/laravel
# then call the endpoint with the header  X-Mcp-Root: /path/to/laravel-app
```

### Tools

All tools are exposed up front. Works on any Laravel app:

- `app_info`: PHP and Laravel versions, env, and the installed version of each composer package the app requires (`transitive=true` for every installed one).
- `doctor`: health check: missing `.env` / `APP_KEY`, stale config, route and event caches (which silently ignore source and `.env` edits), DB connectivity, vulnerable composer packages (`composer audit`), jobs pending while no `laraveld` worker group runs, and `laraveld.yaml` with its overlays (`env` selects `laraveld.<env>.yaml`, as for the other tools). Set `audit=false` to skip the network call.
- `profile`: per-request profiling: total time, query breakdown, slowest queries, and **N+1 detection** (statements that ran 2+ times after normalizing bound values). Queries that can't be parsed are grouped by their exact text and counted under `unnormalized`. Reads from **Telescope** (`telescope_entries`, grouped by request), or the **Clockwork** (`storage/clockwork`) / **Debugbar** (`storage/debugbar`) storage files when present. Auto-detects the source; no app boot.
- `state`: live backend state. `kind=cache` reads a cache entry (value and TTL) or, without a `key`, store stats and its keys; `kind=queue` reports the connection's driver and `scaling` (`autoscaled`, `fixed` or `none`), for an autoscaled one each queue's pending, reserved and delayed jobs and its waiting jobs (for beanstalkd the first of each queue, all it shows without taking them), for a failover connection each of its `connections`, and the latest failed jobs; `kind=failed` lists all failed jobs, latest first. Payloads are decoded. Backends: database, **redis** (built-in client, no dependency), file. Honors `env=testing`.
- `db_connections`: every configured connection (from `config/database.php`).
- `db_schema`: list tables, or describe one table's columns, indexes and foreign keys (honors the table prefix). An unknown table fails with the names that resemble it.
- `db_query`: **read-only** SQL (SELECT, SHOW, EXPLAIN, DESCRIBE, WITH, PRAGMA only). Returns the first 200 rows unless `limit` says otherwise.
  - Every tool that reads the app accepts `env=testing` (or any env name), for `db_*` to target the **test database**: it reads `.env.<env>` instead of `.env` when it exists, with `phpunit.xml` `<env>` entries over it for `testing`, matching how Laravel resolves config under tests.
- `models`: discover Eloquent models across `app/`, `app/Modules/`, `Modules/`, `src/` (AST parse, no PHP run). Lists class, table and relation count; `model` gives one model's file, table, fillable, casts, relationships and factory.
- `logs`: application and frontend logs. `source=app` (default) tails the newest `laravel*.log` (resolved via `config/logging.php`, honoring a custom `LOG_CHANNEL` or path and daily rotation), from `level` up and with stack traces shortened unless `full=true`; `source=error` returns the last entry of level error or worse, whole; `source=browser` tails `storage/logs/browser.log`; `source=dev` tails the output of the parts `laraveld` runs (every part, each line prefixed `name | `, or one with `name`). `search` keeps the entries or lines containing a text.
- `dev_status`: what `laraveld up`, `serve`, `queue`, `ws` or `run` runs for the app: each part's state (`starting`, `running`, `backoff`, `gave_up`, `stopped`), pid, port and URL, restarts and reloads with the last reason of each, and for queue groups the connection, `scaling`, the workers and, when autoscaled, pending, reserved and delayed jobs (absent for a fixed group), with `probe_error` when the last read of the backlog failed; a group on a failover connection runs as one part per connection it lists. With nothing running: `{"running": false}` and the command that starts it.
- `dev_restart`: restart parts by name (every part without `names`) and wait until they run again: a process restarts, a queue group drains its workers, a server `serve` does not run itself is reloaded.
- `routes`: `php artisan route:list` with the `path:line` of each controller method, filterable by `path`, `method`, `name` and `action`. The first 100 matches unless `limit` says otherwise, with the `total`; `middleware=true` adds the middleware.
- `config`: read any `config/*.php` value by dotted key (read as Laravel loads it, env-resolved); falls back to PHP for values that depend on code only PHP runs; omit the key to list config files.
- `absolute_url`: build a URL from `APP_URL` (path or named route).
- `artisan`: run allowlisted **read-only** artisan commands (`about`, `db:show`, `migrate:status`, `queue:failed`, `schedule:list`, `event:list`, and more).
- `docs_search`: search version-matched Laravel-ecosystem docs.
- `tinker`: execute arbitrary PHP in the app context (available when `laravel/tinker` is installed).

Requires Laravel Telescope (degrades gracefully when absent):

- `telescope`: query telemetry by type (`requests`, `queries`, `exceptions`,
  `jobs`, `mail`, `cache`, and more), with filters `slow`, `since_hours`, `tag`,
  `request_id`, and `id` (single entry, whole). Every type without `type`, so
  `request_id` alone lists all that one request, job or command did.
- `telescope_prune`: delete old Telescope entries (`hours`, default 24).

### Paging

`routes`, `db_query`, `telescope`, `profile` and `logs` answer in pages. An
answer with more to show ends in a `next_cursor`; the same call with that as
`cursor` returns the next page. `limit` and `format` may change between pages,
the other arguments may not.

- `telescope`, `profile`: older entries than the last one shown, so entries
  recorded meanwhile do not shift the pages.
- `logs`: further back in the same file, past the 2 MiB one page looks through.
  With `source=error`, the error before. A page of `source=dev` fails once the
  part dropped the lines it counted from; start over without the cursor.
- `routes`: the pages come from the list the first one read.
- `db_query`: runs the query again and skips the rows already shown. That needs
  a unique `ORDER BY` to be reliable; on a large table, continue with
  `WHERE id > <last id>` instead.
- `state`: further cache keys, waiting jobs or, with `kind=failed`, older
  failed jobs. Redis lists have no stable position: jobs taken off a queue
  between two pages shift the next one, and a key may appear twice. The first
  page of a failover connection has no further ones; name one of its
  connections.
- `docs_search`: searches again and continues after the last line shown. The
  search itself stops at `token_limit`; raise it for more.

An answer never exceeds 200 kB: a page that would ends at the last row that
fits, and its cursor continues from there.

### How config and models are read

Config is resolved the way Laravel loads it, without running PHP: the cached
`bootstrap/cache/config.php` (or `APP_CONFIG_CACHE`) when it exists, otherwise
the framework's defaults merged with the app's `config/*.php`, and the configs
that discovered packages and `bootstrap/providers.php` merge with
`mergeConfigFrom` (including `spatie/laravel-package-tools` packages).
`config/*.php` and model files are parsed with
[phpkit](https://github.com/stubbedev/phpkit), which reads current PHP syntax.
A value that depends on code only PHP runs, such as a method call or a key a
service provider writes, directly or through a static method it calls such as
`Horizon::use()`, is resolved through PHP instead.
