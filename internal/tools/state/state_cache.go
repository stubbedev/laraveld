package state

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
	"github.com/stubbedev/laraveld/internal/loosejson"
	"github.com/stubbedev/laraveld/internal/mcptool"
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

func stateCache(ctx context.Context, proj *laravel.Project, args stateArgs) (listing, error) {
	name := args.Store
	if name == "" {
		name = proj.ConfigStringOr(
			"cache.default", proj.EnvOr("CACHE_STORE", proj.EnvOr("CACHE_DRIVER", string(cacheFile))),
		)
	}

	store := cacheStore{name: name, config: proj.ConfigMap("cache.stores." + name)}
	driver := cacheDriver(cmp.Or(laravel.PHPString(store.config[laravel.DriverKey]), name))

	switch driver {
	case cacheRedis:
		return stateCacheRedis(ctx, proj, store, args)
	case cacheDatabase:
		return stateCacheDatabase(ctx, proj, store, args)
	case cacheFile:
		return unlisted(stateCacheFile(proj, store, args.Key)), nil
	default:
		return unlisted(map[string]any{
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

func stateCacheRedis(ctx context.Context, proj *laravel.Project, store cacheStore, args stateArgs) (listing, error) {
	after, err := mcptool.Resume(args.Paging, resp.ScannedKey{Key: "", Primary: 0, Cursor: "", Skip: 0})
	if err != nil {
		return listing{}, fmt.Errorf("resume the keys: %w", err)
	}

	conn := cmp.Or(laravel.PHPString(store.config[laravel.ConnectionKey]), stateDefaultName)

	opened, err := dbconn.OpenRedis(proj, conn)
	if err != nil {
		return listing{}, fmt.Errorf("the cache's redis: %w", err)
	}

	redis, prefix := opened.Store, opened.Prefix+cachePrefix(proj, store)
	defer func() { _ = redis.Close() }()

	primaries, err := redis.Primaries(ctx)
	if err != nil {
		return listing{}, fmt.Errorf("connect to the cache's redis: %w", err)
	}

	out := map[string]any{
		stateKeyStore: store.name, laravel.DriverKey: cacheRedis, laravel.ConnectionKey: conn,
		"addresses": resp.Addrs(primaries), "db": primaries[0].DB, "key_prefix": prefix,
	}
	if args.Key != "" {
		found, lookupErr := redisCacheLookup(ctx, redis, prefix, args.Key)
		if lookupErr != nil {
			return listing{}, fmt.Errorf("look up %q in the cache's redis: %w", args.Key, lookupErr)
		}

		maps.Copy(out, found)

		return unlisted(out), nil
	}

	out["dbsize"], err = resp.DBSize(ctx, redis)
	if err != nil {
		return listing{}, fmt.Errorf("count the keys of the cache's redis: %w", err)
	}

	keys, err := resp.Scan(ctx, redis, resp.GlobEscape(prefix)+"*", after, int(args.Limit)+1)
	if err != nil {
		return listing{}, fmt.Errorf("list the keys of the cache's redis: %w", err)
	}

	return listed(out, "keys", keys, args.Limit,
		func(key resp.ScannedKey) any { return key.Key },
		func(key resp.ScannedKey) any { return key }), nil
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
			"key": candidate, "value": loosejson.Decode(val), "ttl_seconds": replies[1], "found": true,
		}, nil
	}

	return cacheNotFound(candidates), nil
}

func stateCacheDatabase(
	ctx context.Context,
	proj *laravel.Project,
	store cacheStore,
	args stateArgs,
) (listing, error) {
	after, err := mcptool.Resume(args.Paging, "")
	if err != nil {
		return listing{}, fmt.Errorf("resume the entries: %w", err)
	}

	read := databaseCacheRead(store, after, args.Limit+1)

	var candidates []string
	if args.Key != "" {
		candidates = cacheKeyCandidates(cachePrefix(proj, store), args.Key)
		read = databaseCacheLookupRead(store, candidates)
	}

	res, err := readTable(ctx, proj, read)
	if err != nil {
		return listing{}, err
	}

	out := map[string]any{stateKeyStore: store.name, laravel.DriverKey: cacheDatabase, laravel.TableKey: read.table}
	if candidates != nil {
		maps.Copy(out, databaseCacheLookup(rowsToMaps(res), candidates))

		return unlisted(out), nil
	}

	return listed(out, "entries", rowsToMaps(res), args.Limit,
		func(row map[string]any) any { return row },
		func(row map[string]any) any { return row[cacheKeyColumn] }), nil
}

// databaseCacheRead is the read of the first limit entries of store's cache
// table after the key after, by key.
func databaseCacheRead(store cacheStore, after string, limit uint32) tableRead {
	read := tableRead{
		conn:  laravel.PHPString(store.config[laravel.ConnectionKey]),
		table: cmp.Or(laravel.PHPString(store.config[laravel.TableKey]), stateDefaultName),
		oneOf: nil,
		order: sortKey{col: cacheKeyColumn, dir: sortAscending},
		after: nil,
		limit: limit,
	}
	if after != "" {
		read.after = after
	}

	return read
}

// databaseCacheLookupRead is the read of the entries of store with one of keys.
func databaseCacheLookupRead(store cacheStore, keys []string) tableRead {
	read := databaseCacheRead(store, "", uint32(len(keys))) //nolint:gosec // G115: the few names one entry can have
	read.oneOf = keys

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
	dir := cmp.Or(laravel.PHPString(store.config[keyPath]), proj.Path("storage", "framework", "cache", "data"))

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
