package tests

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestCreateFirstSkillAndReadItFromList(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, err := io.ReadAll(login.Body)
	_ = login.Body.Close()
	if err != nil {
		t.Fatalf("read login: %v", err)
	}
	csrf := extractCSRFToken(t, loginBody)

	form, err := client.Get(app.baseURL + "/skills/new")
	if err != nil {
		t.Fatalf("GET /skills/new: %v", err)
	}
	_ = form.Body.Close()
	if form.StatusCode != http.StatusOK {
		t.Fatalf("GET /skills/new status = %d, want 200", form.StatusCode)
	}

	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Review helper",
		"summary":     "Checks changes for mistakes",
		"category":    "开发与工程",
		"description": "# Review helper\n\nUse **care**.\n\n```sh\nprintf '%s\\n' ok\n```",
	})
	if created.StatusCode != http.StatusSeeOther {
		body, _ := io.ReadAll(created.Body)
		t.Fatalf("POST /skills status = %d, want 303; body: %s", created.StatusCode, body)
	}
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if !strings.HasPrefix(location, "/skills/") {
		t.Fatalf("POST /skills Location = %q, want skill detail", location)
	}

	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	listBody, err := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if err != nil {
		t.Fatalf("read list: %v", err)
	}
	if list.StatusCode != http.StatusOK || !strings.Contains(string(listBody), "Review helper") {
		t.Fatalf("GET / did not list created skill: status=%d body=%s", list.StatusCode, listBody)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET %s: %v", location, err)
	}
	detailBody, err := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if err != nil {
		t.Fatalf("read detail: %v", err)
	}
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200; body: %s", location, detail.StatusCode, detailBody)
	}
	for _, expected := range []string{"Review helper", "Checks changes for mistakes", "开发与工程", "v1", "网页创建"} {
		if !strings.Contains(string(detailBody), expected) {
			t.Fatalf("detail does not contain %q: %s", expected, detailBody)
		}
	}
	if strings.Contains(string(detailBody), "<strong>care</strong>") == false {
		t.Fatalf("detail did not format Markdown emphasis: %s", detailBody)
	}
	if strings.Contains(string(detailBody), "<pre>") == false {
		t.Fatalf("detail did not render code block: %s", detailBody)
	}
}

var skillPathPattern = regexp.MustCompile(`/skills/[a-f0-9]+`)

func createSkill(t *testing.T, client *http.Client, baseURL, csrf string, fields map[string]string) *http.Response {
	t.Helper()
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	form.Set("_csrf", csrf)
	request, err := http.NewRequest(http.MethodPost, baseURL+"/skills", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create skill request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST /skills: %v", err)
	}
	return response
}

func readZip(t *testing.T, response *http.Response) map[string][]byte {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read ZIP response: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("decode ZIP response: %v", err)
	}
	entries := make(map[string][]byte, len(archive.File))
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatalf("open ZIP member %s: %v", file.Name, err)
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Fatalf("read ZIP member %s: %v", file.Name, err)
		}
		entries[file.Name] = data
	}
	return entries
}

func TestDownloadFirstSkillZIP(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "ZIP test",
		"summary":     "Has a complete package",
		"category":    "文档与办公",
		"description": "# ZIP test\n\nComplete body.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	if !skillPathPattern.MatchString(location) {
		t.Fatalf("unexpected created location %q", location)
	}
	response, err := client.Get(app.baseURL + location + "/download")
	if err != nil {
		t.Fatalf("download %s: %v", location, err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		t.Fatalf("download status = %d; body: %s", response.StatusCode, body)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "application/zip") {
		t.Fatalf("download Content-Type = %q, want application/zip", response.Header.Get("Content-Type"))
	}
	entries := readZip(t, response)
	_ = response.Body.Close()
	if len(entries) != 1 {
		t.Fatalf("ZIP entries = %v, want only SKILL.md", entries)
	}
	var skillFile string
	var content []byte
	for name, data := range entries {
		skillFile = name
		content = data
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/SKILL\.md$`).MatchString(skillFile) {
		t.Fatalf("ZIP member = %q, want a canonical top-level Skill directory plus SKILL.md", skillFile)
	}
	if !strings.HasPrefix(skillFile, "skill-"+strings.TrimPrefix(location, "/skills/")+"/") {
		t.Fatalf("ZIP member = %q, want a stable directory based on the Skill identity", skillFile)
	}
	if string(content) != "# ZIP test\n\nComplete body.\n" {
		t.Fatalf("SKILL.md = %q", content)
	}
}

func TestRejectedSkillSaveLeavesNoVisibleRecord(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)

	invalid := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "No category",
		"summary":     "Should not be saved",
		"category":    "",
		"description": "# Missing category",
	})
	_ = invalid.Body.Close()
	if invalid.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /skills without category status = %d, want 400", invalid.StatusCode)
	}

	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(body), "No category") {
		t.Fatalf("rejected skill appeared in list: %s", body)
	}
}

func TestUnsafeMarkdownIsRenderedAsInertText(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)
	markdown := "# Safe\n\n<script>alert('x')</script>\n\n[click](javascript:alert('x'))\n\n<img src=\"https://evil.example/x.png\">\n\n![remote](https://evil.example/image.png)\n"
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Unsafe input",
		"summary":     "Check inert preview",
		"category":    "其他",
		"description": markdown,
	})
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("create skill status = %d, want 303", created.StatusCode)
	}
	detail, err := client.Get(app.baseURL + created.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("detail status = %d", detail.StatusCode)
	}
	text := string(body)
	lower := strings.ToLower(text)
	for _, forbidden := range []string{"<script", "<img", `href="javascript:`, `src="https://evil.example`} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("unsafe preview contains %q: %s", forbidden, text)
		}
	}
	if !strings.Contains(text, "&lt;script&gt;") {
		t.Fatalf("unsafe script was not preserved as inert text: %s", text)
	}
}

func TestSkillSurvivesRestart(t *testing.T) {
	dataDir := t.TempDir() + "/data"
	first := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	login := postLogin(t, client, first.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)
	created := createSkill(t, client, first.baseURL, csrf, map[string]string{
		"name":        "Persistent skill",
		"summary":     "Survives restart",
		"category":    "其他",
		"description": "# Persistent\n\nStill here.\n",
	})
	location := created.Header.Get("Location")
	_ = created.Body.Close()
	first.stop()

	second := launchApplication(t, testAccessPassword, dataDir)
	secondClient := httpClient(t)
	login = postLogin(t, secondClient, second.baseURL, testAccessPassword)
	loginBody, _ = io.ReadAll(login.Body)
	_ = login.Body.Close()
	detail, err := secondClient.Get(second.baseURL + "/skills/" + strings.TrimPrefix(location, "/skills/"))
	if err != nil {
		t.Fatalf("GET persisted detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK || !strings.Contains(string(body), "Persistent skill") {
		t.Fatalf("persisted skill unavailable after restart: status=%d body=%s", detail.StatusCode, body)
	}
}

func TestCompleteLongSkillDescriptionSurvivesSaveAndDownload(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)
	description := "# Long skill\n\n" + strings.Repeat("The complete explanation must be preserved. ", 500)

	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Long skill",
		"summary":     "A complete description",
		"category":    "其他",
		"description": description,
	})
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /skills with a 20 KB description status = %d, want 303", created.StatusCode)
	}
	response, err := client.Get(app.baseURL + created.Header.Get("Location") + "/download")
	if err != nil {
		t.Fatalf("download long skill: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d, want 200", response.StatusCode)
	}
	var downloaded []byte
	for name, content := range readZip(t, response) {
		if strings.HasSuffix(name, "/SKILL.md") {
			downloaded = content
		}
	}
	if string(downloaded) != description {
		t.Fatalf("downloaded description was truncated or changed: got %d bytes, want %d", len(downloaded), len(description))
	}
}

func TestSkillPagesAndDownloadRequireLogin(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	for _, path := range []string{"/skills/new", "/skills/not-a-skill"} {
		response, err := client.Get(app.baseURL + path)
		if err != nil {
			t.Fatalf("GET %s without login: %v", path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/login" {
			t.Fatalf("unauthenticated GET %s status = %d, Location = %q; want 303 to /login", path, response.StatusCode, response.Header.Get("Location"))
		}
	}
	response, err := http.Get(app.baseURL + "/skills/not-a-skill/download")
	if err != nil {
		t.Fatalf("GET download without login: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated download status = %d, want 401", response.StatusCode)
	}
}

func TestUnknownSkillReturnsNotFound(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	_ = login.Body.Close()
	for _, path := range []string{"/skills/does-not-exist", "/skills/does-not-exist/download"} {
		response, err := client.Get(app.baseURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", path, response.StatusCode)
		}
	}
}
