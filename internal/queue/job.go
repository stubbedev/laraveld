package queue

import (
	"github.com/stubbedev/storm/orm"

	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

//go:generate go tool ormgen

// Job is a job in the table of Laravel's database queue. Times are unix
// seconds, as Laravel stores them.
//
//orm:table jobs schema=Jobs timestamps=false
type Job struct {
	orm.Model

	ID       uint64 `db:"id,pk"`
	Queue    string `db:"queue"`
	Payload  string `db:"payload"`
	Attempts uint32 `db:"attempts"`
	// ReservedAt is when a worker took the job; NULL while none has.
	ReservedAt  int64 `db:"reserved_at,nullzero"`
	AvailableAt int64 `db:"available_at"`
	CreatedAt   int64 `db:"created_at"`
}

// JobsNamed are the jobs in the table name.
func JobsNamed(name string) JobsSchema {
	table := dbconn.Renamed(Jobs.Table, name)

	return JobsSchema{
		Table:       table,
		ID:          dbconn.ColumnOf(table, Jobs.ID),
		Queue:       dbconn.ColumnOf(table, Jobs.Queue),
		Payload:     dbconn.ColumnOf(table, Jobs.Payload),
		Attempts:    dbconn.ColumnOf(table, Jobs.Attempts),
		ReservedAt:  dbconn.ColumnOf(table, Jobs.ReservedAt),
		AvailableAt: dbconn.ColumnOf(table, Jobs.AvailableAt),
		CreatedAt:   dbconn.ColumnOf(table, Jobs.CreatedAt),
	}
}
