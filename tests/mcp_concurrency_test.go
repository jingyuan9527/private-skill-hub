package tests

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func mcpToolErrorMessage(t *testing.T, envelope mcpEnvelope) string {
	t.Helper()
	if envelope.Error != nil {
		t.Fatalf("expected MCP tool error result, got JSON-RPC error: %+v", envelope.Error)
	}
	if !envelope.Result.IsError {
		t.Fatalf("expected MCP tool error result, got success: %+v", envelope.Result)
	}
	detail, _ := envelope.Result.StructuredContent["error"].(map[string]any)
	message, _ := detail["message"].(string)
	if message == "" {
		t.Fatalf("MCP tool error lacks structured message: %+v", envelope.Result)
	}
	return message
}

func mcpCurrentRevision(t *testing.T, baseURL, bearer, id string) int {
	t.Helper()
	_, envelope := mcpToolCall(t, baseURL, bearer, "get_skill", map[string]any{"id": id})
	skill := mcpStructured(t, envelope)
	return int(skill["revision"].(float64))
}

func TestMcpCategoryMoveRequiresFreshExpectedRevision(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)

	_, created := mcpToolCall(t, baseURL, bearer, "create_skill", map[string]any{
		"name": "Category guarded", "summary": "Move requires expectedRevision", "category": "其他", "markdown": "# Category guarded\n",
	})
	id := mcpStructured(t, created)["id"].(string)
	if _, envelope := mcpToolCall(t, baseURL, bearer, "create_category", map[string]any{"name": "并发分类"}); envelope.Result.IsError {
		t.Fatalf("create_category failed: %+v", envelope.Result)
	}

	staleResponse, stale := mcpToolCall(t, baseURL, bearer, "move_skill_category", map[string]any{
		"id": id, "category": "并发分类", "expectedRevision": 99,
	})
	if staleResponse.StatusCode != http.StatusOK {
		t.Fatalf("stale move HTTP status = %d, want 200 tool error", staleResponse.StatusCode)
	}
	if message := mcpToolErrorMessage(t, stale); !strings.Contains(message, "conflict") {
		t.Fatalf("stale move error message = %q, want conflict", message)
	}
	_, unchanged := mcpToolCall(t, baseURL, bearer, "get_skill", map[string]any{"id": id})
	skill := mcpStructured(t, unchanged)
	if skill["category"] != "其他" || int(skill["revision"].(float64)) != 1 {
		t.Fatalf("stale move changed the Skill: %+v", skill)
	}

	_, moved := mcpToolCall(t, baseURL, bearer, "move_skill_category", map[string]any{
		"id": id, "category": "并发分类", "expectedRevision": 1,
	})
	movedSkill := mcpStructured(t, moved)
	if movedSkill["category"] != "并发分类" || int(movedSkill["revision"].(float64)) != 2 {
		t.Fatalf("fresh move result = %+v, want category 并发分类 revision 2", movedSkill)
	}

	mcpToolCallExpectingInvalidParams(t, baseURL, bearer, "move_skill_category", map[string]any{
		"id": id, "category": "其他",
	})
}

func TestMcpTagAssignRequiresFreshExpectedRevision(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)

	_, created := mcpToolCall(t, baseURL, bearer, "create_skill", map[string]any{
		"name": "Tags guarded", "summary": "Tag writes require expectedRevision", "category": "其他", "markdown": "# Tags guarded\n",
	})
	id := mcpStructured(t, created)["id"].(string)

	staleResponse, stale := mcpToolCall(t, baseURL, bearer, "assign_skill_tags", map[string]any{
		"id": id, "tags": []string{"stale-tag"}, "expectedRevision": 99,
	})
	if staleResponse.StatusCode != http.StatusOK {
		t.Fatalf("stale tag assignment HTTP status = %d, want 200 tool error", staleResponse.StatusCode)
	}
	if message := mcpToolErrorMessage(t, stale); !strings.Contains(message, "conflict") {
		t.Fatalf("stale tag assignment error message = %q, want conflict", message)
	}
	_, unchanged := mcpToolCall(t, baseURL, bearer, "get_skill", map[string]any{"id": id})
	skill := mcpStructured(t, unchanged)
	if tags, _ := skill["tags"].([]any); len(tags) != 0 || int(skill["revision"].(float64)) != 1 {
		t.Fatalf("stale tag assignment changed the Skill: %+v", skill)
	}

	_, assigned := mcpToolCall(t, baseURL, bearer, "assign_skill_tags", map[string]any{
		"id": id, "tags": []string{"alpha", "beta"}, "expectedRevision": 1,
	})
	tagged := mcpStructured(t, assigned)
	if len(tagged["tags"].([]any)) != 2 || int(tagged["revision"].(float64)) != 2 {
		t.Fatalf("fresh tag assignment = %+v, want two tags and revision 2", tagged)
	}

	mcpToolCallExpectingInvalidParams(t, baseURL, bearer, "assign_skill_tags", map[string]any{
		"id": id, "tags": []string{"no-revision"},
	})
}

func TestMcpUpdateSkillRejectsStaleTagsAndAttachmentDeletes(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)

	_, created := mcpToolCall(t, baseURL, bearer, "create_skill", map[string]any{
		"name": "Update guarded", "summary": "Stale updates must not delete content", "category": "其他", "markdown": "# Update guarded\n",
		"attachments": []map[string]any{{"path": "notes.txt", "text": "keep me"}},
		"tags":        []string{"initial"},
	})
	id := mcpStructured(t, created)["id"].(string)

	// A concurrent edit bumps version/revision.
	_, updated := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 1, "expectedRevision": 1, "summary": "Edited by another writer",
	})
	afterEdit := mcpStructured(t, updated)
	if int(afterEdit["revision"].(float64)) != 2 || int(afterEdit["version"].(float64)) != 1 {
		t.Fatalf("metadata edit result = %+v", afterEdit)
	}

	// Stale metadata/markdown/tags/attachments deletion must all conflict.
	for label, args := range map[string]map[string]any{
		"metadata":    {"id": id, "expectedVersion": 1, "expectedRevision": 1, "name": "Stale name"},
		"markdown":    {"id": id, "expectedVersion": 1, "expectedRevision": 1, "markdown": "# Stale rewrite\n"},
		"tags":        {"id": id, "expectedVersion": 1, "expectedRevision": 1, "tags": []string{"stale-tag"}},
		"attachments": {"id": id, "expectedVersion": 1, "expectedRevision": 1, "attachments": []map[string]any{}},
	} {
		response, envelope := mcpToolCall(t, baseURL, bearer, "update_skill", args)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("stale %s update HTTP status = %d, want 200 tool error", label, response.StatusCode)
		}
		if message := mcpToolErrorMessage(t, envelope); !strings.Contains(message, "conflict") {
			t.Fatalf("stale %s update error = %q, want conflict", label, message)
		}
	}
	_, current := mcpToolCall(t, baseURL, bearer, "get_skill", map[string]any{"id": id})
	skill := mcpStructured(t, current)
	if skill["name"] != "Update guarded" || int(skill["revision"].(float64)) != 2 || int(skill["version"].(float64)) != 1 {
		t.Fatalf("stale updates changed the Skill: %+v", skill)
	}
	if !strings.Contains(skill["markdown"].(string), "# Update guarded") {
		t.Fatalf("stale update rewrote markdown: %q", skill["markdown"])
	}
	if tags := skill["tags"].([]any); len(tags) != 1 || tags[0] != "initial" {
		t.Fatalf("stale update changed tags: %+v", skill["tags"])
	}
	files := skill["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("stale attachment delete removed files: %+v", files)
	}

	// Fresh tags change through update_skill succeeds and bumps revision.
	_, retagged := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 1, "expectedRevision": 2, "tags": []string{"gamma"},
	})
	retaggedSkill := mcpStructured(t, retagged)
	if int(retaggedSkill["revision"].(float64)) != 3 || len(retaggedSkill["tags"].([]any)) != 1 || retaggedSkill["tags"].([]any)[0] != "gamma" {
		t.Fatalf("fresh update_skill tags = %+v", retaggedSkill)
	}
}

func mcpToolCallExpectingInvalidParams(t *testing.T, baseURL, bearer, tool string, arguments any) {
	t.Helper()
	args, _ := json.Marshal(arguments)
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 91, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": json.RawMessage(args)},
	})
	response := mcpPost(t, baseURL, bearer, string(body))
	raw, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var envelope mcpEnvelope
	_ = json.Unmarshal(raw, &envelope)
	if envelope.Error == nil || envelope.Error.Code != -32602 {
		t.Fatalf("%s without expectedRevision = HTTP %d body=%s, want JSON-RPC -32602", tool, response.StatusCode, raw)
	}
}

func TestMcpWriteToolSchemasRequireExpectedRevision(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)
	response := mcpPost(t, baseURL, bearer, `{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{}}`)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var result struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Required []string `json:"required"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	wantRequired := map[string][]string{
		"move_skill_category":   {"id", "category", "expectedRevision"},
		"assign_skill_tags":     {"id", "tags", "expectedRevision"},
		"update_skill":          {"id", "expectedVersion", "expectedRevision"},
		"restore_skill_version": {"id", "sourceVersion", "expectedVersion", "expectedRevision"},
		"archive_skill":         {"id", "expectedRevision"},
		"unarchive_skill":       {"id", "expectedRevision"},
	}
	gotRequired := map[string][]string{}
	for _, tool := range result.Result.Tools {
		gotRequired[tool.Name] = tool.InputSchema.Required
	}
	for name, required := range wantRequired {
		got := append([]string(nil), gotRequired[name]...)
		if len(got) != len(required) {
			t.Fatalf("%s required fields = %v, want %v", name, got, required)
		}
		for _, field := range required {
			found := false
			for _, candidate := range got {
				if candidate == field {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s required fields = %v, missing %q", name, got, field)
			}
		}
	}
}
