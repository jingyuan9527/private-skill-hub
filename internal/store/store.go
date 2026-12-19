package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const databaseFilename = "skill-web.db"

type Repository struct {
	ID          string
	CreatedAt   string
	DisplayName string
}

// Store owns the SQLite database and package file root in one persistent directory.
type Store struct {
	db        *sql.DB
	dataDir   string
	filesRoot string
}

func Open(dataDir string) (*Store, error) {
	absoluteDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve data directory: %w", err)
	}
	for _, directory := range []struct {
		path string
		name string
	}{
		{absoluteDir, "data directory"},
		{filepath.Join(absoluteDir, "files"), "files directory"},
	} {
		if err := os.MkdirAll(directory.path, 0o700); err != nil {
			return nil, fmt.Errorf("create %s: %w", directory.name, err)
		}
		if err := os.Chmod(directory.path, 0o700); err != nil {
			return nil, fmt.Errorf("restrict %s permissions: %w", directory.name, err)
		}
	}

	dbPath := filepath.Join(absoluteDir, databaseFilename)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	storage := &Store{
		db:        db,
		dataDir:   absoluteDir,
		filesRoot: filepath.Join(absoluteDir, "files"),
	}
	if err := storage.initialize(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return storage, nil
}

func (s *Store) initialize(ctx context.Context) error {
	for _, statement := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
	} {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("configure database: %w", err)
		}
	}
	if err := s.migrate(ctx); err != nil {
		return err
	}
	return s.ensureRepository(ctx)
}

var migrations = []string{
	`CREATE TABLE repository (
		singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
		id TEXT NOT NULL,
		created_at TEXT NOT NULL
	);`,
	`ALTER TABLE repository ADD COLUMN display_name TEXT NOT NULL DEFAULT '';`,
	`CREATE TABLE login_throttle (
		client_key TEXT PRIMARY KEY,
		failures INTEGER NOT NULL CHECK (failures >= 0),
		blocked_until TEXT NOT NULL
	);`,
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin database migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create migration history: %w", err)
	}
	var current int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
		return fmt.Errorf("read migration version: %w", err)
	}
	if current > len(migrations) {
		return errors.New("database schema is newer than this application")
	}
	for version := current; version < len(migrations); version++ {
		if _, err := tx.ExecContext(ctx, migrations[version]); err != nil {
			return fmt.Errorf("apply database migration %d: %w", version+1, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`,
			version+1, time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			return fmt.Errorf("record database migration %d: %w", version+1, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit database migrations: %w", err)
	}
	return nil
}

func (s *Store) ensureRepository(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin repository initialization: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM repository WHERE singleton = 1`).Scan(&count); err != nil {
		return fmt.Errorf("read repository identity: %w", err)
	}
	if count == 0 {
		id, err := randomID()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO repository(singleton, id, created_at) VALUES (1, ?, ?)`,
			id, time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			return fmt.Errorf("create repository identity: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit repository initialization: %w", err)
	}
	return nil
}

func randomID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate repository identity: %w", err)
	}
	return hex.EncodeToString(value), nil
}

func (s *Store) Repository(ctx context.Context) (Repository, error) {
	var repository Repository
	err := s.db.QueryRowContext(ctx,
		`SELECT id, created_at, display_name FROM repository WHERE singleton = 1`,
	).Scan(&repository.ID, &repository.CreatedAt, &repository.DisplayName)
	if err != nil {
		return Repository{}, fmt.Errorf("read repository identity: %w", err)
	}
	return repository, nil
}

func (s *Store) SetDisplayName(ctx context.Context, displayName string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE repository SET display_name = ? WHERE singleton = 1`,
		displayName,
	)
	if err != nil {
		return fmt.Errorf("update repository display name: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("verify repository display name update: %w", err)
	}
	if affected != 1 {
		return errors.New("repository identity is missing")
	}
	return nil
}

type LoginThrottle struct {
	Failures     int
	BlockedUntil time.Time
}

func (s *Store) LoginThrottle(ctx context.Context, clientKey string) (LoginThrottle, error) {
	var throttle LoginThrottle
	var blockedUntil string
	err := s.db.QueryRowContext(ctx,
		`SELECT failures, blocked_until FROM login_throttle WHERE client_key = ?`,
		clientKey,
	).Scan(&throttle.Failures, &blockedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return LoginThrottle{}, nil
	}
	if err != nil {
		return LoginThrottle{}, fmt.Errorf("read login throttle: %w", err)
	}
	if blockedUntil != "" {
		parsed, err := time.Parse(time.RFC3339Nano, blockedUntil)
		if err != nil {
			return LoginThrottle{}, fmt.Errorf("decode login throttle deadline: %w", err)
		}
		throttle.BlockedUntil = parsed
	}
	return throttle, nil
}

func (s *Store) RecordLoginFailure(ctx context.Context, clientKey string, blockedUntil time.Time) (LoginThrottle, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LoginThrottle{}, fmt.Errorf("begin login failure update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var failures int
	err = tx.QueryRowContext(ctx,
		`SELECT failures FROM login_throttle WHERE client_key = ?`, clientKey,
	).Scan(&failures)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return LoginThrottle{}, fmt.Errorf("read login failure count: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) {
		failures = 0
	}
	failures++
	deadline := ""
	if blockedUntil.After(time.Now().UTC()) {
		deadline = blockedUntil.UTC().Format(time.RFC3339Nano)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO login_throttle(client_key, failures, blocked_until)
		VALUES (?, ?, ?)
		ON CONFLICT(client_key) DO UPDATE SET failures = excluded.failures, blocked_until = excluded.blocked_until`,
		clientKey, failures, deadline,
	)
	if err != nil {
		return LoginThrottle{}, fmt.Errorf("record login failure: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return LoginThrottle{}, fmt.Errorf("commit login failure: %w", err)
	}
	return LoginThrottle{Failures: failures, BlockedUntil: blockedUntil}, nil
}

func (s *Store) FilesRoot() string {
	return s.filesRoot
}

func (s *Store) Close() error {
	return s.db.Close()
}
