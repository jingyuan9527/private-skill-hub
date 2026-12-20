package tests

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type mcpEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
		IsError           bool           `json:"isError"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func mcpToolCall(t *testing.T, baseURL, bearer, tool string, arguments any) (*http.Response, mcpEnvelope) {
	t.Helper()
	args, err := json.Marshal(arguments)
	if err != nil {
		t.Fatalf("encode MCP arguments: %v", err)
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 77, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": json.RawMessage(args)},
	})
	response := mcpPost(t, baseURL, bearer, string(body))
	raw, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var envelope mcpEnvelope
	_ = json.Unmarshal(raw, &envelope)
	return response, envelope
}

func mcpStructured(t *testing.T, envelope mcpEnvelope) map[string]any {
	t.Helper()
	if envelope.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", envelope.Error)
	}
	if envelope.Result.IsError {
		t.Fatalf("unexpected MCP tool error: %+v", envelope.Result)
	}
	if len(envelope.Result.Content) != 1 || envelope.Result.Content[0].Type != "text" || envelope.Result.Content[0].Text == "" {
		t.Fatalf("tool result lacks text content mirror: %+v", envelope.Result)
	}
	if len(envelope.Result.StructuredContent) == 0 {
		t.Fatalf("tool result lacks structuredContent: %+v", envelope.Result)
	}
	return envelope.Result.StructuredContent
}

func newMcpTestKey(t *testing.T, baseURL string) (*http.Client, string) {
	t.Helper()
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	key := createMcpKey(t, client, baseURL, appCSRFToken(t, loginBody), "Workflow Agent")
	return client, key.Key
}

func TestMcpCanCreateReadUpdateAndListSkillsWithOptimisticConcurrency(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)

	response, created := mcpToolCall(t, baseURL, bearer, "create_skill", map[string]any{
		"name":        "MCP authored skill",
		"summary":     "Created by an external maintenance Agent",
		"category":    "其他",
		"markdown":    "# MCP authored skill\n\nFirst version.\n",
		"attachments": []map[string]any{{"path": "references/guide.md", "text": "Guide v1"}, {"path": "assets/data.bin", "dataBase64": base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 255}), "mode": 0o600}},
		"tags":        []string{"agent", "mcp"},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("create_skill HTTP status = %d", response.StatusCode)
	}
	skill := mcpStructured(t, created)
	id, _ := skill["id"].(string)
	if id == "" || skill["name"] != "MCP authored skill" || skill["version"].(float64) != 1 || skill["revision"].(float64) != 1 || skill["source"] != "mcp" {
		t.Fatalf("created Skill = %+v", skill)
	}
	if tags, _ := skill["tags"].([]any); len(tags) != 2 {
		t.Fatalf("created Skill tags = %+v", skill["tags"])
	}
	files, _ := skill["files"].([]any)
	if len(files) != 3 {
		t.Fatalf("created Skill files = %+v", skill["files"])
	}
	var binaryFound bool
	for _, raw := range files {
		file := raw.(map[string]any)
		if file["path"] == "assets/data.bin" {
			binaryFound = true
			if file["encoding"] != "base64" || file["mode"].(float64) != 0o600 || file["size"].(float64) != 4 {
				t.Fatalf("binary attachment inventory = %+v", file)
			}
		}
	}
	if !binaryFound {
		t.Fatalf("binary attachment not returned: %+v", files)
	}

	_, listed := mcpToolCall(t, baseURL, bearer, "list_skills", map[string]any{"query": "external maintenance"})
	list := mcpStructured(t, listed)
	if items, _ := list["skills"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Fatalf("list_skills = %+v", list)
	}

	// A metadata-only update bumps revision but must not create a new version.
	_, metadataOnly := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 1, "expectedRevision": 1,
		"summary": "Metadata-only summary change",
	})
	updated := mcpStructured(t, metadataOnly)
	if updated["version"].(float64) != 1 || updated["revision"].(float64) != 2 || updated["summary"] != "Metadata-only summary change" {
		t.Fatalf("metadata-only update = %+v", updated)
	}

	// Content update creates a new version while preserving attachments if omitted.
	_, contentUpdate := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 1, "expectedRevision": 2,
		"markdown": "# MCP authored skill\n\nSecond version.\n",
	})
	second := mcpStructured(t, contentUpdate)
	if second["version"].(float64) != 2 || second["revision"].(float64) != 3 {
		t.Fatalf("content update = %+v", second)
	}
	if files, _ := second["files"].([]any); len(files) != 3 {
		t.Fatalf("content update dropped attachments: %+v", files)
	}

	// Stale expectedRevision must conflict without changing current state.
	staleResponse, stale := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 2, "expectedRevision": 2,
		"markdown": "# MCP authored skill\n\nStale overwrite.\n",
	})
	if staleResponse.StatusCode != http.StatusOK || !stale.Result.IsError || !strings.Contains(stale.Result.StructuredContent["error"].(map[string]any)["message"].(string), "conflict") {
		t.Fatalf("stale update = HTTP %d %+v", staleResponse.StatusCode, stale)
	}
	_, current := mcpToolCall(t, baseURL, bearer, "get_skill", map[string]any{"id": id})
	currentSkill := mcpStructured(t, current)
	if currentSkill["version"].(float64) != 2 || currentSkill["revision"].(float64) != 3 || !strings.Contains(currentSkill["markdown"].(string), "Second version.") {
		t.Fatalf("stale update changed current Skill: %+v", currentSkill)
	}
}

func TestMcpVersionsCompareRestoreAndAttachments(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)

	_, created := mcpToolCall(t, baseURL, bearer, "create_skill", map[string]any{
		"name": "Versioned by MCP", "summary": "Tracks versions", "category": "其他",
		"markdown":    "# Root\n\nOriginal body.\n",
		"attachments": []map[string]any{{"path": "notes.txt", "text": "original note"}},
	})
	id := mcpStructured(t, created)["id"].(string)
	_, updated := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 1, "expectedRevision": 1,
		"markdown":    "# Root\n\nChanged body.\n",
		"attachments": []map[string]any{{"path": "notes.txt", "text": "changed note"}, {"path": "reference.yaml", "text": "key: value\n"}},
	})
	afterUpdate := mcpStructured(t, updated)
	if afterUpdate["version"].(float64) != 2 {
		t.Fatalf("update did not create v2: %+v", afterUpdate)
	}

	_, versionsEnvelope := mcpToolCall(t, baseURL, bearer, "list_skill_versions", map[string]any{"id": id})
	versionsList := mcpStructured(t, versionsEnvelope)
	versions := versionsList["versions"].([]any)
	if len(versions) != 2 || versions[0].(map[string]any)["version"].(float64) != 2 || versions[1].(map[string]any)["version"].(float64) != 1 {
		t.Fatalf("list_skill_versions = %+v", versionsList)
	}

	_, v1Envelope := mcpToolCall(t, baseURL, bearer, "get_skill_version", map[string]any{"id": id, "version": 1})
	v1 := mcpStructured(t, v1Envelope)
	if v1["markdown"] != "# Root\n\nOriginal body.\n" {
		t.Fatalf("get_skill_version v1 markdown = %q", v1["markdown"])
	}
	v1Files := v1["files"].([]any)
	if len(v1Files) != 2 {
		t.Fatalf("v1 files = %+v", v1Files)
	}
	if v1Files[1].(map[string]any)["text"] != "original note" {
		t.Fatalf("v1 attachment content = %+v", v1Files)
	}

	_, compareEnvelope := mcpToolCall(t, baseURL, bearer, "compare_skill_versions", map[string]any{"id": id, "from": 1, "to": 2})
	compare := mcpStructured(t, compareEnvelope)
	diff, _ := compare["diff"].(string)
	if !strings.Contains(diff, "-Original body.") || !strings.Contains(diff, "+Changed body.") {
		t.Fatalf("compare_skill_versions diff = %q", diff)
	}

	// Restoring v1 must restore both markdown and the complete attachment set as v3.
	_, restoreEnvelope := mcpToolCall(t, baseURL, bearer, "restore_skill_version", map[string]any{
		"id": id, "sourceVersion": 1, "expectedVersion": 2, "expectedRevision": 2,
	})
	restored := mcpStructured(t, restoreEnvelope)
	if restored["version"].(float64) != 3 || restored["revision"].(float64) != 3 || restored["markdown"] != "# Root\n\nOriginal body.\n" {
		t.Fatalf("restore_skill_version = %+v", restored)
	}
	restoredFiles := restored["files"].([]any)
	if len(restoredFiles) != 2 || restoredFiles[1].(map[string]any)["text"] != "original note" {
		t.Fatalf("restore did not restore complete attachment set: %+v", restoredFiles)
	}

	// An invalid/unsafe attachment path must be rejected without changing the Skill.
	badResponse, bad := mcpToolCall(t, baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 3, "expectedRevision": 3,
		"attachments": []map[string]any{{"path": "../escape.txt", "text": "nope"}},
	})
	if badResponse.StatusCode != http.StatusOK || !bad.Result.IsError {
		t.Fatalf("unsafe attachment path = HTTP %d %+v", badResponse.StatusCode, bad)
	}
	_, afterBad := mcpToolCall(t, baseURL, bearer, "get_skill", map[string]any{"id": id})
	if got := mcpStructured(t, afterBad); got["version"].(float64) != 3 || got["revision"].(float64) != 3 {
		t.Fatalf("unsafe attachment update changed Skill: %+v", got)
	}
}

func TestMcpOrganizesTagsCategoriesArchivesAndRevokedKeyFails(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	admin := httpClient(t)
	login := postLogin(t, admin, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	key := createMcpKey(t, admin, baseURL, csrf, "Revocable workflow agent")
	bearer := key.Key

	_, created := mcpToolCall(t, baseURL, bearer, "create_skill", map[string]any{
		"name": "Organized via MCP", "summary": "Moves and archives", "category": "其他", "markdown": "# Organize\n",
	})
	skill := mcpStructured(t, created)
	id := skill["id"].(string)

	_, category := mcpToolCall(t, baseURL, bearer, "create_category", map[string]any{"name": "Agent 工作流"})
	if got := mcpStructured(t, category); got["name"] != "Agent 工作流" || got["active"] != true {
		t.Fatalf("create_category = %+v", got)
	}
	_, moved := mcpToolCall(t, baseURL, bearer, "move_skill_category", map[string]any{"id": id, "category": "Agent 工作流", "expectedRevision": 1})
	if got := mcpStructured(t, moved); got["category"] != "Agent 工作流" || int(got["revision"].(float64)) != 2 {
		t.Fatalf("move_skill_category = %+v", got)
	}
	_, tagsResult := mcpToolCall(t, baseURL, bearer, "assign_skill_tags", map[string]any{"id": id, "tags": []string{"alpha", "beta"}, "expectedRevision": 2})
	if got := mcpStructured(t, tagsResult); len(got["tags"].([]any)) != 2 || int(got["revision"].(float64)) != 3 {
		t.Fatalf("assign_skill_tags = %+v", got)
	}
	_, tagCreated := mcpToolCall(t, baseURL, bearer, "create_tag", map[string]any{"name": "gamma"})
	if got := mcpStructured(t, tagCreated); got["name"] != "gamma" {
		t.Fatalf("create_tag = %+v", got)
	}
	_, stoppedTag := mcpToolCall(t, baseURL, bearer, "stop_tag", map[string]any{"name": "gamma"})
	if got := mcpStructured(t, stoppedTag); got["active"] != false {
		t.Fatalf("stop_tag = %+v", got)
	}

	var response mcpEnvelope
	args, _ := json.Marshal(map[string]any{"id": id, "expectedRevision": 3})
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": map[string]any{"name": "archive_skill", "arguments": json.RawMessage(args)}})
	raw := mcpPost(t, baseURL, bearer, string(body))
	rawBody, _ := io.ReadAll(raw.Body)
	_ = raw.Body.Close()
	_ = json.Unmarshal(rawBody, &response)
	if len(rawBody) == 0 || !bytes.Contains(rawBody, []byte(`"structuredContent"`)) {
		t.Fatalf("archive_skill raw response = %s", rawBody)
	}
	_, archives := mcpToolCall(t, baseURL, bearer, "list_skills", map[string]any{"archived": true})
	if items := mcpStructured(t, archives)["skills"].([]any); len(items) != 1 || items[0].(map[string]any)["archived"] != true {
		t.Fatalf("archived list = %+v", items)
	}
	_, restored := mcpToolCall(t, baseURL, bearer, "unarchive_skill", map[string]any{"id": id, "expectedRevision": 4})
	if got := mcpStructured(t, restored); got["archived"] != false {
		t.Fatalf("unarchive_skill = %+v", got)
	}

	// Revoking the key must take effect immediately for a subsequent call.
	revoked := appRequest(t, admin, http.MethodPost, baseURL+"/api/app/mcp/keys/"+key.ID+"/revoke", csrf, "")
	if revoked.Response.StatusCode != http.StatusOK {
		t.Fatalf("revoke MCP key status = %d body=%s", revoked.Response.StatusCode, revoked.Body)
	}
	afterRevoke := mcpPost(t, baseURL, bearer, mcpInitialize)
	bodyAfterRevoke, _ := io.ReadAll(afterRevoke.Body)
	_ = afterRevoke.Body.Close()
	if afterRevoke.StatusCode != http.StatusUnauthorized {
		t.Fatalf("MCP call with revoked key status = %d body=%s", afterRevoke.StatusCode, bodyAfterRevoke)
	}
}
