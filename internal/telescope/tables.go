package telescope

import "github.com/stubbedev/laraveld/internal/laravel/dbconn"

// tables are Telescope's tables as one database connection names them.
type tables struct {
	entries EntriesSchema
	tags    EntryTagsSchema
}

// tablesWith are the tables of a connection that puts prefix before the name of
// every table.
func tablesWith(prefix string) tables {
	entries := dbconn.Renamed(Entries.Table, prefix+Entries.Name)
	tags := dbconn.Renamed(EntryTags.Table, prefix+EntryTags.Name)

	return tables{
		entries: EntriesSchema{
			Table:     entries,
			Sequence:  dbconn.ColumnOf(entries, Entries.Sequence),
			UUID:      dbconn.ColumnOf(entries, Entries.UUID),
			BatchID:   dbconn.ColumnOf(entries, Entries.BatchID),
			Type:      dbconn.ColumnOf(entries, Entries.Type),
			Content:   dbconn.ColumnOf(entries, Entries.Content),
			CreatedAt: dbconn.ColumnOf(entries, Entries.CreatedAt),
		},
		tags: EntryTagsSchema{
			Table:     tags,
			EntryUUID: dbconn.ColumnOf(tags, EntryTags.EntryUUID),
			Tag:       dbconn.ColumnOf(tags, EntryTags.Tag),
		},
	}
}
