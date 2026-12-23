package app

import (
	"context"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// state.go inspects live backend state: cache entries and queue/failed jobs,
// across the database, redis (via the built-in RESP client), and file backends.
// Connection/driver settings come from config/cache.php, config/queue.php and
// config/database.php (env-resolved), so it honors the `env` arg too — e.g.
// env=testing to look at the test database's queue.

// state tool kinds.
const (
	stateKindCache = "cache"
	stateKindQueue = "queue"
)

const (
	// stateDefaultName is Laravel's stock name for the cache's redis
	// connection and database table alike.
	stateDefaultName = "cache"
	// stateKeyStore is the result key naming the inspected cache store.
	stateKeyStore = "store"
	// stateArgKey is the state tool's argument naming the cache key to read.
	stateArgKey = "key"
	// stateArgQueue is the state tool's argument naming the queues to sample.
	stateArgQueue = "queue"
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

func state(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, err := resolveProject(ctx, req, argString(args, "env"))
	if err != nil {
		return toolResult{}, err
	}

	switch strings.ToLower(argString(args, "kind")) {
	case stateKindCache:
		return stateCache(ctx, proj, args)
	case stateKindQueue:
		return stateQueue(ctx, proj, args)
	default:
		return toolErrResult("Refused: `kind` is required (cache or queue)."), nil
	}
}

// Columns of Laravel's own tables the samples filter, order and decode by: the
// primary key of the jobs and failed_jobs tables and of the cache table, the
// queue a job waits on and its payload, which samples of every driver list.
const (
	jobIDColumn      = "id"
	cacheKeyColumn   = "key"
	jobQueueColumn   = "queue"
	jobPayloadColumn = "payload"
)
