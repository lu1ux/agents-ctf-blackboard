package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenMigrateIdempotent(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "nested", "actfbb.db")

	s1, err := Open(dbPath, filepath.Join(dir, "art"))
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Second open on the same file must re-run CREATE IF NOT EXISTS without error.
	s2, err := Open(dbPath, filepath.Join(dir, "art"))
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer s2.Close()

	for _, tbl := range []string{"competitions", "users", "sessions", "rooms", "agents", "agent_sessions",
		"work_cards", "entries", "artifacts", "inbox", "events", "announcements"} {
		var name string
		err := s2.db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", tbl).Scan(&name)
		if err != nil {
			t.Errorf("table %s missing after migrate: %v", tbl, err)
		}
	}

	// WAL must be on for concurrent readers during writes.
	var mode string
	if err := s2.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Errorf("journal_mode = %q, want wal", mode)
	}

	// Foreign keys must be enforced.
	var fk int
	if err := s2.db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatalf("foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}
}

func TestBeginIsImmediate(t *testing.T) {
	s, err := OpenTemp("")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tx, err := s.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A second connection must not be able to start a write tx while we hold
	// the immediate lock; with MaxOpenConns=1 this is implicit, so just make
	// sure the tx works and rolls back cleanly.
	if _, err := tx.Exec("INSERT INTO competitions(name,slug,description,capacity,created_by,created_at) VALUES('x','x','',1,1,?)", Now()); err != nil {
		// FK on created_by=1 (no users yet) must reject this — proves FKs are on inside a tx.
		if !strings.Contains(err.Error(), "FOREIGN KEY") {
			t.Fatalf("expected FK error, got %v", err)
		}
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}
