// Package state has the tool that shows the live contents of an app's cache
// and queues, in the database, Redis or files.
package state

import (
	"context"
	"errors"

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
)

// Values are the parts of the backend the tool inspects.
func (kind) Values() []string { return []string{string(kindCache), string(kindQueue)} }

type stateArgs struct {
	workspace.AppArgs
	mcptool.Rendering

	Kind       kind   `json:"kind"                jsonschema:"What to inspect."`
	Key        string `json:"key,omitzero"        jsonschema:"cache: the cache key to read. Omit for store stats."`
	Store      string `json:"store,omitzero"      jsonschema:"cache: cache store name. Default: config('cache.default')."`
	Connection string `json:"connection,omitzero" jsonschema:"queue: connection name. Default: the app's own."`
	Queue      string `json:"queue,omitzero"      jsonschema:"queue: names, comma-separated. Default: the connection's."`
}

// Register adds the tool to set.
func Register(set *mcptool.Set, apps *workspace.Workspace) {
	workspace.AddTool(apps, set, mcptool.Spec{
		Name: "state",
		Description: "Inspect live backend state. kind=cache reads a cache entry (value + TTL) or, without a key, store " +
			"stats/sample keys. kind=queue reports the `connection`, its `driver` and `scaling`: `autoscaled` when " +
			"laraveld reads the backlog, `fixed` for a driver it has no probe for (each group runs its min workers; no " +
			"counts), `none` for a driver that runs no worker (a `note` says why). For an autoscaled connection it " +
			"reports, per queue, `pending` (a worker could take it now: ready, delayed and due, or reserved by a worker " +
			"whose retry_after ran out), `reserved` (being processed now) and `delayed` (scheduled, not due yet), and a " +
			"sample of waiting jobs where the driver can peek without taking them. A failover connection reports its " +
			"`driver` and `connections`, one such entry per connection it lists. Recent failed jobs come with every " +
			"connection; payloads are decoded. Resolves the store/connection from config (cache/queue/database) and " +
			"supports database, redis, and file backends.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Local,
	}, stateArgs{
		AppArgs: workspace.LiveApp(), Rendering: mcptool.InTOON(),
		Kind: "", Key: "", Store: "", Connection: "", Queue: "",
	}, func(ctx context.Context, proj *laravel.Project, args stateArgs) (mcptool.Result, error) {
		if args.Kind == kindQueue {
			return mcptool.Data(stateQueue(ctx, queueReader{proj: proj, now: apps.Now()}, args)), nil
		}

		cache, err := stateCache(ctx, proj, args)
		if err != nil {
			return mcptool.Result{}, err
		}

		return mcptool.Data(cache), nil
	})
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
	// stateCacheSampleKeys caps the key sample a cache overview lists.
	stateCacheSampleKeys = 50
	// stateQueueSampleSize caps the waiting and failed jobs a queue shows.
	stateQueueSampleSize = 10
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
	jobIDColumn      = "id"
	cacheKeyColumn   = "key"
	jobQueueColumn   = "queue"
	jobPayloadColumn = "payload"
)
