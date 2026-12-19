package tests

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
)

type githubFixture struct {
	mu          sync.Mutex
	currentHead string
	blobs       map[string][]byte
	failBlob    string
	rateLimited bool
	truncated   bool
	rootSkill   bool
}

func newGitHubFixture(t *testing.T) (*githubFixture, *httptest.Server) {
	t.Helper()
	fixture := &githubFixture{
		currentHead: "1111111111111111111111111111111111111111",
		blobs: map[string][]byte{
			"alpha-skill-md": []byte("# Alpha Helper\n\nFirst paragraph for Alpha.\n"),
			"alpha-script":   []byte("#!/bin/sh\nprintf 'alpha'\n"),
			"alpha-note":     []byte("alpha documentation\n"),
			"beta-skill-md":  []byte("# Beta Helper\n\nSecond paragraph for Beta.\n"),
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if fixture.rateLimited {
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/acme/skills":
			_ = json.NewEncoder(w).Encode(map[string]string{"default_branch": "main"})
		case r.URL.Path == "/repos/acme/skills/commits/main":
			treeSHA := "tree-" + fixture.currentHead
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": fixture.currentHead,
				"commit": map[string]any{
					"tree": map[string]string{"sha": treeSHA},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/repos/acme/skills/git/trees/"):
			wanted := strings.TrimPrefix(r.URL.Path, "/repos/acme/skills/git/trees/")
			head := fixture.currentHead
			wantedTree := "tree-" + head
			oldTree := "tree-1111111111111111111111111111111111111111"
			if wanted != wantedTree && wanted != oldTree {
				http.NotFound(w, r)
				return
			}
			tree := []map[string]string{
				{"path": "skills/alpha/SKILL.md", "type": "blob", "mode": "100644", "sha": "alpha-skill-md"},
				{"path": "skills/alpha/run.sh", "type": "blob", "mode": "100755", "sha": "alpha-script"},
				{"path": "skills/alpha/docs/note.txt", "type": "blob", "mode": "100644", "sha": "alpha-note"},
				{"path": "skills/beta/SKILL.md", "type": "blob", "mode": "100644", "sha": "beta-skill-md"},
				{"path": "unrelated/README.md", "type": "blob", "mode": "100644", "sha": "alpha-note"},
			}
			if fixture.rootSkill {
				tree = []map[string]string{
					{"path": "SKILL.md", "type": "blob", "mode": "100644", "sha": "alpha-skill-md"},
					{"path": "run.sh", "type": "blob", "mode": "100755", "sha": "alpha-script"},
					{"path": "docs/note.txt", "type": "blob", "mode": "100644", "sha": "alpha-note"},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": head, "tree": tree, "truncated": fixture.truncated})
		case strings.HasPrefix(r.URL.Path, "/repos/acme/skills/git/blobs/"):
			sha := strings.TrimPrefix(r.URL.Path, "/repos/acme/skills/git/blobs/")
			if fixture.failBlob == sha {
				http.Error(w, `{"message":"temporary failure"}`, http.StatusInternalServerError)
				return
			}
			content, ok := fixture.blobs[sha]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content":  base64.StdEncoding.EncodeToString(content),
				"encoding": "base64",
				"size":     len(content),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return fixture, server
}

func TestGitHubScanSelectsCandidateAndPinsCommit(t *testing.T) {
	fixture, server := newGitHubFixture(t)
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
	})
	client, csrf := loginClient(t, app)

	response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
		"_csrf":      {csrf},
		"github_url": {"https://github.com/acme/skills/tree/main/skills"},
	})
	if err != nil {
		t.Fatalf("POST GitHub scan: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read GitHub scan response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GitHub scan status = %d, want 200; body: %s", response.StatusCode, body)
	}
	text := string(body)
	for _, expected := range []string{"Alpha Helper", "Beta Helper"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("GitHub scan did not list %q: %s", expected, text)
		}
	}
	scanID := regexpForValue(t, text, `name="scan" value="([^"]+)"`)
	matches := regexp.MustCompile(`name="candidate" value="([^"]+)"`).FindAllStringSubmatch(text, -1)
	foundAlpha := false
	for _, match := range matches {
		if match[1] == "alpha" {
			foundAlpha = true
		}
	}
	if !foundAlpha {
		t.Fatalf("GitHub scan did not offer the alpha candidate: %s", text)
	}

	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list before GitHub confirmation: %v", err)
	}
	listBody, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(listBody), "Alpha Helper") || strings.Contains(string(listBody), "Beta Helper") {
		t.Fatalf("GitHub scan saved a Skill before administrator selection: %s", listBody)
	}

	fixture.mu.Lock()
	fixture.currentHead = "2222222222222222222222222222222222222222"
	fixture.mu.Unlock()

	form := url.Values{
		"_csrf":     {csrf},
		"scan":      {scanID},
		"candidate": {"alpha"},
		"name":      {"Alpha Helper"},
		"category":  {"开发与工程"},
	}
	created, err := client.PostForm(app.baseURL+"/skills/import", form)
	if err != nil {
		t.Fatalf("POST GitHub import: %v", err)
	}
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("GitHub import status = %d, want 303; body: %s", created.StatusCode, createdBody)
	}
	location := created.Header.Get("Location")
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET imported GitHub Skill: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	detailText := string(detailBody)
	for _, expected := range []string{"acme/skills", "skills/alpha", "1111111111111111111111111111111111111111"} {
		if !strings.Contains(detailText, expected) {
			t.Fatalf("imported Skill does not expose provenance %q: %s", expected, detailText)
		}
	}
	if !regexp.MustCompile(`<dt>导入时间</dt><dd>\d{4}-\d\d-\d\dT`).MatchString(detailText) {
		t.Fatalf("imported Skill does not expose an RFC3339 import time: %s", detailText)
	}
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("GitHub Skill detail status = %d, want 200", detail.StatusCode)
	}

	download, err := client.Get(app.baseURL + location + "/download")
	if err != nil {
		t.Fatalf("download imported GitHub Skill: %v", err)
	}
	modes := readZipModes(t, download)
	_ = download.Body.Close()
	executable := false
	for name, mode := range modes {
		if strings.HasSuffix(name, "/run.sh") && mode.Perm()&0o111 != 0 {
			executable = true
		}
		if strings.HasSuffix(name, "/docs/note.txt") {
			_ = mode
		}
	}
	if !executable {
		t.Fatalf("GitHub import did not preserve executable mode: %v", modes)
	}

	second := url.Values{
		"_csrf":     {csrf},
		"scan":      {scanID},
		"candidate": {"beta"},
		"name":      {"Beta Helper"},
		"category":  {"其他"},
	}
	secondResponse, err := client.PostForm(app.baseURL+"/skills/import", second)
	if err != nil {
		t.Fatalf("import second candidate from same GitHub scan: %v", err)
	}
	secondBody, _ := io.ReadAll(secondResponse.Body)
	_ = secondResponse.Body.Close()
	if secondResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("second GitHub candidate status=%d want 303 body=%s", secondResponse.StatusCode, secondBody)
	}
	secondDetail, err := client.Get(app.baseURL + secondResponse.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET second GitHub candidate: %v", err)
	}
	secondDetailBody, _ := io.ReadAll(secondDetail.Body)
	_ = secondDetail.Body.Close()
	if !strings.Contains(string(secondDetailBody), "skills/beta") {
		t.Fatalf("second GitHub candidate lost its source directory: %s", secondDetailBody)
	}
}

func TestGitHubRepositoryRootSkillRecordsRootDirectory(t *testing.T) {
	fixture, server := newGitHubFixture(t)
	fixture.mu.Lock()
	fixture.rootSkill = true
	fixture.mu.Unlock()
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
	})
	client, csrf := loginClient(t, app)
	response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
		"_csrf":      {csrf},
		"github_url": {"https://github.com/acme/skills"},
	})
	if err != nil {
		t.Fatalf("POST repository-root GitHub scan: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("repository-root GitHub scan status=%d body=%s", response.StatusCode, body)
	}
	scanID := regexpForValue(t, string(body), `name="scan" value="([^"]+)"`)
	form := url.Values{"_csrf": {csrf}, "scan": {scanID}, "candidate": {""}, "name": {"Alpha Helper"}, "category": {"其他"}}
	created, err := client.PostForm(app.baseURL+"/skills/import", form)
	if err != nil {
		t.Fatalf("POST repository-root GitHub import: %v", err)
	}
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("repository-root GitHub import status=%d want 303 body=%s", created.StatusCode, createdBody)
	}
	detail, err := client.Get(app.baseURL + created.Header.Get("Location"))
	if err != nil {
		t.Fatalf("GET repository-root GitHub Skill: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	text := string(detailBody)
	if !strings.Contains(text, "<dt>目录</dt><dd>.</dd>") || !strings.Contains(text, "/tree/1111111111111111111111111111111111111111") {
		t.Fatalf("repository-root GitHub source lacks canonical root directory or pinned URL: %s", detailBody)
	}
}

func TestGitHubImportRequiresAuthenticatedAdminAndCSRF(t *testing.T) {
	_, server := newGitHubFixture(t)
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
	})
	unauthenticated, err := http.PostForm(app.baseURL+"/skills/import/scan", url.Values{
		"github_url": {"https://github.com/acme/skills/tree/main/skills"},
	})
	if err != nil {
		t.Fatalf("unauthenticated GitHub scan: %v", err)
	}
	_ = unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GitHub scan status=%d want 401", unauthenticated.StatusCode)
	}
	client, csrf := loginClient(t, app)
	noCSRF, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
		"github_url": {"https://github.com/acme/skills/tree/main/skills"},
	})
	if err != nil {
		t.Fatalf("CSRF-less GitHub scan: %v", err)
	}
	_ = noCSRF.Body.Close()
	if noCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("CSRF-less GitHub scan status=%d want 403", noCSRF.StatusCode)
	}
	if strings.TrimSpace(csrf) == "" {
		t.Fatal("login did not expose a CSRF token")
	}
}

func TestGitHubImportRejectsNonGitHubAndPrivateStyleURLs(t *testing.T) {
	_, server := newGitHubFixture(t)
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
	})
	client, csrf := loginClient(t, app)
	rejected := []string{
		"https://gitlab.com/acme/skills",
		"https://github.com.evil.example/acme/skills",
		"https://user:pass@github.com/acme/skills",
		"https://github.com/acme/skills/blob/main/SKILL.md",
		"http://github.com/acme/skills",
		"http://127.0.0.1/repos/acme/skills",
	}
	for _, raw := range rejected {
		response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
			"_csrf":      {csrf},
			"github_url": {raw},
		})
		if err != nil {
			t.Fatalf("POST rejected GitHub scan %q: %v", raw, err)
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			t.Fatalf("non-public GitHub URL %q was accepted", raw)
		}
	}
	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list: %v", err)
	}
	body, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(body), "Alpha Helper") {
		t.Fatalf("rejected GitHub URLs imported content: %s", body)
	}
}

func TestGitHubFailuresAreReportedWithoutPartialImportAndRetryWorks(t *testing.T) {
	fixture, server := newGitHubFixture(t)
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
	})
	client, csrf := loginClient(t, app)

	scan := func() (*http.Response, string) {
		t.Helper()
		response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
			"_csrf":      {csrf},
			"github_url": {"https://github.com/acme/skills/tree/main/skills"},
		})
		if err != nil {
			t.Fatalf("POST GitHub scan: %v", err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response, string(body)
	}

	fixture.mu.Lock()
	fixture.rateLimited = true
	fixture.mu.Unlock()
	rate, rateBody := scan()
	if rate.StatusCode == http.StatusOK || !strings.Contains(strings.ToLower(rateBody), "rate") {
		t.Fatalf("rate limit was not reported clearly: status=%d body=%s", rate.StatusCode, rateBody)
	}

	fixture.mu.Lock()
	fixture.rateLimited = false
	fixture.truncated = true
	fixture.mu.Unlock()
	truncated, truncatedBody := scan()
	if truncated.StatusCode == http.StatusOK || !strings.Contains(strings.ToLower(truncatedBody), "truncated") {
		t.Fatalf("truncated tree was not reported clearly: status=%d body=%s", truncated.StatusCode, truncatedBody)
	}

	fixture.mu.Lock()
	fixture.truncated = false
	fixture.failBlob = "alpha-script"
	fixture.mu.Unlock()
	failed, failedBody := scan()
	if failed.StatusCode == http.StatusOK {
		t.Fatalf("blob failure still returned candidates: %s", failedBody)
	}
	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list after failed scans: %v", err)
	}
	listBody, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(listBody), "Alpha Helper") || strings.Contains(string(listBody), "Beta Helper") {
		t.Fatalf("failed GitHub scan left partial Skills: %s", listBody)
	}

	fixture.mu.Lock()
	fixture.failBlob = ""
	fixture.mu.Unlock()
	retry, retryBody := scan()
	if retry.StatusCode != http.StatusOK || !strings.Contains(retryBody, "Alpha Helper") {
		t.Fatalf("GitHub retry did not recover after a failed attempt: status=%d body=%s", retry.StatusCode, retryBody)
	}
}

func TestGitHubImportRejectsBlobThatExceedsActualSizeLimit(t *testing.T) {
	_, server := newGitHubFixture(t)
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
		"SKILLS_IMPORT_MAX_FILE_BYTES=32",
	})
	client, csrf := loginClient(t, app)
	response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
		"_csrf":      {csrf},
		"github_url": {"https://github.com/acme/skills/tree/main/skills"},
	})
	if err != nil {
		t.Fatalf("POST oversized GitHub scan: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatalf("oversized GitHub package returned candidates: %s", body)
	}
	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET list after oversized GitHub scan: %v", err)
	}
	listBody, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(listBody), "Alpha Helper") || strings.Contains(string(listBody), "Beta Helper") {
		t.Fatalf("oversized GitHub package left partial Skills: %s", listBody)
	}
}

func TestGitHubDuplicateNameRequiresAdministratorChoice(t *testing.T) {
	fixture, server := newGitHubFixture(t)
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_GITHUB_API_BASE=" + server.URL,
	})
	client, csrf := loginClient(t, app)
	body := uploadZIP(t, client, app.baseURL, csrf, makeZip(t, []zipMember{
		{name: "first/SKILL.md", content: []byte("# Alpha Helper\n\nLocal version.\n"), mode: 0o644},
	}), "local.zip")
	localBody, _ := io.ReadAll(body.Body)
	_ = body.Body.Close()
	if body.StatusCode != http.StatusOK {
		t.Fatalf("upload local ZIP status=%d body=%s", body.StatusCode, localBody)
	}
	localScan := regexpForValue(t, string(localBody), `name="scan" value="([^"]+)"`)
	localCandidate := regexpForValue(t, string(localBody), `name="candidate" value="([^"]+)"`)
	localForm := url.Values{"_csrf": {csrf}, "scan": {localScan}, "candidate": {localCandidate}, "name": {"Alpha Helper"}, "category": {"开发与工程"}}
	localCreated, err := client.PostForm(app.baseURL+"/skills/import", localForm)
	if err != nil {
		t.Fatalf("create local duplicate fixture: %v", err)
	}
	localCreatedBody, _ := io.ReadAll(localCreated.Body)
	_ = localCreated.Body.Close()
	if localCreated.StatusCode != http.StatusSeeOther {
		t.Fatalf("create local fixture status=%d body=%s", localCreated.StatusCode, localCreatedBody)
	}

	response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{
		"_csrf":      {csrf},
		"github_url": {"https://github.com/acme/skills/tree/main/skills"},
	})
	if err != nil {
		t.Fatalf("scan GitHub duplicate: %v", err)
	}
	scanBody, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	scanID := regexpForValue(t, string(scanBody), `name="scan" value="([^"]+)"`)

	allAlpha := regexp.MustCompile(`name="candidate" value="([^"]+)"`).FindAllStringSubmatch(string(scanBody), -1)
	candidate := ""
	for _, match := range allAlpha {
		if match[1] == "skills/alpha" || match[1] == "alpha" {
			candidate = match[1]
		}
	}
	if candidate == "" {
		t.Fatalf("could not find alpha GitHub candidate: %s", scanBody)
	}
	fixture.mu.Lock()
	fixture.mu.Unlock()
	choiceForm := url.Values{"_csrf": {csrf}, "scan": {scanID}, "candidate": {candidate}, "name": {"Alpha Helper"}, "category": {"开发与工程"}}
	choice, err := client.PostForm(app.baseURL+"/skills/import", choiceForm)
	if err != nil {
		t.Fatalf("POST GitHub import for duplicate: %v", err)
	}
	choiceBody, _ := io.ReadAll(choice.Body)
	_ = choice.Body.Close()
	if choice.StatusCode != http.StatusOK || !strings.Contains(string(choiceBody), "新增独立 Skill") || !strings.Contains(string(choiceBody), "追加为版本") {
		t.Fatalf("GitHub duplicate did not require explicit choice: status=%d body=%s", choice.StatusCode, choiceBody)
	}
	choiceForm.Set("mode", "new")
	created, err := client.PostForm(app.baseURL+"/skills/import", choiceForm)
	if err != nil {
		t.Fatalf("POST GitHub explicit new choice: %v", err)
	}
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("GitHub explicit new choice status=%d want 303 body=%s", created.StatusCode, createdBody)
	}
}
