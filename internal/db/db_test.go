package db

import (
	"path/filepath"
	"testing"
)

func TestPackagesDBOnlyContainsPackagesTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "packages.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Conn().Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if len(tables) != 1 || tables[0] != "packages" {
		t.Fatalf("unexpected tables: %v", tables)
	}
}
