package laravel

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"
)

type cacheEntry struct {
	modNano int64 // modtime unix-nanos
	size    int64
	val     any
}

type cacheKey struct {
	path   string
	result reflect.Type
}

// Cache maps an absolute file path and the type it is read into to its last
// parse result, so Projects built per call skip re-parsing unchanged files and
// a file read two ways keeps both. Keyed by absolute path, so roots never
// collide. Safe for concurrent use.
type Cache struct {
	mu      sync.RWMutex
	entries map[cacheKey]cacheEntry
}

// NewCache returns an empty Cache.
func NewCache() *Cache {
	return &Cache{mu: sync.RWMutex{}, entries: map[cacheKey]cacheEntry{}}
}

// loadCached returns parse(file) for the absolute path, reusing a cached result
// while the file's modtime and size are unchanged. The cached value MUST be
// treated as read-only by callers.
func loadCached[T any](cache *Cache, path string, parse func([]byte) (T, error)) (T, error) {
	return deriveCached(cache, path, func() (T, error) {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the project's own files is the point
		if err != nil {
			var zero T

			return zero, fmt.Errorf("load %s: %w", filepath.Base(path), err)
		}

		return parse(raw)
	})
}

// settled is how long ago a file must have changed for its result to be kept.
// A later change to the same size within the same tick of the file system's
// clock leaves no trace, and the slowest clocks tick every two seconds: exFAT,
// before HFS+ with one.
const settled = 2 * time.Second

// deriveCached is loadCached for a result derive reads for itself, valid while
// the file at path is unchanged.
func deriveCached[T any](cache *Cache, path string, derive func() (T, error)) (T, error) {
	var zero T

	info, err := os.Stat(path)
	if err != nil {
		return zero, fmt.Errorf("load %s: %w", filepath.Base(path), err)
	}

	modNano, size := info.ModTime().UnixNano(), info.Size()
	key := cacheKey{path: path, result: reflect.TypeFor[T]()}

	cache.mu.RLock()

	entry, cached := cache.entries[key]

	cache.mu.RUnlock()

	if cached && entry.modNano == modNano && entry.size == size {
		if val, isT := entry.val.(T); isT {
			return val, nil
		}
	}

	val, err := derive()
	if err != nil {
		return zero, err
	}

	if time.Since(info.ModTime()) < settled {
		return val, nil
	}

	cache.mu.Lock()
	cache.entries[key] = cacheEntry{modNano: modNano, size: size, val: val}
	cache.mu.Unlock()

	return val, nil
}
