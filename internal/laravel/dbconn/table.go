package dbconn

import "github.com/stubbedev/storm/orm"

// Renamed is table under another name, as a connection's prefix or an app's
// config gives it.
func Renamed[M any, K comparable](table *orm.Table[M, K], name string) *orm.Table[M, K] {
	return &orm.Table[M, K]{
		Name:           name,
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

// ColumnOf is table's column with the name and field of column.
func ColumnOf[M any, K comparable, V any](table *orm.Table[M, K], column orm.Column[M, K, V]) orm.Column[M, K, V] {
	return orm.NewColumn(table, column.Name(), column.Ptr)
}
