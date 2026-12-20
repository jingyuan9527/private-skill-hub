package tests

import (
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestMcpRequestBodyLimitFollowsConfiguredImportLimits(t *testing.T) {
	// Configured limits: 2 MiB per file, 3 MiB total. The derived MCP body cap
	// is 1.5 * max(MaxFileBytes, MaxTotalBytes) + 2 MiB = 6.5 MiB, so a
	// near-limit attachment (base64 expands it to ~2.8 MiB of JSON) must fit,
	// and a body beyond 6.5 MiB must be rejected with 413.
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_IMPORT_MAX_FILE_BYTES=2097152",
		"SKILLS_IMPORT_MAX_TOTAL_BYTES=3145728",
	})
	_, bearer := newMcpTestKey(t, app.baseURL)

	const maxFile = 2097152
	nearLimit := make([]byte, maxFile-1024)
	for i := range nearLimit {
		nearLimit[i] = byte(i % 251)
	}
	response, created := mcpToolCall(t, app.baseURL, bearer, "create_skill", map[string]any{
		"name":        "Large attachment Skill",
		"summary":     "Near the configured per-file import limit",
		"category":    "其他",
		"markdown":    "# Large attachment Skill\n",
		"attachments": []map[string]any{{"path": "assets/big.bin", "dataBase64": base64.StdEncoding.EncodeToString(nearLimit)}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("create_skill with near-limit attachment status = %d, want 200", response.StatusCode)
	}
	skill := mcpStructured(t, created)
	id := skill["id"].(string)
	var found bool
	for _, raw := range skill["files"].([]any) {
		file := raw.(map[string]any)
		if file["path"] == "assets/big.bin" {
			found = true
			if int(file["size"].(float64)) != len(nearLimit) || file["encoding"] != "base64" {
				t.Fatalf("near-limit attachment inventory = %+v", file)
			}
		}
	}
	if !found {
		t.Fatalf("near-limit attachment missing from files inventory: %+v", skill["files"])
	}

	// One file over the configured per-file limit is still below the derived
	// body cap: it must reach attachment validation and return a tool error,
	// not an HTTP 413.
	tooBig := make([]byte, maxFile+1024)
	response, rejected := mcpToolCall(t, app.baseURL, bearer, "update_skill", map[string]any{
		"id": id, "expectedVersion": 1, "expectedRevision": 1,
		"attachments": []map[string]any{{"path": "assets/too-big.bin", "dataBase64": base64.StdEncoding.EncodeToString(tooBig)}},
	})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("over-limit attachment HTTP status = %d, want 200 tool error", response.StatusCode)
	}
	if !rejected.Result.IsError {
		t.Fatalf("over-limit attachment was accepted: %+v", rejected.Result)
	}
	message, _ := rejected.Result.StructuredContent["error"].(map[string]any)["message"].(string)
	if !strings.Contains(message, "exceeds") {
		t.Fatalf("over-limit attachment error message = %q", message)
	}

	// A body beyond the derived 6.5 MiB request cap is rejected at the HTTP
	// boundary before JSON-RPC dispatch.
	padding := strings.Repeat("a", 7<<20)
	oversizedBody := `{"jsonrpc":"2.0","id":9,"method":"ping","params":{"padding":"` + padding + `"}}`
	oversized := mcpPost(t, app.baseURL, bearer, oversizedBody)
	raw, _ := io.ReadAll(oversized.Body)
	_ = oversized.Body.Close()
	if oversized.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized /mcp body status = %d, want 413; body=%s", oversized.StatusCode, truncateForLog(raw))
	}
}

func truncateForLog(data []byte) string {
	if len(data) > 300 {
		return string(data[:300]) + "…"
	}
	return string(data)
}
