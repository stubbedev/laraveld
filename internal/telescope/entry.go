// Package telescope reads and prunes the entries Laravel Telescope records in
// a database.
package telescope

import (
	"database/sql/driver"
	"fmt"
	"time"

	"github.com/stubbedev/storm/orm"
)

//go:generate go tool ormgen

// Entry is something Telescope recorded.
//
//orm:table telescope_entries schema=Entries timestamps=false
type Entry struct {
	orm.Model

	Sequence uint64 `db:"sequence,pk"`
	UUID     string `db:"uuid"`
	// BatchID is shared by the entries of one request, command or job.
	BatchID   string    `db:"batch_id"`
	Type      string    `db:"type"`
	Content   string    `db:"content"`
	CreatedAt Timestamp `db:"created_at"`
}

// EntryTag is a tag of the entry with the UUID EntryUUID.
//
//orm:table telescope_entries_tags schema=EntryTags
type EntryTag struct {
	orm.Model

	EntryUUID string `db:"entry_uuid"`
	Tag       string `db:"tag"`
}

// Timestamp is a time as Laravel writes it: without a zone, in the app's own.
//
//nolint:recvcheck // sql.Scanner writes through a pointer, driver.Valuer is asked of the value
type Timestamp string

// TimestampOf is the Timestamp of at in at's zone.
func TimestampOf(at time.Time) Timestamp { return Timestamp(at.Format(time.DateTime)) }

// Scan reads a database's value.
func (t *Timestamp) Scan(value any) error {
	switch typed := value.(type) {
	case nil:
		*t = ""
	case time.Time:
		*t = TimestampOf(typed)
	case []byte:
		*t = Timestamp(typed)
	case string:
		*t = Timestamp(typed)
	default:
		return fmt.Errorf("%w %T", errTimestampType, value)
	}

	return nil
}

// Value is the text to compare a database's times with.
func (t Timestamp) Value() (driver.Value, error) { return string(t), nil }
