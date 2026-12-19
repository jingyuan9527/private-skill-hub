package tests

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func appCSRFToken(t *testing.T, body []byte) string {
	t.Helper()
	match := regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)"`).FindSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("CSRF token not found in response: %s", body)
	}
	return string(match[1])
}

func TestEmbeddedReactAppIsServedAfterLogin(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	_ = login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", login.StatusCode)
	}
	response, err := client.Get(baseURL + "/app")
	if err != nil {
		t.Fatalf("GET /app: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /app status = %d: %s", response.StatusCode, body)
	}
	text := string(body)
	if !strings.Contains(text, `<div id="root"></div>`) || !strings.Contains(text, `name="csrf-token"`) {
		t.Fatalf("/app did not serve the embedded React shell with CSRF metadata: %s", text)
	}
	if strings.Contains(text, "SKILL_HUB_APP_INDEX") {
		t.Fatalf("/app returned an unresolved index placeholder")
	}
	asset, err := client.Get(baseURL + "/app/assets/")
	if err != nil {
		t.Fatalf("GET app asset route: %v", err)
	}
	_ = asset.Body.Close()
	if asset.StatusCode != http.StatusOK {
		t.Fatalf("app static asset route status = %d", asset.StatusCode)
	}
}

func TestEmbeddedReactAppCSPAllowsOnlySameOriginAssets(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	_ = login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", login.StatusCode)
	}
	response, err := client.Get(baseURL + "/app")
	if err != nil {
		t.Fatalf("GET /app: %v", err)
	}
	defer response.Body.Close()
	policy := response.Header.Get("Content-Security-Policy")
	for _, required := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(policy, required) {
			t.Fatalf("React app CSP lacks %q: %s", required, policy)
		}
	}
	if strings.Contains(policy, "script-src 'unsafe-inline'") || strings.Contains(policy, "script-src 'unsafe-eval'") {
		t.Fatalf("React app CSP permits unsafe script execution: %s", policy)
	}
}

func TestAppJSONAPIUsesAuthenticatedSessionAndCSRF(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)

	unauth, err := http.Get(baseURL + "/api/app/skills")
	if err != nil {
		t.Fatalf("unauthenticated API request: %v", err)
	}
	_ = unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated API status = %d, want 401", unauth.StatusCode)
	}

	create, err := client.Post(baseURL+"/api/app/skills", "application/json", strings.NewReader(`{"name":"UI skill","summary":"Created through API","category":"其他","markdown":"# UI skill\n\nHello"}`))
	if err != nil {
		t.Fatalf("create API request: %v", err)
	}
	_ = create.Body.Close()
	if create.StatusCode != http.StatusForbidden {
		t.Fatalf("create without CSRF status = %d, want 403", create.StatusCode)
	}

	request, err := http.NewRequest("POST", baseURL+"/api/app/skills", strings.NewReader(`{"name":"UI skill","summary":"Created through API","category":"其他","markdown":"# UI skill\n\nHello"}`))
	if err != nil {
		t.Fatalf("build create request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", csrf)
	created, err := client.Do(request)
	if err != nil {
		t.Fatalf("create with CSRF: %v", err)
	}
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create with CSRF status = %d, want 201", created.StatusCode)
	}
	var createdResponse struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createdBody, &createdResponse); err != nil || createdResponse.ID == "" {
		t.Fatalf("created response did not contain an ID: %s", createdBody)
	}
	list := appRequest(t, client, http.MethodGet, baseURL+"/api/app/skills", "", "")
	if list.Response.StatusCode != http.StatusOK || !strings.Contains(list.Body, "UI skill") {
		t.Fatalf("list API did not return created Skill: status=%d body=%s", list.Response.StatusCode, list.Body)
	}
}

func TestAppAPIProvidesSafeSkillDetailAndSearch(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)
	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := appCSRFToken(t, loginBody)
	created := appRequest(t, client, http.MethodPost, baseURL+"/api/app/skills", csrf, `{"name":"Safe UI","summary":"safe preview","category":"其他","markdown":"# Safe\n\n<script>bad()</script>\n\n![remote](https://evil.invalid/x.png)"}`)
	if created.Response.StatusCode != http.StatusCreated {
		t.Fatalf("create safe UI skill status = %d body=%s", created.Response.StatusCode, created.Body)
	}
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(created.Body), &payload); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	detail := appRequest(t, client, http.MethodGet, baseURL+"/api/app/skills/"+payload.ID, "", "")
	if detail.Response.StatusCode != http.StatusOK {
		t.Fatalf("detail API status = %d", detail.Response.StatusCode)
	}
	for _, expected := range []string{"Safe UI", "safe preview", "其他", `\u003cscript\u003ebad()\u003c/script\u003e`} {
		if !strings.Contains(detail.Body, expected) {
			t.Fatalf("detail API missing %q: %s", expected, detail.Body)
		}
	}
	search := appRequest(t, client, http.MethodGet, baseURL+"/api/app/skills?q=safe", "", "")
	if search.Response.StatusCode != http.StatusOK || !strings.Contains(search.Body, "Safe UI") {
		t.Fatalf("search API status=%d body=%s", search.Response.StatusCode, search.Body)
	}
}

type appResponse struct {
	Response *http.Response
	Body     string
}

func appRequest(t *testing.T, client *http.Client, method, target, csrf, body string) appResponse {
	t.Helper()
	request, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	data, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	return appResponse{response, string(data)}
}
