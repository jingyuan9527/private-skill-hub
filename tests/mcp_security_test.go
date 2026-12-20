package tests

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMcpKeyIsNotPersistedInPlaintextOrIncludedInBackups(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	key := createMcpKey(t, client, app.baseURL, csrf, "Secret storage check")

	// Persisted SQLite/companion files must not contain the plaintext secret.
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("read data dir: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dataDir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		if bytes.Contains(content, []byte(key.Key)) {
			t.Fatalf("persisted file %s contains plaintext MCP key", entry.Name())
		}
	}

	// Exported backup archive must not contain the key plaintext or hash.
	export := appRequest(t, client, http.MethodPost, app.baseURL+"/api/app/backup/export", csrf, `{}`)
	if export.Response.StatusCode != http.StatusOK {
		t.Fatalf("backup export status = %d body=%s", export.Response.StatusCode, export.Body)
	}
	var exported struct {
		Archive string `json:"archive"`
	}
	if err := json.Unmarshal([]byte(export.Body), &exported); err != nil {
		t.Fatalf("decode backup export: %v", err)
	}
	rawArchive, err := base64.StdEncoding.DecodeString(exported.Archive)
	if err != nil {
		t.Fatalf("decode archive: %v", err)
	}
	reader, err := zip.NewReader(bytes.NewReader(rawArchive), int64(len(rawArchive)))
	if err != nil {
		t.Fatalf("open backup zip: %v", err)
	}
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatalf("open backup member %s: %v", file.Name, err)
		}
		content, _ := io.ReadAll(rc)
		_ = rc.Close()
		if bytes.Contains(content, []byte(key.Key)) || bytes.Contains(content, []byte("mcp_keys")) || bytes.Contains(content, []byte(key.ID)) {
			t.Fatalf("backup member %s leaks MCP key material", file.Name)
		}
	}

	// Restart must preserve key availability until revoked, and revoke state after.
	app.stop()
	restarted := launchApplication(t, testAccessPassword, dataDir)
	alive := mcpPost(t, restarted.baseURL, key.Key, mcpInitialize)
	aliveBody, _ := io.ReadAll(alive.Body)
	_ = alive.Body.Close()
	if alive.StatusCode != http.StatusOK {
		t.Fatalf("MCP key did not survive restart: status=%d body=%s", alive.StatusCode, aliveBody)
	}
}

func TestMcpRevokedKeyRemainsRevokedAfterRestart(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	key := createMcpKey(t, client, app.baseURL, csrf, "Restart revoke check")
	if revoked := appRequest(t, client, http.MethodPost, app.baseURL+"/api/app/mcp/keys/"+key.ID+"/revoke", csrf, ""); revoked.Response.StatusCode != http.StatusOK {
		t.Fatalf("revoke status = %d body=%s", revoked.Response.StatusCode, revoked.Body)
	}
	app.stop()
	restarted := launchApplication(t, testAccessPassword, dataDir)
	response := mcpPost(t, restarted.baseURL, key.Key, mcpInitialize)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked MCP key accepted after restart: status=%d body=%s", response.StatusCode, body)
	}
}

func TestMcpProductionRequiresTrustedHttpsProxy(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
		"SKILLS_TRUSTED_PROXIES=127.0.0.1",
		"SKILLS_LOCAL_HTTP=",
	})
	// A request forwarded without https must be rejected before auth.
	plain, err := http.NewRequest(http.MethodPost, app.baseURL+"/mcp", strings.NewReader(mcpInitialize))
	if err != nil {
		t.Fatalf("create MCP production request: %v", err)
	}
	plain.Header.Set("X-Forwarded-Proto", "http")
	response, err := http.DefaultClient.Do(plain)
	if err != nil {
		t.Fatalf("POST /mcp over forwarded http: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("MCP over forwarded http status = %d, want 403; body=%s", response.StatusCode, body)
	}
	// A request with a valid https forwarded prefix must reach bearer
	// authentication and still reject an unauthenticated caller.
	https, err := http.NewRequest(http.MethodPost, app.baseURL+"/mcp", strings.NewReader(mcpInitialize))
	if err != nil {
		t.Fatalf("create MCP https request: %v", err)
	}
	https.Header.Set("X-Forwarded-Proto", "https")
	response, err = http.DefaultClient.Do(https)
	if err != nil {
		t.Fatalf("POST /mcp over forwarded https: %v", err)
	}
	body, _ = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated MCP over trusted https status = %d, want 401; body=%s", response.StatusCode, body)
	}
}

func TestMcpProtocolErrorsAndNotificationsAreDistinguished(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	_, bearer := newMcpTestKey(t, baseURL)

	notify := mcpPost(t, baseURL, bearer, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)
	notifyBody, _ := io.ReadAll(notify.Body)
	_ = notify.Body.Close()
	if notify.StatusCode != http.StatusAccepted || len(strings.TrimSpace(string(notifyBody))) != 0 {
		t.Fatalf("notification response = status %d body=%q", notify.StatusCode, notifyBody)
	}

	ping := mcpPost(t, baseURL, bearer, `{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	pingBody, _ := io.ReadAll(ping.Body)
	_ = ping.Body.Close()
	if ping.StatusCode != http.StatusOK || !strings.Contains(string(pingBody), `"result":{}`) {
		t.Fatalf("ping = status %d body=%s", ping.StatusCode, pingBody)
	}

	for _, invalid := range []string{`not-json`, `{"jsonrpc":"1.0","id":1,"method":"ping"}`} {
		response := mcpPost(t, baseURL, bearer, invalid)
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		var envelope mcpRPC
		_ = json.Unmarshal(body, &envelope)
		if envelope.Error == nil || (envelope.Error.Code != -32700 && envelope.Error.Code != -32600) {
			t.Fatalf("invalid MCP request %q => status %d body=%s", invalid, response.StatusCode, body)
		}
	}

	unknown := mcpPost(t, baseURL, bearer, `{"jsonrpc":"2.0","id":4,"method":"resources/list"}`)
	unknownBody, _ := io.ReadAll(unknown.Body)
	_ = unknown.Body.Close()
	var unknownEnvelope mcpRPC
	_ = json.Unmarshal(unknownBody, &unknownEnvelope)
	if unknownEnvelope.Error == nil || unknownEnvelope.Error.Code != -32601 {
		t.Fatalf("unknown method response = %s", unknownBody)
	}

	response, unknownTool := mcpToolCall(t, baseURL, bearer, "not_a_real_tool", map[string]any{})
	if response.StatusCode != http.StatusNotFound || unknownTool.Error == nil || unknownTool.Error.Code != -32602 {
		t.Fatalf("unknown tool response = HTTP %d %+v", response.StatusCode, unknownTool)
	}
}

type mcpRPC struct {
	JSONRPC string `json:"jsonrpc"`
	Result  any    `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}
