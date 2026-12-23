package telescope

import "github.com/stubbedev/storm/orm"

// tables are Telescope's tables as one database connection names them.
type tables struct {
	entries EntriesSchema
	tags    EntryTagsSchema
}

// tablesWith are the tables of a connection that puts prefix before the name of
// every table.
func tablesWith(prefix string) tables {
	entries, tags := prefixed(prefix, Entries.Table), prefixed(prefix, EntryTags.Table)

	return tables{
		entries: EntriesSchema{
			Table:     entries,
			Sequence:  columnOf(entries, Entries.Sequence),
			UUID:      columnOf(entries, Entries.UUID),
			BatchID:   columnOf(entries, Entries.BatchID),
			Type:      columnOf(entries, Entries.Type),
			Content:   columnOf(entries, Entries.Content),
			CreatedAt: columnOf(entries, Entries.CreatedAt),
		},
		tags: EntryTagsSchema{
			Table:     tags,
			EntryUUID: columnOf(tags, EntryTags.EntryUUID),
			Tag:       columnOf(tags, EntryTags.Tag),
		},
	}
}

func prefixed[M any, K comparable](prefix string, table *orm.Table[M, K]) *orm.Table[M, K] {
	return &orm.Table[M, K]{
		Name:           prefix + table.Name,
		Connection:     table.Connection,
		PrimaryKey:     table.PrimaryKey,
		KeyType:        table.KeyType,
		CreatedAt:      table.CreatedAt,
		UpdatedAt:      table.UpdatedAt,
		DeletedAt:      table.DeletedAt,
		MorphAlias:     table.MorphAlias,
		TimePrecision:  table.TimePrecision,
		Columns:        table.Columns,
		VirtualColumns: table.VirtualColumns,
		NullZero:       table.NullZero,
		Field:          table.Field,
		State:          table.State,
	}
}

// columnOf is table's column with the name and field of column.
func columnOf[M any, K comparable, V any](table *orm.Table[M, K], column orm.Column[M, K, V]) orm.Column[M, K, V] {
	return orm.NewColumn(table, column.Name(), column.Ptr)
}
