package telescope

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/stubbedev/storm/orm"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

var (
	// ErrUnavailable is an error of Open for a database without Telescope's
	// tables.
	ErrUnavailable   = errors.New("telescope_entries table not found")
	errTimestampType = errors.New("a time cannot be read from a")
)

// Store is the entries in a database, read over one connection to it.
type Store struct {
	db     *dbconn.DB
	conn   *sql.Conn
	tables tables
}

// Open opens the entries in the database connection name of proj, the default
// one when name is empty.
func Open(ctx context.Context, proj *laravel.Project, name string) (*Store, error) {
	handle, err := dbconn.OpenPinged(ctx, proj, name)
	if err != nil {
		return nil, fmt.Errorf("open the telescope database: %w", err)
	}

	conn, err := handle.Conn(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("connect to the telescope database: %w", err), handle.Close())
	}

	store := &Store{db: handle, conn: conn, tables: tablesWith(handle.Prefix)}

	_, err = store.query(ctx).Exists()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: %w", ErrUnavailable, err), store.Close())
	}

	return store, nil
}

// Close closes the connection and its database handle.
func (s *Store) Close() error { return errors.Join(s.conn.Close(), s.db.Close()) }

// Filter selects entries; its zero fields select all.
type Filter struct {
	// Before keeps the entries recorded before the one with this sequence.
	Before uint64
	Type   string
	Batch  string
	Since  Timestamp
	// Tags keeps the entries that carry every one of these.
	Tags []string
}

// Newest is up to limit of the entries filter selects, the newest first.
func (s *Store) Newest(ctx context.Context, filter Filter, limit int) ([]Entry, error) {
	entries, err := s.selected(ctx, filter).OrderBy(s.tables.entries.Sequence.Desc()).Limit(limit).Get()
	if err != nil {
		return nil, fmt.Errorf("list the Telescope entries: %w", err)
	}

	return entries, nil
}

// Find is the entry with uuid, and whether there is one.
func (s *Store) Find(ctx context.Context, uuid string) (Entry, bool, error) {
	entry, err := s.query(ctx).Where(s.tables.entries.UUID.Eq(uuid)).First()
	if errors.Is(err, orm.ErrNotFound) {
		return entry, false, nil
	}

	if err != nil {
		return entry, false, fmt.Errorf("read the Telescope entry %s: %w", uuid, err)
	}

	return entry, true, nil
}

// InBatches is the batch and content of every entry of kind in batches.
func (s *Store) InBatches(ctx context.Context, kind string, batches []string) ([]Entry, error) {
	entries, err := s.query(ctx).
		Select(s.tables.entries.BatchID, s.tables.entries.Content).
		Where(s.tables.entries.Type.Eq(kind), s.tables.entries.BatchID.In(batches...)).
		Get()
	if err != nil {
		return nil, fmt.Errorf("read the %s entries of %d batches: %w", kind, len(batches), err)
	}

	return entries, nil
}

// pruneBatch is how many entries one statement deletes, which bounds how long
// it holds its locks while the app records.
const pruneBatch = 1000

// Prune deletes the entries created before cutoff and returns how many it
// deleted. Their tags go with them, by the foreign key.
func (s *Store) Prune(ctx context.Context, cutoff Timestamp) (int, error) {
	for pruned := 0; ; {
		sequences, err := s.query(ctx).
			Where(s.tables.entries.CreatedAt.Lt(cutoff)).
			OrderBy(s.tables.entries.CreatedAt.Asc(), s.tables.entries.Sequence.Asc()).
			Limit(pruneBatch).
			Pluck(s.tables.entries.Sequence)
		if err != nil {
			return pruned, fmt.Errorf("find the next entries: %w", err)
		}

		if len(sequences) == 0 {
			return pruned, nil
		}

		_, err = s.query(ctx).Where(s.tables.entries.Sequence.In(sequences...)).Delete()
		if err != nil {
			return pruned, fmt.Errorf("delete %d entries: %w", len(sequences), err)
		}

		pruned += len(sequences)
	}
}

func (s *Store) query(ctx context.Context) EntryQuery {
	ctx, name := s.db.Driver.Bind(ctx, s.conn)

	return s.tables.entries.Query().On(name).WithContext(ctx)
}

// selected is the query for the entries filter selects.
func (s *Store) selected(ctx context.Context, filter Filter) EntryQuery {
	query, entries, tags := s.query(ctx), s.tables.entries, s.tables.tags

	if filter.Before != 0 {
		query = query.Where(entries.Sequence.Lt(filter.Before))
	}

	if filter.Type != "" {
		query = query.Where(entries.Type.Eq(filter.Type))
	}

	if filter.Batch != "" {
		query = query.Where(entries.BatchID.Eq(filter.Batch))
	}

	if filter.Since != "" {
		query = query.Where(entries.CreatedAt.Gte(filter.Since))
	}

	for _, tag := range filter.Tags {
		tagged := tags.Query().Where(tags.Tag.Eq(tag)).Subquery(tags.EntryUUID)
		query = query.Where(entries.UUID.InSub(tagged))
	}

	return query
}
