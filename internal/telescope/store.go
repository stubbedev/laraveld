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
	db   *dbconn.DB
	conn *sql.Conn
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

	store := &Store{db: handle, conn: conn}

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

func (f Filter) apply(query EntryQuery) EntryQuery {
	if f.Before != 0 {
		query = query.Where(Entries.Sequence.Lt(f.Before))
	}

	if f.Type != "" {
		query = query.Where(Entries.Type.Eq(f.Type))
	}

	if f.Batch != "" {
		query = query.Where(Entries.BatchID.Eq(f.Batch))
	}

	if f.Since != "" {
		query = query.Where(Entries.CreatedAt.Gte(f.Since))
	}

	for _, tag := range f.Tags {
		tagged := EntryTags.Query().Where(EntryTags.Tag.Eq(tag)).Subquery(EntryTags.EntryUUID)
		query = query.Where(Entries.UUID.InSub(tagged))
	}

	return query
}

// Newest is up to limit of the entries filter selects, the newest first.
func (s *Store) Newest(ctx context.Context, filter Filter, limit int) ([]Entry, error) {
	entries, err := filter.apply(s.query(ctx)).OrderBy(Entries.Sequence.Desc()).Limit(limit).Get()
	if err != nil {
		return nil, fmt.Errorf("list the Telescope entries: %w", err)
	}

	return entries, nil
}

// Find is the entry with uuid, and whether there is one.
func (s *Store) Find(ctx context.Context, uuid string) (Entry, bool, error) {
	entry, err := s.query(ctx).Where(Entries.UUID.Eq(uuid)).First()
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
		Select(Entries.BatchID, Entries.Content).
		Where(Entries.Type.Eq(kind), Entries.BatchID.In(batches...)).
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
			Where(Entries.CreatedAt.Lt(cutoff)).
			OrderBy(Entries.CreatedAt.Asc(), Entries.Sequence.Asc()).
			Limit(pruneBatch).
			Pluck(Entries.Sequence)
		if err != nil {
			return pruned, fmt.Errorf("find the next entries: %w", err)
		}

		if len(sequences) == 0 {
			return pruned, nil
		}

		_, err = s.query(ctx).Where(Entries.Sequence.In(sequences...)).Delete()
		if err != nil {
			return pruned, fmt.Errorf("delete %d entries: %w", len(sequences), err)
		}

		pruned += len(sequences)
	}
}

func (s *Store) query(ctx context.Context) EntryQuery {
	ctx, name := s.db.Driver.Bind(ctx, s.conn)

	return Entries.Query().On(name).WithContext(ctx)
}
