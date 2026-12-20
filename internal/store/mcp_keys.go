package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MCPKey is the persisted metadata for an Agent maintenance credential. The
// plaintext secret is never stored; only its SHA-256 hash is retained.
type MCPKey struct {
	ID         string
	Name       string
	CreatedAt  string
	LastUsedAt string
	RevokedAt  string
}

var (
	ErrMCPKeyNotFound = errors.New("mcp key not found")
	ErrMCPKeyInvalid  = errors.New("invalid mcp key")
	ErrMCPKeyRevoked  = errors.New("mcp key is revoked")
)

func ValidateMCPKeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return "", fmt.Errorf("%w: name must contain 1-80 characters", ErrMCPKeyInvalid)
	}
	return name, nil
}

func (s *Store) CreateMCPKey(ctx context.Context, id, name, keyHash, createdAt string) (MCPKey, error) {
	normalizedName, err := ValidateMCPKeyName(name)
	if err != nil {
		return MCPKey{}, err
	}
	if id == "" || keyHash == "" {
		return MCPKey{}, fmt.Errorf("%w: missing key identity", ErrMCPKeyInvalid)
	}
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO mcp_keys(id, name, key_hash, created_at) VALUES (?, ?, ?, ?)`,
		id, normalizedName, keyHash, createdAt); err != nil {
		return MCPKey{}, fmt.Errorf("create mcp key: %w", err)
	}
	return MCPKey{ID: id, Name: normalizedName, CreatedAt: createdAt}, nil
}

func (s *Store) ListMCPKeys(ctx context.Context) ([]MCPKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, last_used_at, revoked_at FROM mcp_keys ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list mcp keys: %w", err)
	}
	defer rows.Close()
	keys := make([]MCPKey, 0)
	for rows.Next() {
		var key MCPKey
		if err := rows.Scan(&key.ID, &key.Name, &key.CreatedAt, &key.LastUsedAt, &key.RevokedAt); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (s *Store) RevokeMCPKey(ctx context.Context, id, revokedAt string) error {
	if revokedAt == "" {
		revokedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var existing string
	if err := tx.QueryRowContext(ctx, `SELECT revoked_at FROM mcp_keys WHERE id = ?`, id).Scan(&existing); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMCPKeyNotFound
		}
		return err
	}
	if existing != "" {
		return ErrMCPKeyRevoked
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_keys SET revoked_at = ? WHERE id = ?`, revokedAt, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// AuthenticateMCPKey resolves an unrevoked key by its hash and records the
// most recent successful use. Revoked keys and unknown hashes are
// indistinguishable to callers.
func (s *Store) AuthenticateMCPKey(ctx context.Context, keyHash string) (MCPKey, bool, error) {
	if keyHash == "" {
		return MCPKey{}, false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MCPKey{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var key MCPKey
	err = tx.QueryRowContext(ctx, `SELECT id, name, created_at, last_used_at, revoked_at FROM mcp_keys WHERE key_hash = ?`, keyHash).
		Scan(&key.ID, &key.Name, &key.CreatedAt, &key.LastUsedAt, &key.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && key.RevokedAt != "") {
		return MCPKey{}, false, nil
	}
	if err != nil {
		return MCPKey{}, false, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_keys SET last_used_at = ? WHERE id = ?`, now, key.ID); err != nil {
		return MCPKey{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return MCPKey{}, false, err
	}
	key.LastUsedAt = now
	return key, true, nil
}
