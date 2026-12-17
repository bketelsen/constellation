// Package store keeps the Hub's state in SQLite: the event log, which is append-only but for old
// transcripts (removals.go), the project registry and the changes that
// wait for the owner, the tasks with their leases, the deliveries, the registered
// runners, the paired browsers, the token hashes and the approved plugins. Every change of a task or a
// delivery and the event that reports it are one transaction.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/bketelsen/constellation/internal/clock"
)

//go:embed schema.sql
var schemaSQL string

//go:embed projects.sql
var projectsSQL string

//go:embed plugins.sql
var pluginsSQL string

//go:embed texts.sql
var textsSQL string

//go:embed deliveries.sql
var deliveriesSQL string

//go:embed limits.sql
var limitsSQL string

// migrations[i] takes the database from version i to i+1.
var migrations = []string{schemaSQL, projectsSQL, pluginsSQL, deliveriesSQL, limitsSQL, textsSQL, drainSQL, browsersSQL, kindsSQL, namesSQL, changesSQL, approvalsSQL, orderSQL, pushSQL, removalsSQL, proposalsSQL, mergesSQL, chiefSQL, updatersSQL, refsSQL, callsSQL, ordersSQL, newIssuesSQL, refinementsSQL, chiefsSQL, tapsSQL, stewardsSQL, looksSQL}

// Store is the Hub's database. Its methods are safe for concurrent use.
type Store struct {
	path  string
	clock clock.Clock
	// SQLite has one writer at a time, so writes share one connection and wait
	// in Go. WAL lets the readers work at the same time.
	write, read *sql.DB

	lock *os.File // <path>.lock while a Hub owns the database

	writeMu sync.Mutex // serializes write transactions, including event batches

	appendMu sync.Mutex
	pending  []*eventRequest
	batching bool
	// enqueueHook lets a test wait for an explicit signal that a request has
	// joined the batch queue instead of polling on wall-clock time.
	enqueueHook func(*eventRequest)

	mu      sync.Mutex
	changed chan struct{}

	specs specCache
}

// Open opens or creates the database file.
func Open(ctx context.Context, path string, c clock.Clock) (*Store, error) {
	// Created here so that only this user can read it; SQLite gives its -wal and
	// -shm files the same mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	s := &Store{path: path, clock: c, changed: make(chan struct{})}
	// synchronous=FULL: an event is on disk before its runner forgets it.
	pragmas := "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)"
	if s.write, err = sql.Open("sqlite", dsn(path, pragmas+"&_txlock=immediate")); err != nil {
		return nil, err
	}
	s.write.SetMaxOpenConns(1)
	if s.read, err = sql.Open("sqlite", dsn(path, "_pragma=busy_timeout(5000)&_pragma=query_only(1)")); err != nil {
		return nil, errors.Join(err, s.write.Close())
	}
	if err := s.migrate(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), s.Close())
	}
	return s, nil
}

func dsn(path, query string) string {
	return (&url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: query}).String()
}

// Close closes the database and releases the Hub lock, if held.
func (s *Store) Close() error {
	err := errors.Join(s.read.Close(), s.write.Close())
	return errors.Join(err, s.Unlock())
}

// lockPath resolves symlinks and makes the database path absolute before
// deriving <db>.lock, so two paths to the same database share one lock.
func lockPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return real + ".lock", nil
}

// Lock makes this process the only Hub on the database. The lock is an OS file
// lock on <path>.lock, so another hubd fails to start instead of running a
// second scheduler on the same tasks. Token commands do not take it: they only
// open the database.
func (s *Store) Lock() error {
	if s.lock != nil {
		return fmt.Errorf("database %s is already locked by this process", s.path)
	}
	f, err := lockDatabase(s.path)
	if err != nil {
		return err
	}
	s.lock = f
	return nil
}

// Unlock releases the Hub lock. It is safe to call when the lock is not held.
func (s *Store) Unlock() error {
	if s.lock == nil {
		return nil
	}
	f := s.lock
	s.lock = nil
	return unlockDatabase(f)
}

func (s *Store) migrate(ctx context.Context) error {
	return s.tx(ctx, func(tx *tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return fmt.Errorf("database version %d is newer than this program's %d", version, len(migrations))
		}
		for _, m := range migrations[version:] {
			if _, err := tx.ExecContext(ctx, m); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(migrations)))
		return err
	})
}

// tx is a write transaction. It notes whether the log grew.
type tx struct {
	*sql.Tx
	appended bool
}

func (s *Store) tx(ctx context.Context, f func(*tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.txLocked(ctx, f)
}

func (s *Store) txLocked(ctx context.Context, f func(*tx) error) error {
	t, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	tx := &tx{Tx: t}
	if err := f(tx); err != nil {
		return errors.Join(err, t.Rollback())
	}
	if err := t.Commit(); err != nil {
		return err
	}
	if tx.appended {
		s.mu.Lock()
		close(s.changed)
		s.changed = make(chan struct{})
		s.mu.Unlock()
	}
	return nil
}

// Changed returns a channel that closes when the log grows. Take it before
// reading the log: then no event falls between the read and the wait.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}
