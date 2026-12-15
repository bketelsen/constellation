package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

// A database created by the first schema version migrates with events in it:
// the backfill may update the new column even though ordinary updates stay
// refused, and the old event is still there.
func TestRetentionMigrationKeepsExistingEvents(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, schemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO events (id, stream, seq, ts, type, data)
		VALUES ('01JF8Z5Y0Q4M3V7K2N6P9R1T3W', 'thread/1', 1, '2026-12-14T10:00:00Z', 'task.state', '{"state":"queued"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, "PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path, clock.NewFake(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // the test is over
	entries, err := s.EventsAfter(ctx, 0, nil, 10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("after migration: %v, %v; want 1 event", entries, err)
	}
	if _, err := rawDB(t, path).ExecContext(ctx, "UPDATE events SET seq = 2"); err == nil {
		t.Error("the update trigger is gone after migration")
	}
}

func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
