package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"private-skill-hub/internal/store"
)

func (s *Server) mcpListSkills(ctx context.Context, query, category, tag string, archived bool) (map[string]any, bool, error) {
	var skills []store.Skill
	var err error
	if archived {
		skills, err = s.store.ListArchivedSkills(ctx)
	} else {
		skills, err = s.store.SearchSkills(ctx, store.SearchFilter{Query: query, Category: category, Tag: tag})
	}
	if err != nil {
		return nil, true, err
	}
	if archived {
		filtered := make([]store.Skill, 0, len(skills))
		for _, skill := range skills {
			skillTags, tagErr := s.store.TagsForSkill(ctx, skill.ID)
			if tagErr != nil {
				return nil, true, tagErr
			}
			skill.Tags = skillTags
			if category != "" && skill.Category != category {
				continue
			}
			if tag != "" && !containsStringFold(skillTags, tag) {
				continue
			}
			if strings.TrimSpace(query) != "" && !mcpArchivedSkillMatches(ctx, s.store, skill, query) {
				continue
			}
			filtered = append(filtered, skill)
		}
		skills = filtered
	}
	items := make([]map[string]any, 0, len(skills))
	for _, skill := range skills {
		items = append(items, map[string]any{
			"id": skill.ID, "name": skill.Name, "summary": skill.Summary, "category": skill.Category,
			"version": skill.Version, "revision": skill.Revision, "source": skill.Source, "tags": nonNilStrings(skill.Tags), "archived": skill.Archived,
		})
	}
	return map[string]any{"skills": items}, true, nil
}

func mcpArchivedSkillMatches(ctx context.Context, storage *store.Store, skill store.Skill, query string) bool {
	detail, err := storage.GetArchivedSkill(ctx, skill.ID)
	if err != nil {
		return false
	}
	q := strings.ToLower(strings.TrimSpace(query))
	fields := append([]string{skill.Name, skill.Summary, detail.SkillMarkdown}, skill.Tags...)
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	return false
}

func containsStringFold(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func (s *Server) mcpGetSkill(ctx context.Context, id string, version int) (map[string]any, bool, error) {
	id = strings.TrimSpace(id)
	if version == 0 {
		detail, err := s.store.GetSkillIncludingArchived(ctx, id)
		if err != nil {
			return nil, true, fmt.Errorf("Skill not found: %s", id)
		}
		files, err := s.store.SkillVersionFiles(ctx, id, detail.Version)
		if err != nil {
			return nil, true, err
		}
		return map[string]any{
			"id": detail.ID, "name": detail.Name, "summary": detail.Summary, "category": detail.Category,
			"version": detail.Version, "revision": detail.Revision, "source": detail.Source,
			"createdAt": detail.CreatedAt, "archived": detail.Archived, "tags": nonNilStrings(detail.Tags),
			"markdown":            detail.SkillMarkdown,
			"sourceRepositoryUrl": detail.SourceRepositoryURL, "sourceDirectory": detail.SourceDirectory,
			"sourceCommit": detail.SourceCommit, "sourceUrl": detail.SourceURL, "sourceImportedAt": detail.SourceImportedAt,
			"files": mcpFileInventory(files),
		}, true, nil
	}
	versionDetail, err := s.store.GetSkillVersion(ctx, id, version)
	if err != nil {
		return nil, true, fmt.Errorf("Skill version not found: %s v%d", id, version)
	}
	files, err := s.store.SkillVersionFiles(ctx, id, version)
	if err != nil {
		return nil, true, err
	}
	return map[string]any{
		"id": id, "version": versionDetail.Number, "createdAt": versionDetail.CreatedAt, "source": versionDetail.Source,
		"restoredFrom": versionDetail.RestoredFrom, "markdown": versionDetail.Markdown,
		"sourceRepositoryUrl": versionDetail.SourceRepositoryURL, "sourceDirectory": versionDetail.SourceDirectory,
		"sourceCommit": versionDetail.SourceCommit, "sourceUrl": versionDetail.SourceURL, "sourceImportedAt": versionDetail.SourceImportedAt,
		"files": mcpFileInventory(files),
	}, true, nil
}

func mcpFileInventory(files []store.VersionFile) []map[string]any {
	inventory := make([]map[string]any, 0, len(files))
	for _, file := range files {
		sum := sha256.Sum256(file.Data)
		entry := map[string]any{
			"path": file.Path, "size": len(file.Data), "sha256": hex.EncodeToString(sum[:]), "mode": file.Mode,
		}
		if file.Path == "SKILL.md" || strings.HasSuffix(strings.ToLower(file.Path), ".md") || strings.HasSuffix(strings.ToLower(file.Path), ".txt") || strings.HasSuffix(strings.ToLower(file.Path), ".json") || strings.HasSuffix(strings.ToLower(file.Path), ".yaml") || strings.HasSuffix(strings.ToLower(file.Path), ".yml") {
			entry["text"] = string(file.Data)
			entry["encoding"] = "utf8"
		} else {
			entry["dataBase64"] = base64.StdEncoding.EncodeToString(file.Data)
			entry["encoding"] = "base64"
		}
		inventory = append(inventory, entry)
	}
	return inventory
}

func (s *Server) mcpCreateSkill(ctx context.Context, decoder *json.Decoder) (map[string]any, bool, error) {
	var args struct {
		Name        string               `json:"name"`
		Summary     string               `json:"summary"`
		Category    string               `json:"category"`
		Markdown    string               `json:"markdown"`
		Attachments []mcpAttachmentInput `json:"attachments"`
		Tags        *[]string            `json:"tags"`
	}
	if err := decodeMCPArgs(decoder, &args); err != nil {
		return nil, true, err
	}
	attachments, err := decodeMCPAttachments(args.Attachments)
	if err != nil {
		return nil, true, err
	}
	var tags []string
	if args.Tags != nil {
		tags = *args.Tags
	}
	limitErr := s.validateMCPAttachmentLimits(attachments)
	if limitErr != nil {
		return nil, true, limitErr
	}
	skill, err := s.store.CreateMCP(ctx, store.NewSkill{Name: args.Name, Summary: args.Summary, Category: args.Category, Markdown: args.Markdown}, attachments, tags, time.Now().UTC())
	if err != nil {
		return nil, true, err
	}
	return s.mcpGetSkill(ctx, skill.ID, 0)
}

func (s *Server) mcpUpdateSkill(ctx context.Context, decoder *json.Decoder) (map[string]any, bool, error) {
	var args struct {
		ID               string                `json:"id"`
		ExpectedVersion  int                   `json:"expectedVersion"`
		ExpectedRevision int                   `json:"expectedRevision"`
		Name             string                `json:"name"`
		Summary          string                `json:"summary"`
		Category         string                `json:"category"`
		Markdown         string                `json:"markdown"`
		Attachments      *[]mcpAttachmentInput `json:"attachments"`
		Tags             *[]string             `json:"tags"`
	}
	if err := decodeMCPArgs(decoder, &args); err != nil {
		return nil, true, err
	}
	if args.ExpectedVersion < 1 || args.ExpectedRevision < 1 {
		return nil, true, fmt.Errorf("%w: expectedVersion and expectedRevision must be positive", errMCPInvalidArguments)
	}
	var attachmentsPtr *[]store.MCPFile
	if args.Attachments != nil {
		decoded, err := decodeMCPAttachments(*args.Attachments)
		if err != nil {
			return nil, true, err
		}
		if err := s.validateMCPAttachmentLimits(decoded); err != nil {
			return nil, true, err
		}
		attachmentsPtr = &decoded
	}
	_, err := s.store.UpdateMCP(ctx, args.ID, args.ExpectedVersion, args.ExpectedRevision,
		store.NewSkill{Name: args.Name, Summary: args.Summary, Category: args.Category, Markdown: args.Markdown}, attachmentsPtr, args.Tags, time.Now().UTC())
	if err != nil {
		return nil, true, mcpStoreError(err)
	}
	return s.mcpGetSkill(ctx, args.ID, 0)
}

func (s *Server) mcpRestoreSkillVersion(ctx context.Context, decoder *json.Decoder) (map[string]any, bool, error) {
	var args struct {
		ID               string `json:"id"`
		SourceVersion    int    `json:"sourceVersion"`
		ExpectedVersion  int    `json:"expectedVersion"`
		ExpectedRevision int    `json:"expectedRevision"`
	}
	if err := decodeMCPArgs(decoder, &args); err != nil {
		return nil, true, err
	}
	if args.SourceVersion < 1 || args.ExpectedVersion < 1 || args.ExpectedRevision < 1 {
		return nil, true, fmt.Errorf("%w: versions and revision must be positive", errMCPInvalidArguments)
	}
	if _, err := s.store.RestoreMCP(ctx, args.ID, args.SourceVersion, args.ExpectedVersion, args.ExpectedRevision, time.Now().UTC()); err != nil {
		return nil, true, mcpStoreError(err)
	}
	return s.mcpGetSkill(ctx, args.ID, 0)
}

func (s *Server) mcpListCategories(ctx context.Context, includeInactive bool) (map[string]any, bool, error) {
	categories, err := s.store.Categories(ctx, includeInactive)
	if err != nil {
		return nil, true, err
	}
	items := make([]map[string]any, 0, len(categories))
	for _, category := range categories {
		items = append(items, map[string]any{"id": category.ID, "name": category.Name, "active": category.Active})
	}
	return map[string]any{"categories": items}, true, nil
}

func (s *Server) mcpListTags(ctx context.Context, includeInactive bool) (map[string]any, bool, error) {
	tags, err := s.store.Tags(ctx, includeInactive)
	if err != nil {
		return nil, true, err
	}
	items := make([]map[string]any, 0, len(tags))
	for _, tag := range tags {
		items = append(items, map[string]any{"id": tag.ID, "name": tag.Name, "active": tag.Active})
	}
	return map[string]any{"tags": items}, true, nil
}

func (s *Server) validateMCPAttachmentLimits(attachments []store.MCPFile) error {
	limits := s.config.ImportLimits
	if len(attachments)+1 > limits.MaxFiles {
		return fmt.Errorf("attachment count exceeds limit %d", limits.MaxFiles)
	}
	var total int64
	for _, attachment := range attachments {
		if int64(len(attachment.Data)) > limits.MaxFileBytes {
			return fmt.Errorf("attachment %q exceeds %d bytes", attachment.Path, limits.MaxFileBytes)
		}
		total += int64(len(attachment.Data))
	}
	if total > limits.MaxTotalBytes {
		return fmt.Errorf("attachments exceed total limit %d bytes", limits.MaxTotalBytes)
	}
	return nil
}

var _ = sql.ErrNoRows
var _ = errors.Is
