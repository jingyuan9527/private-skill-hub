package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"
)

const (
	mcpSourceName        = "mcp"
	mcpDefaultFileMode   = 0o644
	mcpMaxAttachmentMode = 0o777
)

// MCPFile is a complete file member in a Skill package snapshot.
type MCPFile struct {
	Path string
	Data []byte
	Mode uint32
}

type mcpFileInput struct {
	Path string
	Data []byte
	Mode uint32
}

// GetSkillIncludingArchived returns a Skill regardless of archive state. It is
// used by the Agent maintenance surface so archived items can still be read.
func (s *Store) GetSkillIncludingArchived(ctx context.Context, id string) (SkillDetail, error) {
	var detail SkillDetail
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, k.name, k.summary, COALESCE(c.name, k.category), k.created_at, v.number, k.revision, v.source, k.archived_at IS NOT NULL, f.content,
			v.source_repository_url, v.source_directory, v.source_commit, v.source_url, v.source_imported_at
		FROM skills k
		LEFT JOIN categories c ON c.id = k.category_id
		JOIN skill_versions v ON v.skill_id = k.id
		JOIN skill_files f ON f.skill_id = v.skill_id AND f.version_number = v.number AND f.path = 'SKILL.md'
		WHERE k.id = ? AND v.number = (SELECT MAX(number) FROM skill_versions WHERE skill_id = k.id)`, id,
	).Scan(&detail.ID, &detail.Name, &detail.Summary, &detail.Category, &detail.CreatedAt, &detail.Version, &detail.Revision, &detail.Source, &detail.Archived, &detail.SkillMarkdown,
		&detail.SourceRepositoryURL, &detail.SourceDirectory, &detail.SourceCommit, &detail.SourceURL, &detail.SourceImportedAt)
	if err != nil {
		return SkillDetail{}, err
	}
	tags, err := s.TagsForSkill(ctx, id)
	if err != nil {
		return SkillDetail{}, err
	}
	detail.Tags = tags
	return detail, nil
}

func (s *Store) CreateMCP(ctx context.Context, input NewSkill, attachments []MCPFile, tags []string, now time.Time) (Skill, error) {
	input, err := normalizeNewSkill(input)
	if err != nil {
		return Skill{}, err
	}
	normalizedTags, err := validateMCPTags(tags)
	if err != nil {
		return Skill{}, err
	}
	files, err := completeFileSet(input.Markdown, attachments, mcpDefaultFileMode)
	if err != nil {
		return Skill{}, err
	}
	id, err := randomID()
	if err != nil {
		return Skill{}, err
	}
	timestamp := now.UTC().Format(time.RFC3339Nano)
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
		id, input.Name, input.Summary, input.Category, categoryID, timestamp); err != nil {
		return Skill{}, fmt.Errorf("create mcp skill: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, original_source) VALUES (?, 1, ?, ?, ?, ?)`,
		id, timestamp, mcpSourceName, mcpDigest(files), mcpSourceName); err != nil {
		return Skill{}, fmt.Errorf("create mcp skill version: %w", err)
	}
	if err := insertMCPFiles(ctx, tx, id, 1, files); err != nil {
		return Skill{}, err
	}
	if err := applyMCPTags(ctx, tx, id, normalizedTags, timestamp); err != nil {
		return Skill{}, err
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, fmt.Errorf("commit mcp skill: %w", err)
	}
	return Skill{ID: id, Name: input.Name, Summary: input.Summary, Category: input.Category, CreatedAt: timestamp, Version: 1, Revision: 1, Source: mcpSourceName, Tags: normalizedTags}, nil
}

// UpdateMCP applies metadata, markdown and/or attachment changes. A nil
// attachments slice leaves existing attachments unchanged; a non-nil slice
// replaces the complete attachment set. Only changes that alter files create a
// new immutable version; metadata-only changes bump the revision only.
func (s *Store) UpdateMCP(ctx context.Context, id string, expectedVersion, expectedRevision int, input NewSkill, attachments *[]MCPFile, tags *[]string, now time.Time) (Skill, error) {
	timestamp := now.UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var currentName, currentSummary, currentCategory string
	var currentRevision int
	var archivedAt sql.NullString
	var currentVersion int
	if err := tx.QueryRowContext(ctx, `SELECT k.name, k.summary, COALESCE(c.name, k.category), k.revision, k.archived_at
		FROM skills k LEFT JOIN categories c ON c.id = k.category_id WHERE k.id = ?`, id).
		Scan(&currentName, &currentSummary, &currentCategory, &currentRevision, &archivedAt); err != nil {
		return Skill{}, err
	}
	if archivedAt.Valid {
		return Skill{}, sql.ErrNoRows
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) FROM skill_versions WHERE skill_id = ?`, id).Scan(&currentVersion); err != nil {
		return Skill{}, err
	}
	if currentVersion == 0 {
		return Skill{}, sql.ErrNoRows
	}
	if currentVersion != expectedVersion || currentRevision != expectedRevision {
		return Skill{}, ErrVersionConflict
	}
	currentFiles, err := queryMCPFiles(ctx, tx, id, currentVersion)
	if err != nil {
		return Skill{}, err
	}
	var currentMarkdown string
	for _, file := range currentFiles {
		if file.Path == "SKILL.md" {
			currentMarkdown = string(file.Data)
			break
		}
	}
	desired := NewSkill{
		Name:     firstNonEmpty(strings.TrimSpace(input.Name), currentName),
		Summary:  firstNonEmpty(strings.TrimSpace(input.Summary), currentSummary),
		Category: firstNonEmpty(strings.TrimSpace(input.Category), currentCategory),
		Markdown: strings.ReplaceAll(firstNonEmpty(input.Markdown, currentMarkdown), "\r\n", "\n"),
	}
	desired, err = normalizeNewSkill(desired)
	if err != nil {
		return Skill{}, err
	}
	desiredAttachments := make([]MCPFile, 0)
	if attachments == nil {
		for _, file := range currentFiles {
			if file.Path == "SKILL.md" {
				continue
			}
			desiredAttachments = append(desiredAttachments, file)
		}
	} else {
		desiredAttachments = *attachments
	}
	currentMode := uint32(mcpDefaultFileMode)
	for _, file := range currentFiles {
		if file.Path == "SKILL.md" && file.Mode != 0 {
			currentMode = file.Mode
			break
		}
	}
	desiredFiles, err := completeFileSetWithMode(desired.Markdown, desiredAttachments, currentMode, mcpDefaultFileMode)
	if err != nil {
		return Skill{}, err
	}

	var desiredTags []string
	tagsProvided := tags != nil
	if tagsProvided {
		desiredTags, err = validateMCPTags(*tags)
		if err != nil {
			return Skill{}, err
		}
	}
	currentTags, err := skillTagsTx(ctx, tx, id)
	if err != nil {
		return Skill{}, err
	}

	metadataChanged := currentName != desired.Name || currentSummary != desired.Summary || currentCategory != desired.Category
	contentChanged := !equalMCPFiles(currentFiles, desiredFiles)
	tagsChanged := tagsProvided && !equalStringSets(currentTags, desiredTags)
	if !metadataChanged && !contentChanged && !tagsChanged {
		return Skill{ID: id, Name: currentName, Summary: currentSummary, Category: currentCategory, Version: currentVersion, Revision: currentRevision, Source: mcpSourceName, Tags: currentTags}, nil
	}
	if metadataChanged {
		categoryID, err := categoryIDForName(ctx, tx, desired.Category)
		if err != nil {
			return Skill{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE skills SET name = ?, summary = ?, category = ?, category_id = ? WHERE id = ?`,
			desired.Name, desired.Summary, desired.Category, categoryID, id); err != nil {
			return Skill{}, fmt.Errorf("update mcp skill metadata: %w", err)
		}
	}
	nextVersion := currentVersion
	if contentChanged {
		nextVersion = currentVersion + 1
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, original_source) VALUES (?, ?, ?, ?, ?, ?)`,
			id, nextVersion, timestamp, mcpSourceName, mcpDigest(desiredFiles), mcpSourceName); err != nil {
			return Skill{}, fmt.Errorf("create mcp skill version: %w", err)
		}
		if err := insertMCPFiles(ctx, tx, id, nextVersion, desiredFiles); err != nil {
			return Skill{}, err
		}
	}
	if tagsProvided {
		if err := applyMCPTags(ctx, tx, id, desiredTags, timestamp); err != nil {
			return Skill{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET revision = revision + 1 WHERE id = ?`, id); err != nil {
		return Skill{}, fmt.Errorf("record mcp skill revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, fmt.Errorf("commit mcp skill update: %w", err)
	}
	resultTags := currentTags
	if tagsProvided {
		resultTags = desiredTags
	}
	return Skill{ID: id, Name: desired.Name, Summary: desired.Summary, Category: desired.Category, Version: nextVersion, Revision: currentRevision + 1, Source: mcpSourceName, Tags: resultTags}, nil
}

// RestoreMCP restores the complete immutable file set of sourceVersion as a
// new version, including attachments and file modes.
func (s *Store) RestoreMCP(ctx context.Context, id string, sourceVersion, expectedVersion, expectedRevision int, now time.Time) (Skill, error) {
	timestamp := now.UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Skill{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var currentVersion, currentRevision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT revision, archived_at FROM skills WHERE id = ?`, id).Scan(&currentRevision, &archivedAt); err != nil {
		return Skill{}, err
	}
	if archivedAt.Valid {
		return Skill{}, sql.ErrNoRows
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) FROM skill_versions WHERE skill_id = ?`, id).Scan(&currentVersion); err != nil {
		return Skill{}, err
	}
	if currentVersion == 0 {
		return Skill{}, sql.ErrNoRows
	}
	if currentVersion != expectedVersion || currentRevision != expectedRevision {
		return Skill{}, ErrVersionConflict
	}
	if sourceVersion < 1 || sourceVersion > currentVersion {
		return Skill{}, sql.ErrNoRows
	}
	files, err := queryMCPFiles(ctx, tx, id, sourceVersion)
	if err != nil {
		return Skill{}, err
	}
	nextVersion := currentVersion + 1
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, original_source, restored_from) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, nextVersion, timestamp, mcpSourceName, mcpDigest(files), mcpSourceName, sourceVersion); err != nil {
		return Skill{}, fmt.Errorf("create mcp restored version: %w", err)
	}
	if err := insertMCPFiles(ctx, tx, id, nextVersion, files); err != nil {
		return Skill{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE skills SET revision = revision + 1 WHERE id = ?`, id); err != nil {
		return Skill{}, fmt.Errorf("record mcp restore revision: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Skill{}, fmt.Errorf("commit mcp restore: %w", err)
	}
	return Skill{ID: id, Version: nextVersion, Revision: currentRevision + 1, Source: mcpSourceName}, nil
}

// MoveSkillCategoryMCP moves an active Skill to another active category only
// if its revision still matches expectedRevision. On success the Skill
// revision is incremented exactly once.
func (s *Store) MoveSkillCategoryMCP(ctx context.Context, skillID, category string, expectedRevision int) error {
	category = strings.TrimSpace(category)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var revision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT revision, archived_at FROM skills WHERE id = ?`, skillID).Scan(&revision, &archivedAt); err != nil {
		return err
	}
	if archivedAt.Valid {
		return sql.ErrNoRows
	}
	if revision != expectedRevision {
		return ErrVersionConflict
	}
	categoryID, err := categoryIDForName(ctx, tx, category)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE skills SET category = ?, category_id = ?, revision = revision + 1 WHERE id = ? AND revision = ?`, category, categoryID, skillID, expectedRevision)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrVersionConflict
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// SetSkillTagsMCP replaces the complete tag set of an active Skill only if
// its revision still matches expectedRevision. On success the Skill revision
// is incremented exactly once.
func (s *Store) SetSkillTagsMCP(ctx context.Context, skillID string, names []string, expectedRevision int, now time.Time) error {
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
	var revision int
	var archivedAt sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT revision, archived_at FROM skills WHERE id = ?`, skillID).Scan(&revision, &archivedAt); err != nil {
		return err
	}
	if archivedAt.Valid {
		return sql.ErrNoRows
	}
	if revision != expectedRevision {
		return ErrVersionConflict
	}
	timestamp := now.UTC().Format(time.RFC3339Nano)
	if err := applyMCPTags(ctx, tx, skillID, normalized, timestamp); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE skills SET revision = revision + 1 WHERE id = ? AND revision = ?`, skillID, expectedRevision)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrVersionConflict
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

func firstNonEmpty(candidates ...string) string {
	for _, candidate := range candidates {
		if candidate != "" {
			return candidate
		}
	}
	return ""
}

func validateMCPTags(names []string) ([]string, error) {
	normalized := normalizeTagNames(names)
	for _, name := range normalized {
		if len([]rune(name)) > 80 {
			return nil, fmt.Errorf("%w: tag name is too long", ErrInvalidSkill)
		}
	}
	return normalized, nil
}

func applyMCPTags(ctx context.Context, tx *sql.Tx, skillID string, names []string, now string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM skill_tags WHERE skill_id = ?`, skillID); err != nil {
		return err
	}
	for _, name := range names {
		var tagID string
		var active int
		err := tx.QueryRowContext(ctx, `SELECT id, active FROM tags WHERE name = ?`, name).Scan(&tagID, &active)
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
		} else if active != 1 {
			return fmt.Errorf("%w: tag %q is disabled", ErrInvalidSkill, name)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO skill_tags(skill_id, tag_id) VALUES (?, ?)`, skillID, tagID); err != nil {
			return err
		}
	}
	return nil
}

func skillTagsTx(ctx context.Context, tx *sql.Tx, skillID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT t.name FROM skill_tags st JOIN tags t ON t.id = st.tag_id WHERE st.skill_id = ? ORDER BY t.name`, skillID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// ValidateMCPFilePath enforces the same relative-path rules as package import:
// no absolute paths, traversal, backslashes, NUL bytes or duplicate paths.
func ValidateMCPFilePath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") {
		return "", fmt.Errorf("%w: invalid file path %q", ErrInvalidSkill, name)
	}
	if path.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "/../") {
		return "", fmt.Errorf("%w: invalid file path %q", ErrInvalidSkill, name)
	}
	if strings.HasSuffix(name, "/") {
		return "", fmt.Errorf("%w: invalid file path %q", ErrInvalidSkill, name)
	}
	return name, nil
}

func completeFileSet(markdown string, attachments []MCPFile, defaultMode uint32) ([]MCPFile, error) {
	return completeFileSetWithMode(markdown, attachments, defaultMode, defaultMode)
}

func completeFileSetWithMode(markdown string, attachments []MCPFile, markdownMode, attachmentDefaultMode uint32) ([]MCPFile, error) {
	if markdownMode == 0 {
		markdownMode = mcpDefaultFileMode
	}
	files := make([]MCPFile, 0, len(attachments)+1)
	files = append(files, MCPFile{Path: "SKILL.md", Data: []byte(markdown), Mode: markdownMode})
	seen := map[string]struct{}{"SKILL.md": {}}
	for _, attachment := range attachments {
		cleanPath, err := ValidateMCPFilePath(attachment.Path)
		if err != nil {
			return nil, err
		}
		if cleanPath == "SKILL.md" {
			return nil, fmt.Errorf("%w: SKILL.md must be supplied as markdown, not as an attachment", ErrInvalidSkill)
		}
		if _, duplicate := seen[cleanPath]; duplicate {
			return nil, fmt.Errorf("%w: duplicate file path %q", ErrInvalidSkill, cleanPath)
		}
		seen[cleanPath] = struct{}{}
		mode := attachment.Mode
		if mode == 0 {
			mode = attachmentDefaultMode
		}
		if mode > mcpMaxAttachmentMode {
			return nil, fmt.Errorf("%w: invalid file mode %#o", ErrInvalidSkill, mode)
		}
		if len(attachment.Data) == 0 {
			return nil, fmt.Errorf("%w: attachment %q is empty", ErrInvalidSkill, cleanPath)
		}
		files = append(files, MCPFile{Path: cleanPath, Data: append([]byte(nil), attachment.Data...), Mode: mode})
	}
	attachmentsOnly := files[1:]
	sort.Slice(attachmentsOnly, func(i, j int) bool { return attachmentsOnly[i].Path < attachmentsOnly[j].Path })
	return files, nil
}

func insertMCPFiles(ctx context.Context, tx *sql.Tx, skillID string, version int, files []MCPFile) error {
	for _, file := range files {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO skill_files(skill_id, version_number, path, content, mode) VALUES (?, ?, ?, ?, ?)`,
			skillID, version, file.Path, file.Data, file.Mode); err != nil {
			return fmt.Errorf("save mcp file %q: %w", file.Path, err)
		}
	}
	return nil
}

func queryMCPFiles(ctx context.Context, tx *sql.Tx, skillID string, version int) ([]MCPFile, error) {
	rows, err := tx.QueryContext(ctx, `SELECT path, content, mode FROM skill_files WHERE skill_id = ? AND version_number = ? ORDER BY path`, skillID, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := make([]MCPFile, 0)
	for rows.Next() {
		var file MCPFile
		if err := rows.Scan(&file.Path, &file.Data, &file.Mode); err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

func equalMCPFiles(left, right []MCPFile) bool {
	if len(left) != len(right) {
		return false
	}
	sortedLeft := append([]MCPFile(nil), left...)
	sortedRight := append([]MCPFile(nil), right...)
	sort.Slice(sortedLeft, func(i, j int) bool { return sortedLeft[i].Path < sortedLeft[j].Path })
	sort.Slice(sortedRight, func(i, j int) bool { return sortedRight[i].Path < sortedRight[j].Path })
	for i := range sortedLeft {
		if sortedLeft[i].Path != sortedRight[i].Path || sortedLeft[i].Mode != sortedRight[i].Mode || !bytesEqual(sortedLeft[i].Data, sortedRight[i].Data) {
			return false
		}
	}
	return true
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalStringSets(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	sortedLeft := append([]string(nil), left...)
	sortedRight := append([]string(nil), right...)
	sort.Strings(sortedLeft)
	sort.Strings(sortedRight)
	for i := range sortedLeft {
		if sortedLeft[i] != sortedRight[i] {
			return false
		}
	}
	return true
}

func mcpDigest(files []MCPFile) string {
	sorted := append([]MCPFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	hash := sha256.New()
	for _, file := range sorted {
		hash.Write([]byte(file.Path))
		hash.Write([]byte{0})
		hash.Write(file.Data)
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}
