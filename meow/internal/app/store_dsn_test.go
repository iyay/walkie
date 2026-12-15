package app

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// An incoming message writes keys to the store while a reaction is sent. Both go through
// transactions that may read before they write. With the old connection string the second one
// failed at once with SQLITE_BUSY and its reaction was lost. Here connection A holds a write
// transaction for a moment, and connection B must wait for it, not fail.
func TestStoreDSNWaitsForLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meow.db")
	open := func() *sql.DB {
		db, err := sql.Open("sqlite", storeDSN(path))
		if err != nil {
			t.Fatal(err)
		}
		// One connection each, so A and B are two real SQLite connections.
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b := open(), open()
	if _, err := a.Exec("CREATE TABLE keys (id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatal(err)
	}

	var fk int
	if err := b.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d (%v), want 1", fk, err)
	}

	txA, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := txA.Exec("INSERT INTO keys (v) VALUES ('a')"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		released <- txA.Commit()
	}()

	// B reads, then writes, while A still holds its write.
	txB, err := b.Begin()
	if err != nil {
		t.Fatalf("B could not begin while A held the lock: %v", err)
	}
	var n int
	if err := txB.QueryRow("SELECT count(*) FROM keys").Scan(&n); err != nil {
		txB.Rollback()
		t.Fatalf("B read: %v", err)
	}
	if _, err := txB.Exec("INSERT INTO keys (v) VALUES ('b')"); err != nil {
		txB.Rollback()
		t.Fatalf("B write: %v", err)
	}
	if err := txB.Commit(); err != nil {
		t.Fatalf("B commit: %v", err)
	}
	if err := <-released; err != nil {
		t.Fatalf("A commit: %v", err)
	}
}
