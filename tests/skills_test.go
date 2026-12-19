package tests

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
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
	request.Header.Set("X-CSRF-Token", csrf)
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

func TestLogoutFormKeepsStrictBodyLimit(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, err := io.ReadAll(login.Body)
	_ = login.Body.Close()
	if err != nil {
		t.Fatalf("read login: %v", err)
	}
	csrf := extractCSRFToken(t, loginBody)

	form := url.Values{"_csrf": {csrf}, "padding": {strings.Repeat("x", 20<<10)}}
	request, err := http.NewRequest(http.MethodPost, app.baseURL+"/logout", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create oversized logout form: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("oversized POST /logout: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /logout status = %d, want 413", response.StatusCode)
	}
	stillAuthenticated, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET / after rejected logout: %v", err)
	}
	_ = stillAuthenticated.Body.Close()
	if stillAuthenticated.StatusCode != http.StatusOK {
		t.Fatalf("oversized logout changed the session: status = %d, want 200", stillAuthenticated.StatusCode)
	}
}

func TestRepositoryFormKeepsStrictBodyLimit(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, err := io.ReadAll(login.Body)
	_ = login.Body.Close()
	if err != nil {
		t.Fatalf("read login: %v", err)
	}
	csrf := extractCSRFToken(t, loginBody)

	form := url.Values{"_csrf": {csrf}}
	request, err := http.NewRequest(http.MethodPatch, app.baseURL+"/api/repository", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create oversized repository form: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("oversized form PATCH /api/repository: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("repository form without header CSRF status = %d, want 403", response.StatusCode)
	}
	unchanged := readRepository(t, client, app.baseURL)
	if unchanged.DisplayName != "" {
		t.Fatalf("repository changed through form request: %q", unchanged.DisplayName)
	}

	oversized := url.Values{"_csrf": {csrf}, "padding": {strings.Repeat("x", 20<<10)}}
	request, err = http.NewRequest(http.MethodPatch, app.baseURL+"/api/repository", strings.NewReader(oversized.Encode()))
	if err != nil {
		t.Fatalf("create oversized repository form: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err = client.Do(request)
	if err != nil {
		t.Fatalf("oversized form PATCH /api/repository: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized repository write status = %d, want 413", response.StatusCode)
	}
}

func TestMalformedMarkdownCannotBreakTheArticleStructure(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)
	markdown := "# Heading with **bold**\n\n**unclosed emphasis\n\nstray**markers***\n\n```go\n<p></article><script>bad()</script>\n**still inside the unclosed code fence\n"
	created := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Malformed Markdown",
		"summary":     "Must not alter surrounding HTML",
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
	document := string(body)
	match := regexp.MustCompile(`(?s)<article>(.*)</article>\s*</html>`).FindStringSubmatch(document)
	if len(match) != 2 {
		t.Fatalf("detail has malformed surrounding HTML: %s", document)
	}
	fragment := match[1]
	if strings.Contains(fragment, "</article>") || strings.Contains(fragment, "<script>") {
		t.Fatalf("malformed Markdown altered the surrounding document: %s", document)
	}
	if strings.Contains(fragment, "<strong>unclosed emphasis</strong>") || strings.Contains(fragment, "<strong>still inside the unclosed code fence") {
		t.Fatalf("malformed Markdown was silently repaired into emphasis: %s", document)
	}
	if strings.Contains(fragment, "**still inside the unclosed code fence") == false {
		t.Fatalf("unclosed code fence content did not remain inert: %s", document)
	}
	assertBalancedGeneratedTags(t, fragment)
}

func assertBalancedGeneratedTags(t *testing.T, fragment string) {
	t.Helper()
	tags := regexp.MustCompile(`</?(?:h2|h3|p|strong|pre|code)>`).FindAllString(fragment, -1)
	stack := make([]string, 0, len(tags))
	for _, tag := range tags {
		if !strings.HasPrefix(tag, "</") {
			stack = append(stack, tag)
			continue
		}
		closing := "</" + strings.TrimPrefix(tag, "</")
		expectedOpening := "<" + strings.TrimPrefix(closing, "</")
		if len(stack) == 0 || stack[len(stack)-1] != expectedOpening {
			t.Fatalf("malformed generated HTML: unexpected %s with stack %v in %s", tag, stack, fragment)
		}
		stack = stack[:len(stack)-1]
	}
	if len(stack) != 0 {
		t.Fatalf("malformed generated HTML: unclosed tags %v in %s", stack, fragment)
	}
}

func TestFailedSkillFileInsertRollsBackAllSkillRecords(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	initialized := launchApplication(t, testAccessPassword, dataDir)
	initialized.stop()

	databasePath := filepath.Join(dataDir, "skill-web.db")
	database, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	ctx := context.Background()
	if _, err := database.ExecContext(ctx, `CREATE TRIGGER reject_skill_file_insert
		BEFORE INSERT ON skill_files
		BEGIN
			SELECT RAISE(ABORT, 'forced skill file storage failure');
		END`); err != nil {
		_ = database.Close()
		t.Fatalf("install storage failure: %v", err)
	}
	_ = database.Close()

	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)
	failed := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Rollback skill",
		"summary":     "Storage must roll back",
		"category":    "其他",
		"description": "# Must not remain",
	})
	_ = failed.Body.Close()
	if failed.StatusCode != http.StatusInternalServerError {
		t.Fatalf("POST /skills with failing file storage status = %d, want 500", failed.StatusCode)
	}
	app.stop()

	database, err = sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("reopen test database: %v", err)
	}
	for _, table := range []string{"skills", "skill_versions", "skill_files"} {
		var count int
		if err := database.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil {
			_ = database.Close()
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			_ = database.Close()
			t.Fatalf("%s contains %d rows after failed save; want 0", table, count)
		}
	}
	if _, err := database.ExecContext(ctx, `DROP TRIGGER reject_skill_file_insert`); err != nil {
		_ = database.Close()
		t.Fatalf("remove storage failure: %v", err)
	}
	_ = database.Close()

	retry := launchApplication(t, testAccessPassword, dataDir)
	retryClient := httpClient(t)
	login = postLogin(t, retryClient, retry.baseURL, testAccessPassword)
	_ = login.Body.Close()
	list, err := retryClient.Get(retry.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list after failed save: %v", err)
	}
	listBody, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(listBody), "Rollback skill") {
		t.Fatalf("failed save is visible after restart: %s", listBody)
	}
}

func TestSkillCategoryAndLengthLimitsAreEnforced(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	loginBody, _ := io.ReadAll(login.Body)
	_ = login.Body.Close()
	csrf := extractCSRFToken(t, loginBody)

	invalidInputs := []map[string]string{
		{"name": "Bad category", "summary": "Rejected", "category": "not-a-category", "description": "# No"},
		{"name": strings.Repeat("名", 121), "summary": "Rejected", "category": "其他", "description": "# No"},
		{"name": "Bad summary", "summary": strings.Repeat("简", 501), "category": "其他", "description": "# No"},
		{"name": "Empty description", "summary": "Rejected", "category": "其他", "description": " \n\t "},
	}
	for _, input := range invalidInputs {
		response := createSkill(t, client, app.baseURL, csrf, input)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid skill input (%q/%d summary runes) status = %d, want 400", input["name"], len([]rune(input["summary"])), response.StatusCode)
		}
	}

	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list: %v", err)
	}
	listBody, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	for _, input := range invalidInputs {
		if strings.Contains(string(listBody), input["name"]) {
			t.Fatalf("rejected skill is visible: %q in %s", input["name"], listBody)
		}
	}

	valid := createSkill(t, client, app.baseURL, csrf, map[string]string{
		"name":        strings.Repeat("名", 120),
		"summary":     strings.Repeat("简", 500),
		"category":    "研究、学习与写作",
		"description": "# Boundary accepted",
	})
	_ = valid.Body.Close()
	if valid.StatusCode != http.StatusSeeOther {
		t.Fatalf("limit-boundary skill status = %d, want 303", valid.StatusCode)
	}
}
