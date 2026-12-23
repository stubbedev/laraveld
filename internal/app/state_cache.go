package app

import (
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // hashes file-cache paths like Laravel's FileStore; not a security primitive
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/resp"
)

func sha1Hex(s string) string {
	h := sha1.Sum([]byte(s)) //nolint:gosec // file-cache path hashing, not security

	return hex.EncodeToString(h[:])
}

// cacheStore is one of config/cache.php's stores.
type cacheStore struct {
	name   string
	config map[string]any
}

func stateCache(ctx context.Context, proj *laravel.Project, args map[string]any) (toolResult, error) {
	name := argString(args, "store")
	if name == "" {
		name = proj.ConfigStringOr(
			"cache.default", proj.EnvOr("CACHE_STORE", proj.EnvOr("CACHE_DRIVER", string(cacheFile))),
		)
	}

	store := cacheStore{name: name, config: proj.ConfigMap("cache.stores." + name)}
	driver := cacheDriver(cmp.Or(laravel.PHPString(store.config[laravel.DriverKey]), name))
	key := argString(args, stateArgKey)

	switch driver {
	case cacheRedis:
		return stateCacheRedis(ctx, proj, store, key)
	case cacheDatabase:
		return stateCacheDatabase(ctx, proj, store, key)
	case cacheFile:
		return jsonResult(ctx, stateCacheFile(proj, store, key)), nil
	default:
		return jsonResult(ctx, map[string]any{
			stateKeyStore: name, laravel.DriverKey: driver,
			keyNote: "live inspection supported for redis, database, file stores only",
		}), nil
	}
}

// cachePrefix is the prefix Laravel's cache puts in front of every key of
// store: the store's own prefix when it sets one, even an empty one, else
// cache.prefix, as CacheManager::getPrefix resolves it.
func cachePrefix(proj *laravel.Project, store cacheStore) string {
	if own := store.config[laravel.PrefixKey]; own != nil {
		return laravel.PHPString(own)
	}

	return proj.ConfigStringOr("cache.prefix", proj.EnvOr("CACHE_PREFIX", ""))
}

func stateCacheRedis(ctx context.Context, proj *laravel.Project, store cacheStore, key string) (toolResult, error) {
	conn := cmp.Or(laravel.PHPString(store.config[laravel.ConnectionKey]), stateDefaultName)

	opened, err := dbconn.OpenRedis(proj, conn)
	if err != nil {
		return toolResult{}, fmt.Errorf("the cache's redis: %w", err)
	}

	redis, prefix := opened.Store, opened.Prefix+cachePrefix(proj, store)
	defer func() { _ = redis.Close() }()

	primaries, err := redis.Primaries(ctx)
	if err != nil {
		return toolResult{}, fmt.Errorf("connect to the cache's redis: %w", err)
	}

	out := map[string]any{
		stateKeyStore: store.name, laravel.DriverKey: cacheRedis, laravel.ConnectionKey: conn,
		"addresses": resp.Addrs(primaries), "db": primaries[0].DB, "key_prefix": prefix,
	}
	if key != "" {
		found, lookupErr := redisCacheLookup(ctx, redis, prefix, key)
		if lookupErr != nil {
			return toolResult{}, fmt.Errorf("look up %q in the cache's redis: %w", key, lookupErr)
		}

		maps.Copy(out, found)

		return jsonResult(ctx, out), nil
	}

	out["dbsize"], err = resp.DBSize(ctx, redis)
	if err != nil {
		return toolResult{}, fmt.Errorf("count the keys of the cache's redis: %w", err)
	}

	out["sample_keys"], err = resp.Scan(ctx, redis, resp.GlobEscape(prefix)+"*", stateCacheSampleKeys)
	if err != nil {
		return toolResult{}, fmt.Errorf("sample the keys of the cache's redis: %w", err)
	}

	return jsonResult(ctx, out), nil
}

// cacheKeyCandidates are the keys a cache lookup of key tries, in order: with
// the cache prefix, then without it.
func cacheKeyCandidates(prefix, key string) []string {
	return slices.Compact([]string{prefix + key, key})
}

// cacheNotFound is the answer to a lookup that found none of candidates.
func cacheNotFound(candidates []string) map[string]any {
	return map[string]any{"found": false, "tried": candidates}
}

// redisCacheLookup is key's value and time to live, tried with and without
// the cache prefix.
func redisCacheLookup(ctx context.Context, store resp.Store, prefix, key string) (map[string]any, error) {
	candidates := cacheKeyCandidates(prefix, key)

	for _, candidate := range candidates {
		replies, err := store.Transact(ctx, [][]string{{resp.CommandGet, candidate}, {resp.CommandTTL, candidate}})
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", candidate, err)
		}

		val, found := replies[0].(string)
		if !found {
			continue
		}

		return map[string]any{
			"key": candidate, "value": decodeMaybe(val), "ttl_seconds": replies[1], "found": true,
		}, nil
	}

	return cacheNotFound(candidates), nil
}

func stateCacheDatabase(ctx context.Context, proj *laravel.Project, store cacheStore, key string) (toolResult, error) {
	read := databaseCacheRead(store, cachePrefix(proj, store), key)

	res, err := readTable(ctx, proj, read)
	if err != nil {
		return toolResult{}, err
	}

	out := map[string]any{stateKeyStore: store.name, laravel.DriverKey: cacheDatabase, laravel.TableKey: read.table}
	if read.filter == nil {
		out["entries"] = rowsToMaps(res)

		return jsonResult(ctx, out), nil
	}

	maps.Copy(out, databaseCacheLookup(rowsToMaps(res), read.filter.vals))

	return jsonResult(ctx, out), nil
}

// databaseCacheRead is the read of store's cache table: the rows of key's
// candidates, looked up by the table's primary key, or a sample of the first
// keys when key is empty.
func databaseCacheRead(store cacheStore, prefix, key string) tableRead {
	read := tableRead{
		conn:   laravel.PHPString(store.config[laravel.ConnectionKey]),
		table:  cmp.Or(laravel.PHPString(store.config[laravel.TableKey]), stateDefaultName),
		filter: nil,
		order:  sortKey{col: cacheKeyColumn, dir: sortAscending},
		limit:  stateCacheSampleKeys,
	}
	if key == "" {
		return read
	}

	candidates := cacheKeyCandidates(prefix, key)
	read.filter = &tableFilter{col: cacheKeyColumn, vals: candidates}
	read.limit = len(candidates)

	return read
}

// databaseCacheLookup is the row of the first of candidates that rows hold.
func databaseCacheLookup(rows []map[string]any, candidates []string) map[string]any {
	for _, candidate := range candidates {
		idx := slices.IndexFunc(rows, func(row map[string]any) bool { return row[cacheKeyColumn] == candidate })
		if idx >= 0 {
			found := maps.Clone(rows[idx])
			found["found"] = true

			return found
		}
	}

	return cacheNotFound(candidates)
}

func stateCacheFile(proj *laravel.Project, store cacheStore, key string) map[string]any {
	dir := cmp.Or(laravel.PHPString(store.config[keyPath]), proj.Path(storageDir, "framework", "cache", "data"))

	out := map[string]any{stateKeyStore: store.name, laravel.DriverKey: cacheFile, keyPath: dir}
	if key == "" {
		out["files"] = countFiles(dir)
		out[keyNote] = "pass a key to read its value"

		return out
	}
	// FileStore path: sha1(prefix+key) chunked into /AA/BB/<hash>. The prefix the
	// store sees is version-dependent, so try with and without the prefix.
	for _, candidate := range []string{key, cachePrefix(proj, store) + key} {
		path := fileCachePath(dir, candidate)

		raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the app's own file-cache entry is the point
		if err != nil {
			continue
		}

		out["key"], out[stateKeyFile], out["value"], out["found"] = candidate, path, string(
			raw[min(len(raw), fileCacheExpiryLen):],
		), true
		out[keyNote] = "value is PHP-serialized (returned raw)"

		return out
	}

	out["found"] = false

	return out
}

func fileCachePath(dir, key string) string {
	h := sha1Hex(key)

	return filepath.Join(dir, h[0:2], h[2:4], h)
}

func countFiles(dir string) int {
	count := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			count++
		}

		return nil
	})

	return count
}
