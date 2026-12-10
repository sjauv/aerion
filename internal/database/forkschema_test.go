package database

import (
	"path/filepath"
	"testing"
)

func TestForkSchema_AddsColumnWithoutBumpingVersion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	has, err := db.hasColumn("messages", "gm_thrid")
	if err != nil || !has {
		t.Fatalf("gm_thrid missing after Migrate: %v", err)
	}

	// Version must stay at upstream's highest migration so upstream builds
	// can still open this database and upstream's next migration still runs.
	var v int
	if err := db.QueryRow(`SELECT MAX(version) FROM migrations`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if want := migrations[len(migrations)-1].Version; v != want {
		t.Fatalf("schema version = %d, want upstream's %d", v, want)
	}

	// Idempotent across restarts.
	if err := db.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}
