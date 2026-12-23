package database

import (
	"slices"
	"testing"
)

func TestSimilarNamesPutsTheClosestFirst(t *testing.T) {
	t.Parallel()

	tables := []string{"client_role_users", "orders", "user_roles", "users"}

	for name, want := range map[string][]string{
		"user":       {"users", "user_roles", "client_role_users"},
		"Order_item": {"orders"},
		"invoices":   {},
	} {
		if got := similarNames(tables, name); !slices.Equal(got, want) {
			t.Errorf("similarNames(%s) = %v, want %v", name, got, want)
		}
	}
}
