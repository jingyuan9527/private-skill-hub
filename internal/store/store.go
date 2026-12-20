package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"private-skill-hub/internal/backup"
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
	current, err := s.currentSchemaVersion(ctx)
	if err != nil {
		return err
	}
	if current > len(migrations) {
		return fmt.Errorf("database schema %d is newer than this application supports (%d)", current, len(migrations))
	}
	if current > 0 && current < len(migrations) {
		if err := s.createPreMigrationSnapshot(ctx, current, len(migrations)); err != nil {
			return fmt.Errorf("create pre-migration snapshot: %w", err)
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
	`CREATE TABLE skills (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		summary TEXT NOT NULL,
		category TEXT NOT NULL,
		created_at TEXT NOT NULL
	);`,
	`CREATE TABLE skill_versions (
		skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
		number INTEGER NOT NULL CHECK (number > 0),
		created_at TEXT NOT NULL,
		source TEXT NOT NULL,
		content_digest TEXT NOT NULL,
		PRIMARY KEY (skill_id, number)
	);`,
	`CREATE TABLE skill_files (
		skill_id TEXT NOT NULL,
		version_number INTEGER NOT NULL,
		path TEXT NOT NULL,
		content BLOB NOT NULL,
		PRIMARY KEY (skill_id, version_number, path),
		FOREIGN KEY (skill_id, version_number) REFERENCES skill_versions(skill_id, number) ON DELETE CASCADE
	);`,
	`ALTER TABLE skills ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;`,
	`ALTER TABLE skill_files ADD COLUMN mode INTEGER NOT NULL DEFAULT 420;`,
	`ALTER TABLE skill_versions ADD COLUMN original_source TEXT NOT NULL DEFAULT 'web';`,
	`ALTER TABLE skill_versions ADD COLUMN restored_from INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE skill_versions ADD COLUMN source_repository_url TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE skill_versions ADD COLUMN source_directory TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE skill_versions ADD COLUMN source_commit TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE skill_versions ADD COLUMN source_url TEXT NOT NULL DEFAULT '';`,
	`ALTER TABLE skill_versions ADD COLUMN source_imported_at TEXT NOT NULL DEFAULT '';`,
	`CREATE TABLE categories (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		active INTEGER NOT NULL DEFAULT 1,
		created_at TEXT NOT NULL
	);`,
	`CREATE TABLE tags (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		active INTEGER NOT NULL DEFAULT 1,
		created_at TEXT NOT NULL
	);`,
	`CREATE TABLE skill_tags (
		skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
		tag_id TEXT NOT NULL REFERENCES tags(id) ON DELETE RESTRICT,
		PRIMARY KEY (skill_id, tag_id)
	);`,
	`ALTER TABLE skills ADD COLUMN category_id TEXT REFERENCES categories(id);`,
	`ALTER TABLE skills ADD COLUMN archived_at TEXT;`,
	`CREATE TABLE share_links (
		id TEXT PRIMARY KEY,
		skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
		version_number INTEGER NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		created_at TEXT NOT NULL,
		expires_at TEXT NOT NULL,
		revoked_at TEXT NOT NULL DEFAULT '',
		FOREIGN KEY (skill_id, version_number) REFERENCES skill_versions(skill_id, number) ON DELETE CASCADE
	);`,
	`ALTER TABLE repository ADD COLUMN data_format INTEGER NOT NULL DEFAULT 2;`,
	`CREATE TABLE mcp_keys (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		key_hash TEXT NOT NULL UNIQUE,
		created_at TEXT NOT NULL,
		last_used_at TEXT NOT NULL DEFAULT '',
		revoked_at TEXT NOT NULL DEFAULT ''
	);`,
}

func (s *Store) currentSchemaVersion(ctx context.Context) (int, error) {
	var exists int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`,
	).Scan(&exists); err != nil {
		return 0, fmt.Errorf("inspect migration history: %w", err)
	}
	if exists == 0 {
		return 0, nil
	}
	var current int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`,
	).Scan(&current); err != nil {
		return 0, fmt.Errorf("read migration version: %w", err)
	}
	return current, nil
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
	if err := s.ensureDefaultCategories(ctx, tx); err != nil {
		return err
	}
	if err := s.backfillCategoryIDs(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit repository initialization: %w", err)
	}
	return nil
}

func (s *Store) backfillCategoryIDs(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, category FROM skills WHERE category_id IS NULL`)
	if err != nil {
		return fmt.Errorf("read skills for category migration: %w", err)
	}
	type pending struct{ id, category string }
	var items []pending
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.id, &item.category); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range items {
		var categoryID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM categories WHERE name = ?`, item.category).Scan(&categoryID); err != nil {
			return fmt.Errorf("resolve skill category %q: %w", item.category, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE skills SET category_id = ? WHERE id = ?`, categoryID, item.id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ensureDefaultCategories(ctx context.Context, tx *sql.Tx) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, name := range skillCategories {
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM categories WHERE name = ?`, name).Scan(&existing); err != nil {
			return fmt.Errorf("read default category %q: %w", name, err)
		}
		if existing != 0 {
			continue
		}
		id, err := randomID()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO categories(id, name, active, created_at) VALUES (?, ?, 1, ?)`, id, name, now); err != nil {
			return fmt.Errorf("create default category %q: %w", name, err)
		}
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

type Skill struct {
	ID        string
	Name      string
	Summary   string
	Category  string
	CreatedAt string
	Version   int
	Revision  int
	Source    string
	Tags      []string
	Archived  bool
}

type SearchFilter struct {
	Query    string
	Category string
	Tag      string
}

type SkillDetail struct {
	Skill
	SkillMarkdown       string
	SourceRepositoryURL string
	SourceDirectory     string
	SourceCommit        string
	SourceURL           string
	SourceImportedAt    string
}

type Category struct {
	ID     string
	Name   string
	Active bool
}

type Tag struct {
	ID     string
	Name   string
	Active bool
}

type SkillVersion struct {
	SkillID             string
	Number              int
	CreatedAt           string
	Source              string
	RestoredFrom        int
	Markdown            string
	SourceRepositoryURL string
	SourceDirectory     string
	SourceCommit        string
	SourceURL           string
	SourceImportedAt    string
}

type VersionFile struct {
	Path string
	Data []byte
	Mode uint32
}

type ShareLink struct {
	ID        string
	SkillID   string
	Version   int
	CreatedAt string
	ExpiresAt string
	RevokedAt string
}

type SharedSnapshot struct {
	Link     ShareLink
	Name     string
	Summary  string
	Markdown string
	Files    []VersionFile
}

type NewSkill struct {
	Name     string
	Summary  string
	Category string
	Markdown string
}

type PackageFile struct {
	Path string
	Data []byte
	Mode uint32
}

type ImportedSkill struct {
	Name                string
	Summary             string
	Category            string
	Files               []PackageFile
	SourceKind          string
	SourceLabel         string
	ExistingID          string
	SourceRepositoryURL string
	SourceDirectory     string
	SourceCommit        string
	SourceURL           string
	SourceImportedAt    string
}

const (
	MaxSkillNameRunes     = 120
	MaxSkillSummaryRunes  = 500
	MaxSkillMarkdownBytes = 512 << 10
)

var ErrInvalidSkill = errors.New("invalid skill")

var skillCategories = []string{
	"开发与工程",
	"内容与设计",
	"数据与分析",
	"文档与办公",
	"自动化与集成",
	"研究、学习与写作",
	"其他",
}

func SkillCategories() []string {
	return append([]string(nil), skillCategories...)
}

func ValidCategory(category string) bool {
	return IsDefaultCategory(category)
}

func (s *Store) ValidCategory(ctx context.Context, category string) bool {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM categories WHERE name = ? AND active = 1`, category).Scan(&count); err != nil {
		return false
	}
	return count == 1
}

func IsDefaultCategory(category string) bool {
	for _, candidate := range skillCategories {
		if candidate == category {
			return true
		}
	}
	return false
}

func ValidateNewSkill(input NewSkill) (NewSkill, error) {
	return normalizeNewSkill(input)
}

func normalizeNewSkill(input NewSkill) (NewSkill, error) {
	normalized := NewSkill{
		Name:     strings.TrimSpace(input.Name),
		Summary:  strings.TrimSpace(input.Summary),
		Category: strings.TrimSpace(input.Category),
		Markdown: strings.ReplaceAll(input.Markdown, "\r\n", "\n"),
	}
	if normalized.Name == "" || len([]rune(normalized.Name)) > MaxSkillNameRunes {
		return NewSkill{}, fmt.Errorf("%w: name must contain 1-%d characters", ErrInvalidSkill, MaxSkillNameRunes)
	}
	if normalized.Summary == "" || len([]rune(normalized.Summary)) > MaxSkillSummaryRunes {
		return NewSkill{}, fmt.Errorf("%w: summary must contain 1-%d characters", ErrInvalidSkill, MaxSkillSummaryRunes)
	}
	if strings.TrimSpace(normalized.Markdown) == "" || len(normalized.Markdown) > MaxSkillMarkdownBytes {
		return NewSkill{}, fmt.Errorf("%w: SKILL.md must contain content and be at most %d bytes", ErrInvalidSkill, MaxSkillMarkdownBytes)
	}
	return normalized, nil
}

func (s *Store) CreateSkill(ctx context.Context, input NewSkill) (Skill, error) {
	input, err := normalizeNewSkill(input)
	if err != nil {
		return Skill{}, err
	}
	id, err := randomID()
	if err != nil {
		return Skill{}, err
	}
	digest := sha256Hex([]byte(input.Markdown))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()
	categoryID, err := categoryIDForName(ctx, tx, input.Category)
	if err != nil {
		return Skill{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skills(id, name, summary, category, category_id, created_at, revision) VALUES (?, ?, ?, ?, ?, ?, 1)`,
		id, input.Name, input.Summary, input.Category, categoryID, now,
	); err != nil {
		return Skill{}, fmt.Errorf("create skill: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest) VALUES (?, 1, ?, ?, ?)`,
		id, now, "web", digest,
	); err != nil {
		return Skill{}, fmt.Errorf("create first version: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skill_files(skill_id, version_number, path, content) VALUES (?, 1, 'SKILL.md', ?)`,
		id, []byte(input.Markdown),
	); err != nil {
		return Skill{}, fmt.Errorf("save first version file: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, fmt.Errorf("commit skill: %w", err)
	}
	return Skill{ID: id, Name: input.Name, Summary: input.Summary, Category: input.Category, CreatedAt: now, Version: 1, Revision: 1, Source: "web"}, nil
}

func (s *Store) ImportSkill(ctx context.Context, input ImportedSkill) (Skill, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Summary = strings.TrimSpace(input.Summary)
	input.Category = strings.TrimSpace(input.Category)
	if input.Name == "" || len([]rune(input.Name)) > MaxSkillNameRunes || input.Summary == "" || len([]rune(input.Summary)) > MaxSkillSummaryRunes {
		return Skill{}, fmt.Errorf("%w: invalid imported skill metadata", ErrInvalidSkill)
	}
	var markdown []byte
	files := make([]PackageFile, 0, len(input.Files))
	seen := make(map[string]struct{}, len(input.Files))
	for _, file := range input.Files {
		if file.Path == "" || strings.HasPrefix(file.Path, "/") || strings.Contains(file.Path, "..") || strings.Contains(file.Path, "\\") {
			return Skill{}, fmt.Errorf("%w: invalid package path %q", ErrInvalidSkill, file.Path)
		}
		if _, exists := seen[file.Path]; exists {
			return Skill{}, fmt.Errorf("%w: duplicate package path %q", ErrInvalidSkill, file.Path)
		}
		seen[file.Path] = struct{}{}
		copyFile := file
		copyFile.Data = append([]byte(nil), file.Data...)
		files = append(files, copyFile)
		if file.Path == "SKILL.md" {
			markdown = copyFile.Data
		}
	}
	if len(markdown) == 0 || len(markdown) > MaxSkillMarkdownBytes {
		return Skill{}, fmt.Errorf("%w: imported SKILL.md is missing or invalid", ErrInvalidSkill)
	}
	if input.SourceKind == "" {
		input.SourceKind = "zip"
	}
	if input.SourceKind == "github" && (input.SourceRepositoryURL == "" || strings.TrimSpace(input.SourceDirectory) == "" || input.SourceCommit == "") {
		return Skill{}, fmt.Errorf("%w: GitHub source provenance is incomplete", ErrInvalidSkill)
	}
	id, err := randomID()
	if err != nil {
		return Skill{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()
	categoryID, err := categoryIDForName(ctx, tx, input.Category)
	if err != nil {
		return Skill{}, err
	}
	version := 1
	if input.ExistingID != "" {
		id = input.ExistingID
		var archivedAt sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT archived_at FROM skills WHERE id = ?`, id).Scan(&archivedAt); err != nil {
			return Skill{}, err
		}
		if archivedAt.Valid {
			return Skill{}, sql.ErrNoRows
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM skill_versions WHERE skill_id = ?`, id).Scan(&version); err != nil {
			return Skill{}, err
		}
		if version == 1 {
			return Skill{}, sql.ErrNoRows
		}
		result, err := tx.ExecContext(ctx, `UPDATE skills SET name = ?, summary = ?, category = ?, category_id = ?, revision = revision + 1 WHERE id = ?`, input.Name, input.Summary, input.Category, categoryID, id)
		if err != nil {
			return Skill{}, err
		}
		if affected, err := result.RowsAffected(); err != nil || affected == 0 {
			if err != nil {
				return Skill{}, err
			}
			return Skill{}, sql.ErrNoRows
		}
	} else {
		if _, err := tx.ExecContext(ctx, `INSERT INTO skills(id, name, summary, category, category_id, created_at, revision) VALUES (?, ?, ?, ?, ?, ?, 1)`, id, input.Name, input.Summary, input.Category, categoryID, now); err != nil {
			return Skill{}, err
		}
	}
	digest := sha256Hex(markdown)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, original_source,
			source_repository_url, source_directory, source_commit, source_url, source_imported_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, version, now, input.SourceKind, digest, input.SourceLabel,
		input.SourceRepositoryURL, input.SourceDirectory, input.SourceCommit, input.SourceURL, input.SourceImportedAt); err != nil {
		return Skill{}, err
	}
	for _, file := range files {
		if _, err := tx.ExecContext(ctx, `INSERT INTO skill_files(skill_id, version_number, path, content, mode) VALUES (?, ?, ?, ?, ?)`, id, version, file.Path, file.Data, file.Mode); err != nil {
			return Skill{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, err
	}
	return Skill{ID: id, Name: input.Name, Summary: input.Summary, Category: input.Category, CreatedAt: now, Version: version, Revision: 1, Source: input.SourceKind}, nil
}

func (s *Store) ListSkills(ctx context.Context) ([]Skill, error) {
	return s.listSkills(ctx, false)
}

func (s *Store) ListArchivedSkills(ctx context.Context) ([]Skill, error) {
	return s.listSkills(ctx, true)
}

func (s *Store) listSkills(ctx context.Context, archived bool) ([]Skill, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT k.id, k.name, k.summary, COALESCE(c.name, k.category), k.created_at, v.number, k.revision, v.source, k.archived_at IS NOT NULL
		FROM skills k JOIN skill_versions v ON v.skill_id = k.id
		LEFT JOIN categories c ON c.id = k.category_id
		WHERE v.number = (SELECT MAX(number) FROM skill_versions WHERE skill_id = k.id)
		AND (k.archived_at IS NOT NULL) = ?
		ORDER BY k.created_at, k.id`, archived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var skills []Skill
	for rows.Next() {
		var skill Skill
		if err := rows.Scan(&skill.ID, &skill.Name, &skill.Summary, &skill.Category, &skill.CreatedAt, &skill.Version, &skill.Revision, &skill.Source, &skill.Archived); err != nil {
			return nil, err
		}
		skills = append(skills, skill)
	}
	return skills, rows.Err()
}

func (s *Store) SearchSkills(ctx context.Context, filter SearchFilter) ([]Skill, error) {
	skills, err := s.ListSkills(ctx)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	category := strings.TrimSpace(filter.Category)
	tag := strings.TrimSpace(filter.Tag)
	matches := make([]Skill, 0, len(skills))
	for _, skill := range skills {
		tags, err := s.TagsForSkill(ctx, skill.ID)
		if err != nil {
			return nil, err
		}
		skill.Tags = tags
		if category != "" && skill.Category != category {
			continue
		}
		if tag != "" && !containsString(tags, tag) {
			continue
		}
		if query == "" {
			matches = append(matches, skill)
			continue
		}
		detail, err := s.GetSkill(ctx, skill.ID)
		if err != nil {
			return nil, err
		}
		fileNames, err := s.SkillFileNames(ctx, skill.ID, skill.Version)
		if err != nil {
			return nil, err
		}
		fields := []string{skill.Name, skill.Summary}
		fields = append(fields, tags...)
		fields = append(fields, detail.SkillMarkdown)
		fields = append(fields, fileNames...)
		for _, field := range fields {
			if strings.Contains(strings.ToLower(field), query) {
				matches = append(matches, skill)
				break
			}
		}
	}
	return matches, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (s *Store) SkillFileNames(ctx context.Context, id string, version int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM skill_files WHERE skill_id = ? AND version_number = ? ORDER BY path`, id, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (s *Store) FindSkillsByName(ctx context.Context, name string) ([]Skill, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT k.id, k.name, k.summary, COALESCE(c.name, k.category), k.created_at FROM skills k LEFT JOIN categories c ON c.id = k.category_id WHERE k.name = ? AND k.archived_at IS NULL ORDER BY k.created_at, k.id`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var skills []Skill
	for rows.Next() {
		var skill Skill
		if err := rows.Scan(&skill.ID, &skill.Name, &skill.Summary, &skill.Category, &skill.CreatedAt); err != nil {
			return nil, err
		}
		skills = append(skills, skill)
	}
	return skills, rows.Err()
}

func (s *Store) ArchiveSkill(ctx context.Context, id string, expectedRevision int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var revision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT revision, archived_at FROM skills WHERE id = ?`, id).Scan(&revision, &archivedAt); err != nil {
		return err
	}
	if revision != expectedRevision {
		return ErrVersionConflict
	}
	if archivedAt.Valid {
		return sql.ErrNoRows
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET archived_at = ?, revision = revision + 1 WHERE id = ?`, now, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE share_links SET revoked_at = ? WHERE skill_id = ? AND revoked_at = ''`, now, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UnarchiveSkill(ctx context.Context, id string, expectedRevision int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var revision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT revision, archived_at FROM skills WHERE id = ?`, id).Scan(&revision, &archivedAt); err != nil {
		return err
	}
	if revision != expectedRevision {
		return ErrVersionConflict
	}
	if !archivedAt.Valid {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET archived_at = NULL, revision = revision + 1 WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteArchivedSkill(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT archived_at FROM skills WHERE id = ?`, id).Scan(&archivedAt); err != nil {
		return err
	}
	if !archivedAt.Valid {
		return ErrSkillNotArchived
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM skills WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

var ErrSkillNotArchived = errors.New("skill must be archived before permanent deletion")

func SchemaVersion() int {
	return len(migrations)
}

func (s *Store) GetSkill(ctx context.Context, id string) (SkillDetail, error) {
	var detail SkillDetail
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, k.name, k.summary, COALESCE(c.name, k.category), k.created_at, v.number, k.revision, v.source, k.archived_at IS NOT NULL, f.content,
			v.source_repository_url, v.source_directory, v.source_commit, v.source_url, v.source_imported_at
		FROM skills k
		LEFT JOIN categories c ON c.id = k.category_id
		JOIN skill_versions v ON v.skill_id = k.id
		JOIN skill_files f ON f.skill_id = v.skill_id AND f.version_number = v.number AND f.path = 'SKILL.md'
		WHERE k.id = ? AND k.archived_at IS NULL AND v.number = (SELECT MAX(number) FROM skill_versions WHERE skill_id = k.id)`, id,
	).Scan(&detail.ID, &detail.Name, &detail.Summary, &detail.Category, &detail.CreatedAt, &detail.Version, &detail.Revision, &detail.Source, &detail.Archived, &detail.SkillMarkdown,
		&detail.SourceRepositoryURL, &detail.SourceDirectory, &detail.SourceCommit, &detail.SourceURL, &detail.SourceImportedAt)
	if err != nil {
		return SkillDetail{}, err
	}
	return detail, nil
}

func (s *Store) GetArchivedSkill(ctx context.Context, id string) (SkillDetail, error) {
	var detail SkillDetail
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, k.name, k.summary, COALESCE(c.name, k.category), k.created_at, v.number, k.revision, v.source, k.archived_at IS NOT NULL, f.content,
			v.source_repository_url, v.source_directory, v.source_commit, v.source_url, v.source_imported_at
		FROM skills k
		LEFT JOIN categories c ON c.id = k.category_id
		JOIN skill_versions v ON v.skill_id = k.id
		JOIN skill_files f ON f.skill_id = v.skill_id AND f.version_number = v.number AND f.path = 'SKILL.md'
		WHERE k.id = ? AND k.archived_at IS NOT NULL AND v.number = (SELECT MAX(number) FROM skill_versions WHERE skill_id = k.id)`, id,
	).Scan(&detail.ID, &detail.Name, &detail.Summary, &detail.Category, &detail.CreatedAt, &detail.Version, &detail.Revision, &detail.Source, &detail.Archived, &detail.SkillMarkdown,
		&detail.SourceRepositoryURL, &detail.SourceDirectory, &detail.SourceCommit, &detail.SourceURL, &detail.SourceImportedAt)
	if err != nil {
		return SkillDetail{}, err
	}
	return detail, nil
}

func (s *Store) GetSkillVersion(ctx context.Context, id string, number int) (SkillVersion, error) {
	var version SkillVersion
	err := s.db.QueryRowContext(ctx, `
		SELECT v.skill_id, v.number, v.created_at, v.source, v.restored_from, f.content,
			v.source_repository_url, v.source_directory, v.source_commit, v.source_url, v.source_imported_at
		FROM skill_versions v
		JOIN skill_files f ON f.skill_id = v.skill_id AND f.version_number = v.number
		WHERE v.skill_id = ? AND v.number = ? AND f.path = 'SKILL.md'`, id, number,
	).Scan(&version.SkillID, &version.Number, &version.CreatedAt, &version.Source, &version.RestoredFrom, &version.Markdown,
		&version.SourceRepositoryURL, &version.SourceDirectory, &version.SourceCommit, &version.SourceURL, &version.SourceImportedAt)
	if err != nil {
		return SkillVersion{}, err
	}
	return version, nil
}

func (s *Store) ListSkillVersions(ctx context.Context, id string) ([]SkillVersion, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT v.skill_id, v.number, v.created_at, v.source, v.restored_from, f.content,
			v.source_repository_url, v.source_directory, v.source_commit, v.source_url, v.source_imported_at
		FROM skill_versions v
		JOIN skill_files f ON f.skill_id = v.skill_id AND f.version_number = v.number
		WHERE v.skill_id = ? AND f.path = 'SKILL.md'
		ORDER BY v.number DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var versions []SkillVersion
	for rows.Next() {
		var version SkillVersion
		if err := rows.Scan(&version.SkillID, &version.Number, &version.CreatedAt, &version.Source, &version.RestoredFrom, &version.Markdown,
			&version.SourceRepositoryURL, &version.SourceDirectory, &version.SourceCommit, &version.SourceURL, &version.SourceImportedAt); err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}

func (s *Store) UpdateSkill(ctx context.Context, id string, expectedVersion, expectedRevision int, input NewSkill) (Skill, error) {
	input, err := normalizeNewSkill(input)
	if err != nil {
		return Skill{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var current int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) FROM skill_versions WHERE skill_id = ?`, id).Scan(&current); err != nil {
		return Skill{}, fmt.Errorf("read current skill version: %w", err)
	}
	if current == 0 {
		return Skill{}, sql.ErrNoRows
	}
	if current != expectedVersion {
		return Skill{}, ErrVersionConflict
	}
	var currentMarkdown []byte
	if err := tx.QueryRowContext(ctx, `
		SELECT f.content
		FROM skill_files f
		WHERE f.skill_id = ? AND f.version_number = ? AND f.path = 'SKILL.md'`, id, current,
	).Scan(&currentMarkdown); err != nil {
		return Skill{}, fmt.Errorf("read current skill content: %w", err)
	}

	var currentName, currentSummary, currentCategory string
	var currentRevision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT k.name, k.summary, COALESCE(c.name, k.category), k.revision, k.archived_at FROM skills k LEFT JOIN categories c ON c.id = k.category_id WHERE k.id = ?`, id).Scan(&currentName, &currentSummary, &currentCategory, &currentRevision, &archivedAt); err != nil {
		return Skill{}, err
	}
	if archivedAt.Valid {
		return Skill{}, sql.ErrNoRows
	}
	if currentRevision != expectedRevision {
		return Skill{}, ErrVersionConflict
	}
	next := current + 1
	contentChanged := string(currentMarkdown) != input.Markdown
	metadataChanged := currentName != input.Name || currentSummary != input.Summary || currentCategory != input.Category
	if !contentChanged && !metadataChanged {
		return Skill{ID: id, Name: currentName, Summary: currentSummary, Category: currentCategory, Version: current, Revision: currentRevision, Source: "web"}, nil
	}
	if metadataChanged {
		categoryID, err := categoryIDForName(ctx, tx, input.Category)
		if err != nil {
			return Skill{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE skills SET name = ?, summary = ?, category = ?, category_id = ? WHERE id = ?`, input.Name, input.Summary, input.Category, categoryID, id); err != nil {
			return Skill{}, fmt.Errorf("update skill metadata: %w", err)
		}
	}
	if contentChanged {
		digest := sha256Hex([]byte(input.Markdown))
		if _, err := tx.ExecContext(ctx, `INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest) VALUES (?, ?, ?, ?, ?)`, id, next, now, "web", digest); err != nil {
			return Skill{}, fmt.Errorf("create skill version: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO skill_files(skill_id, version_number, path, content) VALUES (?, ?, 'SKILL.md', ?)`, id, next, []byte(input.Markdown)); err != nil {
			return Skill{}, fmt.Errorf("save skill version file: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET revision = revision + 1 WHERE id = ?`, id); err != nil {
		return Skill{}, fmt.Errorf("record skill revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, fmt.Errorf("commit skill update: %w", err)
	}
	version := current
	if contentChanged {
		version = next
	}
	return Skill{ID: id, Name: input.Name, Summary: input.Summary, Category: input.Category, CreatedAt: now, Version: version, Revision: currentRevision + 1, Source: "web"}, nil
}

func (s *Store) RestoreSkillVersion(ctx context.Context, id string, sourceVersion, expectedVersion, expectedRevision int) (Skill, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var currentVersion int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) FROM skill_versions WHERE skill_id = ?`, id).Scan(&currentVersion); err != nil {
		return Skill{}, fmt.Errorf("read current skill version: %w", err)
	}
	if currentVersion == 0 {
		return Skill{}, sql.ErrNoRows
	}
	if currentVersion != expectedVersion {
		return Skill{}, ErrVersionConflict
	}
	var expectedStoredRevision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT revision, archived_at FROM skills WHERE id = ?`, id).Scan(&expectedStoredRevision, &archivedAt); err != nil {
		return Skill{}, err
	}
	if archivedAt.Valid {
		return Skill{}, sql.ErrNoRows
	}
	if expectedStoredRevision != expectedRevision {
		return Skill{}, ErrVersionConflict
	}
	if sourceVersion < 1 || sourceVersion > currentVersion {
		return Skill{}, sql.ErrNoRows
	}
	var markdown []byte
	if err := tx.QueryRowContext(ctx, `
		SELECT content FROM skill_files
		WHERE skill_id = ? AND version_number = ? AND path = 'SKILL.md'`, id, sourceVersion,
	).Scan(&markdown); err != nil {
		return Skill{}, err
	}
	next := currentVersion + 1
	sourceNote := fmt.Sprintf("restored:%d", sourceVersion)
	digest := sha256Hex(markdown)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, restored_from) VALUES (?, ?, ?, ?, ?, ?)`,
		id, next, now, sourceNote, digest, sourceVersion,
	); err != nil {
		return Skill{}, fmt.Errorf("create restored skill version: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skill_files(skill_id, version_number, path, content) VALUES (?, ?, 'SKILL.md', ?)`,
		id, next, markdown,
	); err != nil {
		return Skill{}, fmt.Errorf("save restored skill file: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET revision = revision + 1 WHERE id = ?`, id); err != nil {
		return Skill{}, fmt.Errorf("record restore revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, fmt.Errorf("commit restored skill version: %w", err)
	}
	var detail Skill
	if err := s.db.QueryRowContext(ctx, `SELECT k.name, k.summary, COALESCE(c.name, k.category), k.created_at FROM skills k LEFT JOIN categories c ON c.id = k.category_id WHERE k.id = ?`, id).Scan(&detail.Name, &detail.Summary, &detail.Category, &detail.CreatedAt); err != nil {
		return Skill{}, err
	}
	detail.ID = id
	detail.Version = next
	detail.Revision = expectedStoredRevision + 1
	detail.Source = sourceNote
	return detail, nil
}

var ErrVersionConflict = errors.New("skill version conflict")

var (
	ErrCategoryInUse  = errors.New("category is used by an active skill")
	ErrEntityNotFound = errors.New("organize entity not found")
)

func (s *Store) Categories(ctx context.Context, includeInactive bool) ([]Category, error) {
	query := `SELECT id, name, active FROM categories`
	if !includeInactive {
		query += ` WHERE active = 1`
	}
	query += ` ORDER BY created_at, id`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var categories []Category
	for rows.Next() {
		var category Category
		var active int
		if err := rows.Scan(&category.ID, &category.Name, &active); err != nil {
			return nil, err
		}
		category.Active = active == 1
		categories = append(categories, category)
	}
	return categories, rows.Err()
}

func (s *Store) CreateCategory(ctx context.Context, name string) (Category, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return Category{}, fmt.Errorf("%w: category name must contain 1-80 characters", ErrInvalidSkill)
	}
	id, err := randomID()
	if err != nil {
		return Category{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO categories(id, name, active, created_at) VALUES (?, ?, 1, ?)`, id, name, now); err != nil {
		return Category{}, err
	}
	return Category{ID: id, Name: name, Active: true}, nil
}

func (s *Store) StopCategory(ctx context.Context, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM categories WHERE name = ?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrEntityNotFound
	}
	if err != nil {
		return err
	}
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM skills WHERE category_id = ? AND archived_at IS NULL`, id).Scan(&used); err != nil {
		return err
	}
	if used > 0 {
		return ErrCategoryInUse
	}
	if _, err := tx.ExecContext(ctx, `UPDATE categories SET active = 0 WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RenameCategory(ctx context.Context, oldName, newName string) error {
	oldName = strings.TrimSpace(oldName)
	newName = strings.TrimSpace(newName)
	if newName == "" || len([]rune(newName)) > 80 {
		return fmt.Errorf("%w: category name must contain 1-80 characters", ErrInvalidSkill)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM categories WHERE name = ?`, oldName).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrEntityNotFound
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE categories SET name = ? WHERE id = ?`, newName, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MoveSkillCategory(ctx context.Context, skillID, category string) error {
	category = strings.TrimSpace(category)
	var active int
	var categoryID string
	err := s.db.QueryRowContext(ctx, `SELECT id, active FROM categories WHERE name = ?`, category).Scan(&categoryID, &active)
	if errors.Is(err, sql.ErrNoRows) || active != 1 {
		return fmt.Errorf("%w: category is not active", ErrInvalidSkill)
	}
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE skills SET category = ?, category_id = ?, revision = revision + 1 WHERE id = ?`, category, categoryID, skillID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) Tags(ctx context.Context, includeInactive bool) ([]Tag, error) {
	query := `SELECT id, name, active FROM tags`
	if !includeInactive {
		query += ` WHERE active = 1`
	}
	query += ` ORDER BY created_at, id`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []Tag
	for rows.Next() {
		var tag Tag
		var active int
		if err := rows.Scan(&tag.ID, &tag.Name, &active); err != nil {
			return nil, err
		}
		tag.Active = active == 1
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}

func (s *Store) CreateTag(ctx context.Context, name string) (Tag, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 80 {
		return Tag{}, fmt.Errorf("%w: tag name must contain 1-80 characters", ErrInvalidSkill)
	}
	id, err := randomID()
	if err != nil {
		return Tag{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO tags(id, name, active, created_at) VALUES (?, ?, 1, ?)`, id, name, now); err != nil {
		return Tag{}, err
	}
	return Tag{ID: id, Name: name, Active: true}, nil
}

func categoryIDForName(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM categories WHERE name = ? AND active = 1`, name).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("%w: category is not active", ErrInvalidSkill)
		}
		return "", err
	}
	return id, nil
}

func (s *Store) StopTag(ctx context.Context, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM tags WHERE name = ?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrEntityNotFound
	}
	if err != nil {
		return err
	}
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM skill_tags st JOIN tags t ON t.id = st.tag_id JOIN skills k ON k.id = st.skill_id WHERE t.name = ? AND k.archived_at IS NULL`, name).Scan(&used); err != nil {
		return err
	}
	if used > 0 {
		return ErrCategoryInUse
	}
	if _, err := tx.ExecContext(ctx, `UPDATE tags SET active = 0 WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetSkillTags(ctx context.Context, skillID string, names []string) error {
	normalized := normalizeTagNames(names)
	for _, name := range normalized {
		if len([]rune(name)) > 80 {
			return fmt.Errorf("%w: tag name is too long", ErrInvalidSkill)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM skills WHERE id = ?`, skillID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM skill_tags WHERE skill_id = ?`, skillID); err != nil {
		return err
	}
	for _, name := range normalized {
		var tagID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM tags WHERE name = ? AND active = 1`, name).Scan(&tagID)
		if errors.Is(err, sql.ErrNoRows) {
			tagID, err = randomID()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO tags(id, name, active, created_at) VALUES (?, ?, 1, ?)`, tagID, name, now); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO skill_tags(skill_id, tag_id) VALUES (?, ?)`, skillID, tagID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func normalizeTagNames(names []string) []string {
	seen := make(map[string]struct{}, len(names))
	result := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	return result
}

func (s *Store) TagsForSkill(ctx context.Context, skillID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.name FROM skill_tags st JOIN tags t ON t.id = st.tag_id WHERE st.skill_id = ? ORDER BY t.name`, skillID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tags = append(tags, name)
	}
	return tags, rows.Err()
}

func (s *Store) SkillFiles(ctx context.Context, id string) (int, map[string][]byte, error) {
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT MAX(number) FROM skill_versions WHERE skill_id = ?`, id).Scan(&version)
	if err != nil {
		return 0, nil, err
	}
	if version == 0 {
		return 0, nil, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, content FROM skill_files WHERE skill_id = ? AND version_number = ? ORDER BY path`,
		id, version,
	)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	files := make(map[string][]byte)
	for rows.Next() {
		var path string
		var content []byte
		if err := rows.Scan(&path, &content); err != nil {
			return 0, nil, err
		}
		files[path] = content
	}
	return version, files, rows.Err()
}

func (s *Store) SkillVersionFiles(ctx context.Context, id string, version int) ([]VersionFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, content, mode FROM skill_files WHERE skill_id = ? AND version_number = ? ORDER BY path`, id, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := make([]VersionFile, 0)
	for rows.Next() {
		var file VersionFile
		if err := rows.Scan(&file.Path, &file.Data, &file.Mode); err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

func (s *Store) CreateShareLink(ctx context.Context, id string, skillID string, version int, tokenHash, createdAt, expiresAt string) (ShareLink, error) {
	result, err := s.db.ExecContext(ctx, `INSERT INTO share_links(id, skill_id, version_number, token_hash, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, skillID, version, tokenHash, createdAt, expiresAt)
	if err != nil {
		return ShareLink{}, fmt.Errorf("create share link: %w", err)
	}
	if _, err := result.RowsAffected(); err != nil {
		return ShareLink{}, err
	}
	return ShareLink{ID: id, SkillID: skillID, Version: version, CreatedAt: createdAt, ExpiresAt: expiresAt}, nil
}

func (s *Store) ListShareLinks(ctx context.Context, skillID string) ([]ShareLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, skill_id, version_number, created_at, expires_at, revoked_at FROM share_links WHERE skill_id = ? ORDER BY created_at DESC`, skillID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := make([]ShareLink, 0)
	for rows.Next() {
		var link ShareLink
		if err := rows.Scan(&link.ID, &link.SkillID, &link.Version, &link.CreatedAt, &link.ExpiresAt, &link.RevokedAt); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

func (s *Store) RevokeShareLink(ctx context.Context, skillID, id, revokedAt string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE share_links SET revoked_at = ? WHERE id = ? AND skill_id = ? AND revoked_at = ''`, revokedAt, id, skillID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) GetShareByTokenHash(ctx context.Context, tokenHash string) (SharedSnapshot, error) {
	var snapshot SharedSnapshot
	err := s.db.QueryRowContext(ctx, `SELECT l.id, l.skill_id, l.version_number, l.created_at, l.expires_at, l.revoked_at,
		k.name, k.summary
		FROM share_links l
		JOIN skills k ON k.id = l.skill_id
		WHERE l.token_hash = ? AND l.revoked_at = '' AND k.archived_at IS NULL`, tokenHash,
	).Scan(&snapshot.Link.ID, &snapshot.Link.SkillID, &snapshot.Link.Version, &snapshot.Link.CreatedAt, &snapshot.Link.ExpiresAt, &snapshot.Link.RevokedAt, &snapshot.Name, &snapshot.Summary)
	if err != nil {
		return SharedSnapshot{}, err
	}
	snapshot.Files, err = s.SkillVersionFiles(ctx, snapshot.Link.SkillID, snapshot.Link.Version)
	if err != nil {
		return SharedSnapshot{}, err
	}
	for _, file := range snapshot.Files {
		if file.Path == "SKILL.md" {
			snapshot.Markdown = string(file.Data)
			break
		}
	}
	return snapshot, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ExportBackup returns a transactionally consistent snapshot of all persisted
// user content. Authentication throttles, sessions and share grants are
// deliberately not part of this snapshot.
func (s *Store) ExportBackup(ctx context.Context) (backup.Payload, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return backup.Payload{}, fmt.Errorf("begin backup snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	payload := backup.Payload{
		Format:        backup.Format,
		FormatVersion: backup.FormatVersion,
		SchemaVersion: len(migrations),
		CreatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}

	categories, err := queryBackupCategories(ctx, tx)
	if err != nil {
		return backup.Payload{}, err
	}
	payload.Categories = categories
	tags, err := queryBackupTags(ctx, tx)
	if err != nil {
		return backup.Payload{}, err
	}
	payload.Tags = tags
	skills, err := queryBackupSkills(ctx, tx)
	if err != nil {
		return backup.Payload{}, err
	}
	payload.Skills = skills
	versions, err := queryBackupVersions(ctx, tx)
	if err != nil {
		return backup.Payload{}, err
	}
	payload.Versions = versions
	files, err := queryBackupFiles(ctx, tx)
	if err != nil {
		return backup.Payload{}, err
	}
	payload.Files = files
	skillTags, err := queryBackupSkillTags(ctx, tx)
	if err != nil {
		return backup.Payload{}, err
	}
	payload.SkillTags = skillTags
	return payload, nil
}

func queryBackupCategories(ctx context.Context, tx *sql.Tx) ([]backup.Category, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, active, created_at FROM categories ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("export categories: %w", err)
	}
	defer rows.Close()
	result := make([]backup.Category, 0)
	for rows.Next() {
		var category backup.Category
		var active int
		if err := rows.Scan(&category.ID, &category.Name, &active, &category.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan category for backup: %w", err)
		}
		category.Active = active == 1
		result = append(result, category)
	}
	return result, rows.Err()
}

func queryBackupTags(ctx context.Context, tx *sql.Tx) ([]backup.Tag, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, active, created_at FROM tags ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("export tags: %w", err)
	}
	defer rows.Close()
	result := make([]backup.Tag, 0)
	for rows.Next() {
		var tag backup.Tag
		var active int
		if err := rows.Scan(&tag.ID, &tag.Name, &active, &tag.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan tag for backup: %w", err)
		}
		tag.Active = active == 1
		result = append(result, tag)
	}
	return result, rows.Err()
}

func queryBackupSkills(ctx context.Context, tx *sql.Tx) ([]backup.Skill, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, summary, category, COALESCE(category_id, ''), created_at, revision, COALESCE(archived_at, '') FROM skills ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("export skills: %w", err)
	}
	defer rows.Close()
	result := make([]backup.Skill, 0)
	for rows.Next() {
		var skill backup.Skill
		if err := rows.Scan(&skill.ID, &skill.Name, &skill.Summary, &skill.Category, &skill.CategoryID, &skill.CreatedAt, &skill.Revision, &skill.ArchivedAt); err != nil {
			return nil, fmt.Errorf("scan skill for backup: %w", err)
		}
		result = append(result, skill)
	}
	return result, rows.Err()
}

func queryBackupVersions(ctx context.Context, tx *sql.Tx) ([]backup.Version, error) {
	rows, err := tx.QueryContext(ctx, `SELECT skill_id, number, created_at, source, content_digest, original_source, restored_from, source_repository_url, source_directory, source_commit, source_url, source_imported_at FROM skill_versions ORDER BY skill_id, number`)
	if err != nil {
		return nil, fmt.Errorf("export versions: %w", err)
	}
	defer rows.Close()
	result := make([]backup.Version, 0)
	for rows.Next() {
		var version backup.Version
		if err := rows.Scan(&version.SkillID, &version.Number, &version.CreatedAt, &version.Source, &version.ContentDigest, &version.OriginalSource, &version.RestoredFrom, &version.SourceRepositoryURL, &version.SourceDirectory, &version.SourceCommit, &version.SourceURL, &version.SourceImportedAt); err != nil {
			return nil, fmt.Errorf("scan version for backup: %w", err)
		}
		result = append(result, version)
	}
	return result, rows.Err()
}

func queryBackupFiles(ctx context.Context, tx *sql.Tx) ([]backup.File, error) {
	rows, err := tx.QueryContext(ctx, `SELECT skill_id, version_number, path, content, mode FROM skill_files ORDER BY skill_id, version_number, path`)
	if err != nil {
		return nil, fmt.Errorf("export files: %w", err)
	}
	defer rows.Close()
	result := make([]backup.File, 0)
	for rows.Next() {
		var file backup.File
		if err := rows.Scan(&file.SkillID, &file.Version, &file.Path, &file.Content, &file.Mode); err != nil {
			return nil, fmt.Errorf("scan file for backup: %w", err)
		}
		result = append(result, file)
	}
	return result, rows.Err()
}

func queryBackupSkillTags(ctx context.Context, tx *sql.Tx) ([]backup.SkillTag, error) {
	rows, err := tx.QueryContext(ctx, `SELECT skill_id, tag_id FROM skill_tags ORDER BY skill_id, tag_id`)
	if err != nil {
		return nil, fmt.Errorf("export skill tags: %w", err)
	}
	defer rows.Close()
	result := make([]backup.SkillTag, 0)
	for rows.Next() {
		var tag backup.SkillTag
		if err := rows.Scan(&tag.SkillID, &tag.TagID); err != nil {
			return nil, fmt.Errorf("scan skill tag for backup: %w", err)
		}
		result = append(result, tag)
	}
	return result, rows.Err()
}

// RestoreBackup validates and replaces all user content as one database
// transaction. Authentication state, login throttles and deployment settings
// are intentionally outside the backup and stay untouched.
func (s *Store) RestoreBackup(ctx context.Context, payload backup.Payload) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin backup restore: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := validateBackupPayload(payload); err != nil {
		return err
	}
	for _, table := range []string{"share_links", "skill_tags", "skill_files", "skill_versions", "skills", "tags", "categories"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return fmt.Errorf("clear %s for restore: %w", table, err)
		}
	}
	for _, category := range payload.Categories {
		active := 0
		if category.Active {
			active = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO categories(id, name, active, created_at) VALUES (?, ?, ?, ?)`,
			category.ID, category.Name, active, category.CreatedAt); err != nil {
			return fmt.Errorf("restore category %q: %w", category.Name, err)
		}
	}
	for _, tag := range payload.Tags {
		active := 0
		if tag.Active {
			active = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tags(id, name, active, created_at) VALUES (?, ?, ?, ?)`,
			tag.ID, tag.Name, active, tag.CreatedAt); err != nil {
			return fmt.Errorf("restore tag %q: %w", tag.Name, err)
		}
	}
	for _, skill := range payload.Skills {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO skills(id, name, summary, category, category_id, created_at, revision, archived_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			skill.ID, skill.Name, skill.Summary, skill.Category, nullableString(skill.CategoryID), skill.CreatedAt, skill.Revision, nullableString(skill.ArchivedAt)); err != nil {
			return fmt.Errorf("restore skill %q: %w", skill.Name, err)
		}
	}
	for _, version := range payload.Versions {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, original_source, restored_from, source_repository_url, source_directory, source_commit, source_url, source_imported_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			version.SkillID, version.Number, version.CreatedAt, version.Source, version.ContentDigest,
			version.OriginalSource, version.RestoredFrom, version.SourceRepositoryURL, version.SourceDirectory,
			version.SourceCommit, version.SourceURL, version.SourceImportedAt); err != nil {
			return fmt.Errorf("restore version %s v%d: %w", version.SkillID, version.Number, err)
		}
	}
	for _, file := range payload.Files {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO skill_files(skill_id, version_number, path, content, mode) VALUES (?, ?, ?, ?, ?)`,
			file.SkillID, file.Version, file.Path, file.Content, file.Mode); err != nil {
			return fmt.Errorf("restore file %q: %w", file.Path, err)
		}
	}
	for _, relation := range payload.SkillTags {
		if _, err := tx.ExecContext(ctx, `INSERT INTO skill_tags(skill_id, tag_id) VALUES (?, ?)`, relation.SkillID, relation.TagID); err != nil {
			return fmt.Errorf("restore skill tag: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit backup restore: %w", err)
	}
	return nil
}

func validateBackupPayload(payload backup.Payload) error {
	if payload.Format != backup.Format || payload.FormatVersion != backup.FormatVersion || payload.SchemaVersion <= 0 {
		return fmt.Errorf("invalid backup payload metadata")
	}
	if payload.SchemaVersion > len(migrations) {
		return backup.ErrNewerBackup
	}
	categories := make(map[string]struct{}, len(payload.Categories))
	categoryNames := make(map[string]struct{}, len(payload.Categories))
	for _, category := range payload.Categories {
		if category.ID == "" || category.Name == "" || category.CreatedAt == "" {
			return fmt.Errorf("invalid backup category")
		}
		if _, ok := categories[category.ID]; ok {
			return fmt.Errorf("duplicate backup category id %q", category.ID)
		}
		if _, ok := categoryNames[category.Name]; ok {
			return fmt.Errorf("duplicate backup category name %q", category.Name)
		}
		categories[category.ID] = struct{}{}
		categoryNames[category.Name] = struct{}{}
	}
	tags := make(map[string]struct{}, len(payload.Tags))
	tagNames := make(map[string]struct{}, len(payload.Tags))
	for _, tag := range payload.Tags {
		if tag.ID == "" || tag.Name == "" || tag.CreatedAt == "" {
			return fmt.Errorf("invalid backup tag")
		}
		if _, ok := tags[tag.ID]; ok {
			return fmt.Errorf("duplicate backup tag id %q", tag.ID)
		}
		if _, ok := tagNames[tag.Name]; ok {
			return fmt.Errorf("duplicate backup tag name %q", tag.Name)
		}
		tags[tag.ID] = struct{}{}
		tagNames[tag.Name] = struct{}{}
	}
	skills := make(map[string]struct{}, len(payload.Skills))
	for _, skill := range payload.Skills {
		if skill.ID == "" || skill.Name == "" || skill.CreatedAt == "" || skill.Revision < 0 {
			return fmt.Errorf("invalid backup skill")
		}
		if _, ok := skills[skill.ID]; ok {
			return fmt.Errorf("duplicate backup skill id %q", skill.ID)
		}
		if skill.CategoryID != "" {
			if _, ok := categories[skill.CategoryID]; !ok {
				return fmt.Errorf("backup skill %q refers to unknown category", skill.ID)
			}
		}
		skills[skill.ID] = struct{}{}
	}
	versions := make(map[string]struct{}, len(payload.Versions))
	for _, version := range payload.Versions {
		if _, ok := skills[version.SkillID]; !ok || version.Number < 1 {
			return fmt.Errorf("backup version refers to unknown skill or invalid number")
		}
		if version.RestoredFrom < 0 {
			return fmt.Errorf("backup version has invalid restore source")
		}
		key := fmt.Sprintf("%s\x00%d", version.SkillID, version.Number)
		if _, ok := versions[key]; ok {
			return fmt.Errorf("duplicate backup version %s v%d", version.SkillID, version.Number)
		}
		versions[key] = struct{}{}
	}
	for _, file := range payload.Files {
		key := fmt.Sprintf("%s\x00%d", file.SkillID, file.Version)
		if _, ok := versions[key]; !ok {
			return fmt.Errorf("backup file refers to unknown version")
		}
		if file.Path == "" || strings.HasPrefix(file.Path, "/") || strings.Contains(file.Path, "..") || strings.Contains(file.Path, "\\") {
			return fmt.Errorf("backup file has invalid path %q", file.Path)
		}
	}
	for _, relation := range payload.SkillTags {
		if _, ok := skills[relation.SkillID]; !ok {
			return fmt.Errorf("backup skill tag refers to unknown skill")
		}
		if _, ok := tags[relation.TagID]; !ok {
			return fmt.Errorf("backup skill tag refers to unknown tag")
		}
	}
	return nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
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
