package tests

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedImportUIHasStyledGitHubAndDirectoryFields(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	_ = login.Body.Close()

	shell, err := client.Get(baseURL + "/app")
	if err != nil {
		t.Fatalf("GET /app: %v", err)
	}
	shellBody, _ := io.ReadAll(shell.Body)
	_ = shell.Body.Close()
	if shell.StatusCode != http.StatusOK {
		t.Fatalf("GET /app status = %d", shell.StatusCode)
	}
	match := regexp.MustCompile(`/app/assets/index-[A-Za-z0-9_-]+\.js`).Find(shellBody)
	if len(match) == 0 {
		t.Fatalf("embedded app has no JS bundle: %s", shellBody)
	}
	bundle, err := client.Get(baseURL + string(match))
	if err != nil {
		t.Fatalf("GET JS bundle: %v", err)
	}
	bundleBody, _ := io.ReadAll(bundle.Body)
	_ = bundle.Body.Close()
	if bundle.StatusCode != http.StatusOK || len(bundleBody) == 0 {
		t.Fatalf("embedded JS bundle status = %d, bytes = %d", bundle.StatusCode, len(bundleBody))
	}
	compiled := string(bundleBody)
	for _, expected := range []string{
		`id:"github-import-url"`,
		`id:"local-import-directory"`,
		`import-source-form`,
		`source-field`,
		`source-input`,
		`source-help`,
	} {
		if !strings.Contains(compiled, expected) {
			t.Fatalf("embedded import UI is missing %q", expected)
		}
	}
	cssMatch := regexp.MustCompile(`/app/assets/index-[A-Za-z0-9_-]+\.css`).Find(shellBody)
	if len(cssMatch) == 0 {
		t.Fatalf("embedded app has no CSS bundle: %s", shellBody)
	}
	styles, err := client.Get(baseURL + string(cssMatch))
	if err != nil {
		t.Fatalf("GET CSS bundle: %v", err)
	}
	styleBytes, _ := io.ReadAll(styles.Body)
	_ = styles.Body.Close()
	if styles.StatusCode != http.StatusOK {
		t.Fatalf("embedded CSS bundle status = %d", styles.StatusCode)
	}
	for _, expected := range []string{".source-input input", ".source-help", ".source-input-hint"} {
		if !strings.Contains(string(styleBytes), expected) {
			t.Fatalf("embedded import stylesheet is missing %q", expected)
		}
	}
}

func TestAppImportScanReturnsFileNamesForUI(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, err := io.ReadAll(login.Body)
	_ = login.Body.Close()
	if err != nil {
		t.Fatalf("read login response: %v", err)
	}
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", login.StatusCode)
	}
	csrf := appCSRFToken(t, loginBody)

	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	entry, err := zw.Create("demo/SKILL.md")
	if err != nil {
		t.Fatalf("create zip member: %v", err)
	}
	_, _ = entry.Write([]byte("# Demo\n\nText\n"))
	entry, err = zw.Create("demo/note.txt")
	if err != nil {
		t.Fatalf("create zip member: %v", err)
	}
	_, _ = entry.Write([]byte("reference"))
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	var body bytes.Buffer
	multipartWriter := multipart.NewWriter(&body)
	part, err := multipartWriter.CreateFormFile("archive", "skills.zip")
	if err != nil {
		t.Fatalf("create upload part: %v", err)
	}
	_, _ = part.Write(archive.Bytes())
	_ = multipartWriter.Close()
	request, err := http.NewRequest(http.MethodPost, baseURL+"/api/app/import/scan", &body)
	if err != nil {
		t.Fatalf("create scan request: %v", err)
	}
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("scan upload: %v", err)
	}
	data, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("scan status = %d: %s", response.StatusCode, data)
	}
	var result struct {
		Candidates []struct {
			Root  string   `json:"root"`
			Files []string `json:"files"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode scan response: %v: %s", err, data)
	}
	if len(result.Candidates) != 1 || result.Candidates[0].Root != "demo" {
		t.Fatalf("candidates = %+v", result.Candidates)
	}
	if got := result.Candidates[0].Files; len(got) != 2 || got[0] != "SKILL.md" || got[1] != "note.txt" {
		t.Fatalf("candidate files = %#v, want filenames", got)
	}

	// The browser sends scanId, candidate, name, summary, category and mode as multipart fields.
	form := url.Values{
		"scan":      {mustJSONStringField(t, data, "scanId")},
		"candidate": {"demo"},
		"name":      {"Imported UI Skill"},
		"summary":   {"Through the React import flow"},
		"category":  {"其他"},
		"mode":      {"new"},
	}
	encoded := form.Encode()
	importRequest, err := http.NewRequest(http.MethodPost, baseURL+"/api/app/import", strings.NewReader(encoded))
	if err != nil {
		t.Fatalf("create import request: %v", err)
	}
	importRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	importRequest.Header.Set("X-CSRF-Token", csrf)
	importResponse, err := client.Do(importRequest)
	if err != nil {
		t.Fatalf("import selected: %v", err)
	}
	importBody, _ := io.ReadAll(importResponse.Body)
	_ = importResponse.Body.Close()
	if importResponse.StatusCode != http.StatusCreated {
		t.Fatalf("import status = %d: %s", importResponse.StatusCode, importBody)
	}
}

func mustJSONStringField(t *testing.T, data []byte, field string) string {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("decode JSON field %s: %v", field, err)
	}
	var value string
	if err := json.Unmarshal(object[field], &value); err != nil {
		t.Fatalf("decode JSON field %s: %v", field, err)
	}
	return value
}
