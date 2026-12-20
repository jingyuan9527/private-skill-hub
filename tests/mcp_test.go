package tests

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type mcpKeyView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
	LastUsed  string `json:"lastUsedAt"`
	RevokedAt string `json:"revokedAt"`
	Key       string `json:"key,omitempty"`
}

type mcpKeyList struct {
	Keys []mcpKeyView `json:"keys"`
}

func TestAdminCanCreateListAndRevokeMcpKeys(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)

	created := appRequest(t, client, http.MethodPost, baseURL+"/api/app/mcp/keys", csrf, `{"name":"Codex desktop agent"}`)
	if created.Response.StatusCode != http.StatusCreated {
		t.Fatalf("create MCP key status = %d body=%s", created.Response.StatusCode, created.Body)
	}
	var key mcpKeyView
	if err := json.Unmarshal([]byte(created.Body), &key); err != nil {
		t.Fatalf("decode created MCP key: %v body=%s", err, created.Body)
	}
	if !strings.HasPrefix(key.Key, "mcp_") || len(key.Key) < 40 || key.ID == "" || key.Name != "Codex desktop agent" || key.CreatedAt == "" || key.RevokedAt != "" {
		t.Fatalf("created MCP key = %+v", key)
	}

	listed := appRequest(t, client, http.MethodGet, baseURL+"/api/app/mcp/keys", "", "")
	if listed.Response.StatusCode != http.StatusOK {
		t.Fatalf("list MCP keys status = %d body=%s", listed.Response.StatusCode, listed.Body)
	}
	if strings.Contains(listed.Body, key.Key) || strings.Contains(listed.Body, `"key"`) {
		t.Fatalf("list MCP keys re-exposed the plaintext secret: %s", listed.Body)
	}
	var list mcpKeyList
	if err := json.Unmarshal([]byte(listed.Body), &list); err != nil || len(list.Keys) != 1 || list.Keys[0].ID != key.ID || list.Keys[0].Name != key.Name || list.Keys[0].RevokedAt != "" {
		t.Fatalf("listed MCP keys = %+v err=%v body=%s", list, err, listed.Body)
	}

	revoked := appRequest(t, client, http.MethodPost, baseURL+"/api/app/mcp/keys/"+key.ID+"/revoke", csrf, "")
	if revoked.Response.StatusCode != http.StatusOK {
		t.Fatalf("revoke MCP key status = %d body=%s", revoked.Response.StatusCode, revoked.Body)
	}
	listedAfter := appRequest(t, client, http.MethodGet, baseURL+"/api/app/mcp/keys", "", "")
	var after mcpKeyList
	_ = json.Unmarshal([]byte(listedAfter.Body), &after)
	if len(after.Keys) != 1 || after.Keys[0].RevokedAt == "" {
		t.Fatalf("revoked MCP key list = %s", listedAfter.Body)
	}
}

func TestMcpKeyManagementRequiresAdminSessionAndCSRF(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	anonymous := httpClient(t)
	response, err := anonymous.PostForm(baseURL+"/api/app/mcp/keys", nil)
	if err != nil {
		t.Fatalf("anonymous create MCP key: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous MCP key creation status = %d, want 401", response.StatusCode)
	}

	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	missing := appRequest(t, client, http.MethodPost, baseURL+"/api/app/mcp/keys", "", `{"name":"No CSRF"}`)
	if missing.Response.StatusCode != http.StatusForbidden {
		t.Fatalf("MCP key creation without CSRF status = %d, want 403", missing.Response.StatusCode)
	}
	badName := appRequest(t, client, http.MethodPost, baseURL+"/api/app/mcp/keys", csrf, `{"name":""}`)
	if badName.Response.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty MCP key name status = %d, want 400", badName.Response.StatusCode)
	}
}

const mcpInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test-agent","version":"1.0"}}}`

func mcpPost(t *testing.T, baseURL, bearer, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, baseURL+"/mcp", bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("create MCP request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	return response
}

func createMcpKey(t *testing.T, client *http.Client, baseURL, csrf, name string) mcpKeyView {
	t.Helper()
	created := appRequest(t, client, http.MethodPost, baseURL+"/api/app/mcp/keys", csrf, `{"name":`+strconvQuote(name)+`}`)
	if created.Response.StatusCode != http.StatusCreated {
		t.Fatalf("create MCP key status = %d body=%s", created.Response.StatusCode, created.Body)
	}
	var key mcpKeyView
	if err := json.Unmarshal([]byte(created.Body), &key); err != nil {
		t.Fatalf("decode MCP key: %v", err)
	}
	return key
}

func strconvQuote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func TestMcpRequiresAValidBearerKeyAndAllowsInitializeWithOne(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	key := createMcpKey(t, client, baseURL, csrf, "Test Agent")

	for _, bearer := range []string{"", "mcp_not-a-real-key", "Basic abc"} {
		response := mcpPost(t, baseURL, bearer, mcpInitialize)
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("MCP initialize with %q status = %d, want 401; body=%s", bearer, response.StatusCode, body)
		}
	}

	// Browser cookie sessions must not be accepted as MCP authorization.
	cookieOnly := appRequest(t, client, http.MethodPost, baseURL+"/mcp", "", mcpInitialize)
	if cookieOnly.Response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("MCP initialize with cookie only status = %d, want 401", cookieOnly.Response.StatusCode)
	}

	response := mcpPost(t, baseURL, key.Key, mcpInitialize)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("MCP initialize status = %d body=%s", response.StatusCode, body)
	}
	if response.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("stateless MCP unexpectedly issued Mcp-Session-Id")
	}
	var envelope struct {
		JSONRPC string `json:"jsonrpc"`
		ID      any    `json:"id"`
		Result  struct {
			ProtocolVersion string `json:"protocolVersion"`
			Capabilities    struct {
				Tools any `json:"tools"`
			} `json:"capabilities"`
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode MCP initialize response: %v body=%s", err, body)
	}
	if envelope.JSONRPC != "2.0" || envelope.Result.ProtocolVersion != "2025-06-18" || envelope.Result.Capabilities.Tools == nil || envelope.Result.ServerInfo.Name == "" {
		t.Fatalf("MCP initialize response = %s", body)
	}
	if strings.Contains(string(body), "resources") || strings.Contains(string(body), "prompts") || strings.Contains(string(body), "sampling") || strings.Contains(string(body), "logging") {
		t.Fatalf("MCP initialize advertises unimplemented capabilities: %s", body)
	}
}

func TestMcpProtocolVersionFallsBackForOlderSupportedClient(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	key := createMcpKey(t, client, baseURL, csrf, "Older client")

	response := mcpPost(t, baseURL, key.Key, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"old-client","version":"1"}}}`)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("older supported initialize status=%d body=%s", response.StatusCode, body)
	}
}

func TestMcpGetIsNotAllowedAndToolsListIsStable(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	key := createMcpKey(t, client, baseURL, csrf, "Tool client")

	getRequest, _ := http.NewRequest(http.MethodGet, baseURL+"/mcp", nil)
	getRequest.Header.Set("Authorization", "Bearer "+key.Key)
	getResponse, err := http.DefaultClient.Do(getRequest)
	if err != nil {
		t.Fatalf("GET /mcp: %v", err)
	}
	_ = getResponse.Body.Close()
	if getResponse.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp status = %d, want 405", getResponse.StatusCode)
	}

	response := mcpPost(t, baseURL, key.Key, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("tools/list status = %d body=%s", response.StatusCode, body)
	}
	var result struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	wanted := []string{
		"list_skills", "get_skill", "list_skill_versions", "get_skill_version", "compare_skill_versions",
		"create_skill", "update_skill", "restore_skill_version",
		"list_categories", "create_category", "stop_category", "move_skill_category",
		"list_tags", "create_tag", "stop_tag", "assign_skill_tags",
		"archive_skill", "unarchive_skill",
	}
	got := make(map[string]bool, len(result.Result.Tools))
	for _, tool := range result.Result.Tools {
		if tool.Description == "" || len(tool.InputSchema) == 0 {
			t.Fatalf("tool %q lacks description or input schema", tool.Name)
		}
		got[tool.Name] = true
		for _, forbidden := range []string{"delete", "backup", "restore_backup", "revoke_mcp", "create_mcp", "password", "upgrade"} {
			if strings.Contains(tool.Name, forbidden) && !(tool.Name == "restore_skill_version") {
				t.Fatalf("excluded dangerous capability exposed as MCP tool: %s", tool.Name)
			}
		}
	}
	for _, name := range wanted {
		if !got[name] {
			t.Fatalf("tools/list lacks required tool %q: %s", name, body)
		}
	}
	if len(got) != len(wanted) {
		t.Fatalf("tools/list has unexpected extra tools: %s", body)
	}
}
