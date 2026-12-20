package web

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"private-skill-hub/internal/store"
)

var errMCPInvalidArguments = errors.New("invalid tool arguments")

type mcpToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func mcpToolDefinitions() []mcpToolSpec {
	object := func(properties map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	prop := func(typ, description string) map[string]any {
		return map[string]any{"type": typ, "description": description}
	}
	return []mcpToolSpec{
		{Name: "list_skills", Description: "List Skills with optional keyword, category, tag and archive filters. Returns id, name, summary, category, version, revision, tags and archive state.", InputSchema: object(map[string]any{
			"query":    prop("string", "Optional case-insensitive keyword across name, summary, tags, markdown and file names"),
			"category": prop("string", "Optional exact category name"),
			"tag":      prop("string", "Optional exact tag name"),
			"archived": map[string]any{"type": "boolean", "description": "When true list archived Skills instead of active Skills"},
		})},
		{Name: "get_skill", Description: "Read one Skill with its metadata, full SKILL.md markdown, tags and attachment file inventory (path, size, SHA-256, mode).", InputSchema: object(map[string]any{
			"id": prop("string", "Skill id"),
		}, "id")},
		{Name: "list_skill_versions", Description: "List immutable versions of a Skill, newest first, with source, restoredFrom and creation time.", InputSchema: object(map[string]any{
			"id": prop("string", "Skill id"),
		}, "id")},
		{Name: "get_skill_version", Description: "Read one immutable Skill version, including its markdown and complete file inventory with SHA-256.", InputSchema: object(map[string]any{
			"id":      prop("string", "Skill id"),
			"version": map[string]any{"type": "integer", "minimum": 1, "description": "Version number"},
		}, "id", "version")},
		{Name: "compare_skill_versions", Description: "Compare the SKILL.md markdown of two versions and return a readable line diff.", InputSchema: object(map[string]any{
			"id":   prop("string", "Skill id"),
			"from": map[string]any{"type": "integer", "minimum": 1},
			"to":   map[string]any{"type": "integer", "minimum": 1},
		}, "id", "from", "to")},
		{Name: "create_skill", Description: "Create a Skill with its first immutable version. Optional attachments form the complete non-SKILL.md file set; optional tags are applied atomically.", InputSchema: object(map[string]any{
			"name":        prop("string", "Skill name (1-120 characters)"),
			"summary":     prop("string", "Skill summary (1-500 characters)"),
			"category":    prop("string", "Active category name"),
			"markdown":    prop("string", "Full SKILL.md content"),
			"attachments": mcpAttachmentsSchema(),
			"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Complete tag name set"},
		}, "name", "summary", "category", "markdown")},
		{Name: "update_skill", Description: "Update an existing Skill. Requires expectedVersion and expectedRevision from a prior read. Markdown or attachment changes create an immutable new version; metadata-only changes bump only the revision. A supplied attachments list replaces the complete attachment set; omit it to keep attachments.", InputSchema: object(map[string]any{
			"id":               prop("string", "Skill id"),
			"expectedVersion":  map[string]any{"type": "integer", "minimum": 1, "description": "Version observed by the Agent"},
			"expectedRevision": map[string]any{"type": "integer", "minimum": 1, "description": "Revision observed by the Agent"},
			"name":             prop("string", "Optional new Skill name"),
			"summary":          prop("string", "Optional new summary"),
			"category":         prop("string", "Optional active category name"),
			"markdown":         prop("string", "Optional full new SKILL.md content"),
			"attachments":      mcpAttachmentsSchema(),
			"tags":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional complete tag name set"},
		}, "id", "expectedVersion", "expectedRevision")},
		{Name: "restore_skill_version", Description: "Restore the complete immutable file set of an older version as a new version. Requires expectedVersion and expectedRevision from a prior read.", InputSchema: object(map[string]any{
			"id":               prop("string", "Skill id"),
			"sourceVersion":    map[string]any{"type": "integer", "minimum": 1, "description": "Version to restore from"},
			"expectedVersion":  map[string]any{"type": "integer", "minimum": 1, "description": "Current version observed by the Agent"},
			"expectedRevision": map[string]any{"type": "integer", "minimum": 1, "description": "Current revision observed by the Agent"},
		}, "id", "sourceVersion", "expectedVersion", "expectedRevision")},
		{Name: "list_categories", Description: "List category names with active state.", InputSchema: object(map[string]any{
			"includeInactive": map[string]any{"type": "boolean", "description": "Include disabled categories"},
		})},
		{Name: "create_category", Description: "Create a category. A Skill's primary category is always a single layer.", InputSchema: object(map[string]any{
			"name": prop("string", "Category name (1-80 characters)"),
		}, "name")},
		{Name: "stop_category", Description: "Disable a category that is not used by any active Skill.", InputSchema: object(map[string]any{
			"name": prop("string", "Category name"),
		}, "name")},
		{Name: "move_skill_category", Description: "Move an active Skill to another active category. Requires expectedRevision from a prior read; a stale revision returns a conflict.", InputSchema: object(map[string]any{
			"id":               prop("string", "Skill id"),
			"category":         prop("string", "Target active category name"),
			"expectedRevision": map[string]any{"type": "integer", "minimum": 1, "description": "Revision observed by the Agent"},
		}, "id", "category", "expectedRevision")},
		{Name: "list_tags", Description: "List tag names with active state.", InputSchema: object(map[string]any{
			"includeInactive": map[string]any{"type": "boolean", "description": "Include disabled tags"},
		})},
		{Name: "create_tag", Description: "Create a tag.", InputSchema: object(map[string]any{
			"name": prop("string", "Tag name (1-80 characters)"),
		}, "name")},
		{Name: "stop_tag", Description: "Disable a tag that is not used by any active Skill.", InputSchema: object(map[string]any{
			"name": prop("string", "Tag name"),
		}, "name")},
		{Name: "assign_skill_tags", Description: "Replace the complete tag set of an active Skill. Tags are created when they are new and active. Requires expectedRevision from a prior read; a stale revision returns a conflict.", InputSchema: object(map[string]any{
			"id":               prop("string", "Skill id"),
			"tags":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Complete tag name set (may be empty)"},
			"expectedRevision": map[string]any{"type": "integer", "minimum": 1, "description": "Revision observed by the Agent"},
		}, "id", "tags", "expectedRevision")},
		{Name: "archive_skill", Description: "Archive an active Skill. Archiving permanently revokes its share links. Requires expectedRevision.", InputSchema: object(map[string]any{
			"id":               prop("string", "Skill id"),
			"expectedRevision": map[string]any{"type": "integer", "minimum": 1, "description": "Revision observed by the Agent"},
		}, "id", "expectedRevision")},
		{Name: "unarchive_skill", Description: "Restore an archived Skill to the active library. Requires expectedRevision.", InputSchema: object(map[string]any{
			"id":               prop("string", "Skill id"),
			"expectedRevision": map[string]any{"type": "integer", "minimum": 1, "description": "Revision observed by the Agent"},
		}, "id", "expectedRevision")},
	}
}

func mcpAttachmentsSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "Complete non-SKILL.md attachment set: relative paths only, no traversal or duplicates. Each item is either {path, text} or {path, dataBase64}, optional mode (default 0644). Omit the field to leave attachments unchanged; pass [] to remove all attachments.",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":       map[string]any{"type": "string", "description": "Safe relative path such as references/guide.md"},
				"text":       map[string]any{"type": "string", "description": "UTF-8 text content (alternative to dataBase64)"},
				"dataBase64": map[string]any{"type": "string", "description": "Base64 encoded binary content (alternative to text)"},
				"mode":       map[string]any{"type": "integer", "minimum": 0, "maximum": 511, "description": "Unix permission bits; defaults to 0644"},
			},
			"required":             []string{"path"},
			"additionalProperties": false,
		},
	}
}

func (s *Server) callMCPTool(ctx context.Context, name string, raw json.RawMessage) (map[string]any, bool, error) {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	switch name {
	case "list_skills":
		var args struct {
			Query    string `json:"query"`
			Category string `json:"category"`
			Tag      string `json:"tag"`
			Archived bool   `json:"archived"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		return s.mcpListSkills(ctx, args.Query, args.Category, args.Tag, args.Archived)
	case "get_skill":
		var args struct {
			ID string `json:"id"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if strings.TrimSpace(args.ID) == "" {
			return nil, true, fmt.Errorf("%w: id is required", errMCPInvalidArguments)
		}
		return s.mcpGetSkill(ctx, args.ID, 0)
	case "list_skill_versions":
		var args struct {
			ID string `json:"id"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		versions, err := s.store.ListSkillVersions(ctx, strings.TrimSpace(args.ID))
		if err != nil {
			return nil, true, fmt.Errorf("Skill not found: %s", args.ID)
		}
		items := make([]map[string]any, 0, len(versions))
		for _, version := range versions {
			items = append(items, map[string]any{
				"version": version.Number, "createdAt": version.CreatedAt, "source": version.Source,
				"restoredFrom": version.RestoredFrom, "markdownLength": len([]rune(version.Markdown)),
			})
		}
		return map[string]any{"id": args.ID, "versions": items}, true, nil
	case "get_skill_version":
		var args struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if args.Version < 1 {
			return nil, true, fmt.Errorf("%w: version must be a positive integer", errMCPInvalidArguments)
		}
		return s.mcpGetSkill(ctx, args.ID, args.Version)
	case "compare_skill_versions":
		var args struct {
			ID   string `json:"id"`
			From int    `json:"from"`
			To   int    `json:"to"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if args.From < 1 || args.To < 1 {
			return nil, true, fmt.Errorf("%w: from and to must be positive integers", errMCPInvalidArguments)
		}
		from, err := s.store.GetSkillVersion(ctx, args.ID, args.From)
		if err != nil {
			return nil, true, fmt.Errorf("version v%d not found", args.From)
		}
		to, err := s.store.GetSkillVersion(ctx, args.ID, args.To)
		if err != nil {
			return nil, true, fmt.Errorf("version v%d not found", args.To)
		}
		return map[string]any{"id": args.ID, "from": args.From, "to": args.To, "diff": readableLineDiff(from.Markdown, to.Markdown)}, true, nil
	case "create_skill":
		return s.mcpCreateSkill(ctx, decoder)
	case "update_skill":
		return s.mcpUpdateSkill(ctx, decoder)
	case "restore_skill_version":
		return s.mcpRestoreSkillVersion(ctx, decoder)
	case "list_categories":
		var args struct {
			IncludeInactive bool `json:"includeInactive"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		return s.mcpListCategories(ctx, args.IncludeInactive)
	case "create_category":
		var args struct {
			Name string `json:"name"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		category, err := s.store.CreateCategory(ctx, args.Name)
		if err != nil {
			return nil, true, fmt.Errorf("cannot create category: %w", err)
		}
		return map[string]any{"id": category.ID, "name": category.Name, "active": category.Active}, true, nil
	case "stop_category":
		var args struct {
			Name string `json:"name"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if err := s.store.StopCategory(ctx, args.Name); err != nil {
			return nil, true, fmt.Errorf("cannot disable category: %w", err)
		}
		return map[string]any{"name": args.Name, "active": false}, true, nil
	case "move_skill_category":
		var args struct {
			ID               string `json:"id"`
			Category         string `json:"category"`
			ExpectedRevision int    `json:"expectedRevision"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if args.ExpectedRevision < 1 {
			return nil, true, fmt.Errorf("%w: expectedRevision must be a positive integer", errMCPInvalidArguments)
		}
		if err := s.store.MoveSkillCategoryMCP(ctx, args.ID, args.Category, args.ExpectedRevision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, true, fmt.Errorf("Skill not found: %s", args.ID)
			}
			if errors.Is(err, store.ErrInvalidSkill) {
				return nil, true, fmt.Errorf("cannot move Skill: %w", err)
			}
			return nil, true, mcpStoreError(err)
		}
		return s.mcpGetSkill(ctx, args.ID, 0)
	case "list_tags":
		var args struct {
			IncludeInactive bool `json:"includeInactive"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		return s.mcpListTags(ctx, args.IncludeInactive)
	case "create_tag":
		var args struct {
			Name string `json:"name"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		tag, err := s.store.CreateTag(ctx, args.Name)
		if err != nil {
			return nil, true, fmt.Errorf("cannot create tag: %w", err)
		}
		return map[string]any{"id": tag.ID, "name": tag.Name, "active": tag.Active}, true, nil
	case "stop_tag":
		var args struct {
			Name string `json:"name"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if err := s.store.StopTag(ctx, args.Name); err != nil {
			return nil, true, fmt.Errorf("cannot disable tag: %w", err)
		}
		return map[string]any{"name": args.Name, "active": false}, true, nil
	case "assign_skill_tags":
		var args struct {
			ID               string   `json:"id"`
			Tags             []string `json:"tags"`
			ExpectedRevision int      `json:"expectedRevision"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if args.Tags == nil {
			return nil, true, fmt.Errorf("%w: tags is required", errMCPInvalidArguments)
		}
		if args.ExpectedRevision < 1 {
			return nil, true, fmt.Errorf("%w: expectedRevision must be a positive integer", errMCPInvalidArguments)
		}
		if err := s.store.SetSkillTagsMCP(ctx, args.ID, args.Tags, args.ExpectedRevision, time.Now().UTC()); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, true, fmt.Errorf("Skill not found: %s", args.ID)
			}
			if errors.Is(err, store.ErrInvalidSkill) {
				return nil, true, fmt.Errorf("cannot assign tags: %w", err)
			}
			return nil, true, mcpStoreError(err)
		}
		return s.mcpGetSkill(ctx, args.ID, 0)
	case "archive_skill":
		var args struct {
			ID               string `json:"id"`
			ExpectedRevision int    `json:"expectedRevision"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if err := s.store.ArchiveSkill(ctx, args.ID, args.ExpectedRevision); err != nil {
			return nil, true, mcpStoreError(err)
		}
		return s.mcpGetSkill(ctx, args.ID, 0)
	case "unarchive_skill":
		var args struct {
			ID               string `json:"id"`
			ExpectedRevision int    `json:"expectedRevision"`
		}
		if err := decodeMCPArgs(decoder, &args); err != nil {
			return nil, true, err
		}
		if err := s.store.UnarchiveSkill(ctx, args.ID, args.ExpectedRevision); err != nil {
			return nil, true, mcpStoreError(err)
		}
		return s.mcpGetSkill(ctx, args.ID, 0)
	default:
		return nil, false, nil
	}
}

func decodeMCPArgs(decoder *json.Decoder, target any) error {
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("%w: %v", errMCPInvalidArguments, err)
	}
	return nil
}

func mcpStoreError(err error) error {
	switch {
	case errors.Is(err, store.ErrVersionConflict):
		return fmt.Errorf("conflict: version or revision changed; read the Skill again before writing")
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("Skill not found or not in the expected archive state")
	default:
		return err
	}
}

type mcpAttachmentInput struct {
	Path       string  `json:"path"`
	Text       *string `json:"text"`
	DataBase64 *string `json:"dataBase64"`
	Mode       uint32  `json:"mode"`
}

func decodeMCPAttachments(attachments []mcpAttachmentInput) ([]store.MCPFile, error) {
	files := make([]store.MCPFile, 0, len(attachments))
	for _, item := range attachments {
		if item.Text == nil && item.DataBase64 == nil {
			return nil, fmt.Errorf("%w: attachment %q needs text or dataBase64", errMCPInvalidArguments, item.Path)
		}
		if item.Text != nil && item.DataBase64 != nil {
			return nil, fmt.Errorf("%w: attachment %q must not set both text and dataBase64", errMCPInvalidArguments, item.Path)
		}
		var data []byte
		var err error
		if item.Text != nil {
			data = []byte(*item.Text)
		} else {
			data, err = base64.StdEncoding.DecodeString(*item.DataBase64)
			if err != nil {
				if raw, rawErr := base64.RawStdEncoding.DecodeString(*item.DataBase64); rawErr == nil {
					data = raw
				} else {
					return nil, fmt.Errorf("%w: attachment %q has invalid base64", errMCPInvalidArguments, item.Path)
				}
			}
		}
		files = append(files, store.MCPFile{Path: item.Path, Data: data, Mode: item.Mode})
	}
	return files, nil
}
