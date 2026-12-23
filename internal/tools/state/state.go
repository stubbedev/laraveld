// Package state has the tool that shows the live contents of an app's cache
// and queues, in the database, Redis or files.
package state

import (
	"context"
	"errors"
	"fmt"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// kind is the part of the backend the tool inspects.
type kind string

// The parts of the backend the tool inspects.
const (
	kindCache kind = "cache"
	kindQueue kind = "queue"
	// kindFailed is the failed jobs, which kindQueue shows only the latest of.
	kindFailed kind = "failed"
)

// Values are the parts of the backend the tool inspects.
func (kind) Values() []string {
	return []string{string(kindCache), string(kindQueue), string(kindFailed)}
}

//nolint:lll // struct tags cannot be wrapped
type stateArgs struct {
	workspace.AppArgs
	mcptool.Rendering
	mcptool.Paging

	Kind       kind   `json:"kind"                jsonschema:"What to inspect."`
	Key        string `json:"key,omitzero"        jsonschema:"cache: the cache key to read. Omit for store stats."`
	Store      string `json:"store,omitzero"      jsonschema:"cache: cache store name. Default: config('cache.default')."`
	Connection string `json:"connection,omitzero" jsonschema:"queue: connection name. Default: the app's own."`
	Queue      string `json:"queue,omitzero"      jsonschema:"queue: names, comma-separated. Default: the connection's."`
	Limit      int    `json:"limit,omitzero"      jsonschema:"Most keys or jobs to list."                                 maximum:"500" minimum:"1"`
}

// Register adds the tool to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "state",
		Description: "Inspect live backend state. kind=cache reads a cache entry (value + TTL) or, without a key, store " +
			"stats and its keys. kind=queue reports the `connection`, its `driver` and `scaling`: `autoscaled` when " +
			"laraveld reads the backlog, `fixed` for a driver it has no probe for (each group runs its min workers; no " +
			"counts), `none` for a driver that runs no worker (a `note` says why). For an autoscaled connection it " +
			"reports, per queue, `pending` (a worker could take it now: ready, delayed and due, or reserved by a worker " +
			"whose retry_after ran out), `reserved` (being processed now) and `delayed` (scheduled, not due yet), and " +
			"lists the waiting jobs where the driver can read them without taking them. A failover connection reports its " +
			"`driver` and `connections`, one such entry per connection it lists; name one to page through its " +
			"jobs. The latest failed jobs come with every connection, and kind=failed lists them all, latest first; " +
			"payloads are decoded. Resolves the store/connection from config (cache/queue/database) and " +
			"supports database, redis, and file backends.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, stateArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(), Paging: mcptool.FirstPage(),
		Kind: "", Key: "", Store: "", Connection: "", Queue: "", Limit: stateListed,
	}, func(ctx context.Context, proj *laravel.Project, args stateArgs) (mcptool.Result, error) {
		list, err := inspect(ctx, queueReader{proj: proj, now: apps.Now()}, args)
		if err != nil {
			return mcptool.Result{}, err
		}

		return list.result(args.Paging), nil
	})
}

func inspect(ctx context.Context, reader queueReader, args stateArgs) (listing, error) {
	switch args.Kind {
	case kindQueue:
		return stateQueue(ctx, reader, args)
	case kindFailed:
		return stateFailed(ctx, reader.proj, args)
	case kindCache:
		return stateCache(ctx, reader.proj, args)
	default:
		return listing{}, fmt.Errorf("%w %q", errUnknownKind, args.Kind)
	}
}

// Keys shared by results and the config maps they are built from.
const (
	keyNote     = "note"
	keyDatabase = "database"
	keyPath     = "path"
)

// cacheDriver is a cache store's driver as config/cache.php names it.
type cacheDriver string

// The cache drivers the tool inspects.
const (
	cacheRedis    cacheDriver = "redis"
	cacheDatabase cacheDriver = "database"
	cacheFile     cacheDriver = "file"
)

const (
	// stateDefaultName is Laravel's stock name for the cache's redis
	// connection and database table alike.
	stateDefaultName = "cache"
	// stateKeyStore is the result key naming the inspected cache store.
	stateKeyStore = "store"
	// stateKeyFile is the result key naming a file-cache entry's path.
	stateKeyFile = "file"
	// stateListed is how many keys or jobs a page lists by default.
	stateListed = 20
	// stateLatestFailed is how many failed jobs a queue shows beside its own.
	stateLatestFailed = 10
	// stateKeyQueues is the result key listing the inspected queues.
	stateKeyQueues = "queues"
	// stateKeyDepthsError is the result key for a failed backlog count.
	stateKeyDepthsError = "depths_error"
	// stateKeySample is the result key for the first waiting jobs.
	stateKeySample = "sample"
	// stateKeySampleError is the result key for a failed job sample.
	stateKeySampleError = "sample_error"
	// stateKeyConnectionError is the result key for a queue connection that
	// does not resolve.
	stateKeyConnectionError = "connection_error"
	// stateKeyConnections is the result key listing the connections a
	// failover queue connection stands for.
	stateKeyConnections = "connections"
	// stateKeyScaling is the result key for how laraveld runs a queue
	// connection's workers.
	stateKeyScaling = "scaling"
	// fileCacheExpiryLen is the length of the expiry timestamp that prefixes
	// every FileStore entry.
	fileCacheExpiryLen = 10
	// failedJobsConfigKey is the config Laravel's queue.failer is built from.
	failedJobsConfigKey = "queue.failed"
	// stateKeyFailed is the result key for the failed jobs count.
	stateKeyFailed = "failed"
	// stateKeyFailedCapped is the result key telling that more failed jobs
	// exist than the count reports.
	stateKeyFailedCapped = "failed_capped"
	// stateFailedCountLimit caps the failed jobs the count reads.
	stateFailedCountLimit = 1000
	// stateKeyFailedSample is the result key for the latest failed jobs.
	stateKeyFailedSample = "failed_sample"
	// stateKeyFailedError is the result key for unreadable failed jobs.
	stateKeyFailedError = "failed_error"
)

var (
	errUnknownKind         = errors.New("unknown kind")
	errStateUnsafeName     = errors.New("unsafe")
	errFailedNotInDatabase = errors.New("failed jobs are not stored in a database")
	errFailedNoTable       = errors.New("names no failed jobs table")
	errNoQueueSample       = errors.New("cannot list the waiting jobs of queue driver")
	errQueueHead           = errors.New("unexpected reply reading a queue head")
)

// Columns of Laravel's own tables the samples filter, order and decode by: the
// primary key of the jobs and failed_jobs tables and of the cache table, the
// queue a job waits on and its payload, which samples of every driver list.
const (
	jobIDColumn = "id"
	// jobReservedColumn is when a worker took the job, null while it waits.
	jobReservedColumn = "reserved_at"
	cacheKeyColumn    = "key"
	jobQueueColumn    = "queue"
	jobPayloadColumn  = "payload"
)
