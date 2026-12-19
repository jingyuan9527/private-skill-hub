package tests

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestEditingSkillCreatesNewImmutableVersion(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Review helper",
		"summary":     "Checks changes for mistakes",
		"category":    "开发与工程",
		"description": "# Review helper\n\nOriginal instructions.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	editPage, err := client.Get(app.baseURL + location + "/edit")
	if err != nil {
		t.Fatalf("GET edit page: %v", err)
	}
	editBody, err := io.ReadAll(editPage.Body)
	_ = editPage.Body.Close()
	if err != nil {
		t.Fatalf("read edit page: %v", err)
	}
	if editPage.StatusCode != http.StatusOK {
		t.Fatalf("GET edit page status = %d, want 200; body: %s", editPage.StatusCode, editBody)
	}
	if !strings.Contains(string(editBody), `name="description"`) {
		t.Fatalf("edit page does not contain a SKILL.md editor: %s", editBody)
	}
	if !strings.Contains(string(editBody), `name="version" value="1"`) {
		t.Fatalf("edit page does not carry the version it was opened from: %s", editBody)
	}
	if !strings.Contains(string(editBody), `name="revision" value="1"`) {
		t.Fatalf("edit page does not carry the item revision it was opened from: %s", editBody)
	}

	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Review helper",
		"summary":     "Checks changes for mistakes",
		"category":    "开发与工程",
		"description": "# Review helper\n\nUpdated instructions.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST edit status = %d, want 303", saved.StatusCode)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after edit: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK || !strings.Contains(string(detailBody), "v2") || !strings.Contains(string(detailBody), "Updated instructions.") {
		t.Fatalf("detail does not show the new current version: status=%d body=%s", detail.StatusCode, detailBody)
	}

	oldVersion, err := client.Get(app.baseURL + location + "/versions/1")
	if err != nil {
		t.Fatalf("GET version 1: %v", err)
	}
	oldBody, _ := io.ReadAll(oldVersion.Body)
	_ = oldVersion.Body.Close()
	if oldVersion.StatusCode != http.StatusOK {
		t.Fatalf("GET version 1 status = %d, want 200; body: %s", oldVersion.StatusCode, oldBody)
	}
	if !strings.Contains(string(oldBody), "Original instructions.") || strings.Contains(string(oldBody), "Updated instructions.") {
		t.Fatalf("version 1 was modified by the edit: %s", oldBody)
	}

	download, err := client.Get(app.baseURL + location + "/download")
	if err != nil {
		t.Fatalf("download current version: %v", err)
	}
	defer download.Body.Close()
	if download.StatusCode != http.StatusOK {
		t.Fatalf("download status = %d, want 200", download.StatusCode)
	}
	downloaded := readZip(t, download)
	if got := string(downloaded["skill-"+skillID+"/SKILL.md"]); got != "# Review helper\n\nUpdated instructions.\n" {
		t.Fatalf("current download contains %q, want updated SKILL.md", got)
	}
}

func TestSubmittingUnchangedSkillDoesNotCreateVersion(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Stable skill",
		"summary":     "No needless history",
		"category":    "其他",
		"description": "# Stable\n\nSame content.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Stable skill",
		"summary":     "No needless history",
		"category":    "其他",
		"description": "# Stable\n\nSame content.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST unchanged edit status = %d, want 303", saved.StatusCode)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(body), "v1") || strings.Contains(string(body), "v2") {
		t.Fatalf("unchanged edit created version history: %s", body)
	}
	versions := extractVersionNumbers(t, string(body))
	if len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("version links after unchanged edit = %v, want only v1", versions)
	}
}

func TestStaleEditorCannotOverwriteNewerVersion(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Concurrent skill",
		"summary":     "Two editors",
		"category":    "其他",
		"description": "# Concurrent\n\nOriginal.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	editorTwo := httpClient(t)
	csrfTwo := loginForCSRF(t, editorTwo, app.baseURL)

	first, err := client.Get(app.baseURL + location + "/edit")
	if err != nil {
		t.Fatalf("open first editor: %v", err)
	}
	firstBody, _ := io.ReadAll(first.Body)
	_ = first.Body.Close()
	second, err := editorTwo.Get(app.baseURL + location + "/edit")
	if err != nil {
		t.Fatalf("open second editor: %v", err)
	}
	secondBody, _ := io.ReadAll(second.Body)
	_ = second.Body.Close()
	if first.StatusCode != http.StatusOK || second.StatusCode != http.StatusOK {
		t.Fatalf("editors did not open: first=%d second=%d", first.StatusCode, second.StatusCode)
	}
	if !strings.Contains(string(firstBody), `name="version" value="1"`) || !strings.Contains(string(secondBody), `name="version" value="1"`) {
		t.Fatalf("editors did not both start from v1: first=%s second=%s", firstBody, secondBody)
	}

	firstSave := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Concurrent skill",
		"summary":     "Two editors",
		"category":    "其他",
		"description": "# Concurrent\n\nFirst editor wins.\n",
	})
	_ = firstSave.Body.Close()
	if firstSave.StatusCode != http.StatusSeeOther {
		t.Fatalf("first editor save status = %d, want 303", firstSave.StatusCode)
	}

	staleSave := postSkillEdit(t, editorTwo, app.baseURL, skillID, csrfTwo, map[string]string{
		"version":     "1",
		"name":        "Concurrent skill",
		"summary":     "Two editors",
		"category":    "其他",
		"description": "# Concurrent\n\nSecond editor must not overwrite.\n",
	})
	staleBody, _ := io.ReadAll(staleSave.Body)
	_ = staleSave.Body.Close()
	if staleSave.StatusCode != http.StatusConflict {
		t.Fatalf("stale editor save status = %d, want 409; body: %s", staleSave.StatusCode, staleBody)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET current detail: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK || !strings.Contains(string(detailBody), "First editor wins.") || strings.Contains(string(detailBody), "Second editor must not overwrite.") {
		t.Fatalf("stale save changed the current Skill: status=%d body=%s", detail.StatusCode, detailBody)
	}
	versions := extractVersionNumbers(t, string(detailBody))
	if len(versions) != 2 || versions[0] != "2" || versions[1] != "1" {
		t.Fatalf("version history after conflict = %v, want v2 then v1", versions)
	}
}

func TestConcurrentSavesFromSameVersionHaveExactlyOneWinner(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	clientOne := httpClient(t)
	csrfOne := loginForCSRF(t, clientOne, app.baseURL)
	clientTwo := httpClient(t)
	csrfTwo := loginForCSRF(t, clientTwo, app.baseURL)
	location := createSkillLocation(t, clientOne, app.baseURL, csrfOne, map[string]string{
		"name":        "Race skill",
		"summary":     "Only one concurrent save wins",
		"category":    "其他",
		"description": "# Race\n\nOriginal.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	requestOne := newSkillEditRequest(t, app.baseURL, skillID, csrfOne, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Race skill",
		"summary":     "Only one concurrent save wins",
		"category":    "其他",
		"description": "# Race\n\nWinner one.\n",
	})
	requestTwo := newSkillEditRequest(t, app.baseURL, skillID, csrfTwo, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Race skill",
		"summary":     "Only one concurrent save wins",
		"category":    "其他",
		"description": "# Race\n\nWinner two.\n",
	})

	type result struct {
		status  int
		content string
		err     error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var wait sync.WaitGroup
	send := func(client *http.Client, request *http.Request, content string) {
		defer wait.Done()
		<-start
		response, err := client.Do(request)
		if err != nil {
			results <- result{err: err}
			return
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		results <- result{status: response.StatusCode, content: content}
	}
	wait.Add(2)
	go send(clientOne, requestOne, "Winner one.")
	go send(clientTwo, requestTwo, "Winner two.")
	close(start)
	wait.Wait()
	close(results)

	var statuses []int
	var winnerContent string
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent save request failed: %v", result.err)
		}
		statuses = append(statuses, result.status)
		if result.status == http.StatusSeeOther {
			winnerContent = result.content
		}
	}
	sort.Ints(statuses)
	if len(statuses) != 2 || statuses[0] != http.StatusSeeOther || statuses[1] != http.StatusConflict {
		t.Fatalf("concurrent same-version save statuses = %v, want one 303 and one 409", statuses)
	}

	detail, err := clientOne.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after race: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK || !strings.Contains(string(body), winnerContent) {
		t.Fatalf("current content is not the winning concurrent save: status=%d body=%s", detail.StatusCode, body)
	}
	versions := extractVersionNumbers(t, string(body))
	if len(versions) != 2 || versions[0] != "2" || versions[1] != "1" {
		t.Fatalf("concurrent saves produced unexpected version history: %v", versions)
	}
}

func TestNoOpSaveDoesNotInvalidateAConcurrentEditor(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	clientOne := httpClient(t)
	csrfOne := loginForCSRF(t, clientOne, app.baseURL)
	clientTwo := httpClient(t)
	csrfTwo := loginForCSRF(t, clientTwo, app.baseURL)
	location := createSkillLocation(t, clientOne, app.baseURL, csrfOne, map[string]string{
		"name":        "No-op race",
		"summary":     "No-op keeps state unchanged",
		"category":    "其他",
		"description": "# No-op\n\nOriginal.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	noOp := postSkillEdit(t, clientOne, app.baseURL, skillID, csrfOne, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "No-op race",
		"summary":     "No-op keeps state unchanged",
		"category":    "其他",
		"description": "# No-op\n\nOriginal.\n",
	})
	_ = noOp.Body.Close()
	if noOp.StatusCode != http.StatusSeeOther {
		t.Fatalf("no-op save status = %d, want 303", noOp.StatusCode)
	}

	editPage, err := clientTwo.Get(app.baseURL + location + "/edit")
	if err != nil {
		t.Fatalf("GET edit page after no-op: %v", err)
	}
	editBody, _ := io.ReadAll(editPage.Body)
	_ = editPage.Body.Close()
	if !strings.Contains(string(editBody), `name="revision" value="1"`) {
		t.Fatalf("no-op save changed the item revision: %s", editBody)
	}
	saved := postSkillEdit(t, clientTwo, app.baseURL, skillID, csrfTwo, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "No-op race",
		"summary":     "No-op keeps state unchanged",
		"category":    "其他",
		"description": "# No-op\n\nReal edit after no-op.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit after unchanged no-op status = %d, want 303", saved.StatusCode)
	}
}

func TestFailedEditRollsBackMetadataAndVersion(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	initialized := launchApplication(t, testAccessPassword, dataDir)
	initialized.stop()

	database, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), `CREATE TRIGGER reject_second_version_file
		BEFORE INSERT ON skill_files
		WHEN NEW.version_number > 1
		BEGIN
			SELECT RAISE(ABORT, 'forced version file failure');
		END`); err != nil {
		_ = database.Close()
		t.Fatalf("install version failure: %v", err)
	}
	_ = database.Close()

	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Atomic edit",
		"summary":     "Failure rolls back all",
		"category":    "其他",
		"description": "# Atomic\n\nOriginal.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	failed := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Partial name",
		"summary":     "Partial summary",
		"category":    "文档与办公",
		"description": "# Atomic\n\nChanged content.\n",
	})
	_ = failed.Body.Close()
	if failed.StatusCode != http.StatusInternalServerError {
		t.Fatalf("failed edit status = %d, want 500", failed.StatusCode)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after failed edit: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("GET detail after failed edit status = %d, want 200", detail.StatusCode)
	}
	if strings.Contains(string(body), "Partial name") || strings.Contains(string(body), "Partial summary") || strings.Contains(string(body), "Changed content.") {
		t.Fatalf("failed edit left partial data: %s", body)
	}
	if !strings.Contains(string(body), "Atomic edit") || !strings.Contains(string(body), "Original.") {
		t.Fatalf("failed edit changed the original Skill: %s", body)
	}
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("failed edit left a version: %v", versions)
	}
}

func TestMetadataOnlyEditUpdatesSkillWithoutNewFileVersion(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Old name",
		"summary":     "Old summary",
		"category":    "其他",
		"description": "# Old name\n\nUnchanged body.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "New name",
		"summary":     "New summary",
		"category":    "文档与办公",
		"description": "# Old name\n\nUnchanged body.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("metadata-only edit status = %d, want 303", saved.StatusCode)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after metadata edit: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("GET detail status = %d, want 200; body: %s", detail.StatusCode, body)
	}
	for _, expected := range []string{"New name", "New summary", "文档与办公", "v1"} {
		if !strings.Contains(string(body), expected) {
			t.Fatalf("metadata edit did not show %q: %s", expected, body)
		}
	}
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("metadata edit created file versions: %v", versions)
	}
}

func TestMetadataChangeMakesOlderEditorStale(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Revision skill",
		"summary":     "Tracks metadata revisions",
		"category":    "其他",
		"description": "# Revision\n\nOriginal body.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	editorTwo := httpClient(t)
	csrfTwo := loginForCSRF(t, editorTwo, app.baseURL)

	firstSave := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Renamed first",
		"summary":     "Metadata changed first",
		"category":    "文档与办公",
		"description": "# Revision\n\nOriginal body.\n",
	})
	_ = firstSave.Body.Close()
	if firstSave.StatusCode != http.StatusSeeOther {
		t.Fatalf("metadata edit status = %d, want 303", firstSave.StatusCode)
	}
	staleSave := postSkillEdit(t, editorTwo, app.baseURL, skillID, csrfTwo, map[string]string{
		"version":     "1",
		"name":        "Revision skill",
		"summary":     "Tracks metadata revisions",
		"category":    "其他",
		"description": "# Revision\n\nStale body.\n",
	})
	_ = staleSave.Body.Close()
	if staleSave.StatusCode != http.StatusConflict {
		t.Fatalf("stale editor after metadata change status = %d, want 409", staleSave.StatusCode)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(body), "Renamed first") || strings.Contains(string(body), "Stale body.") {
		t.Fatalf("stale editor overwrote metadata/content: %s", body)
	}
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("stale metadata race created file version: %v", versions)
	}
}

func TestCancellingEditLeavesHistoryAndContentUnchanged(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Cancel test",
		"summary":     "Leaving edit must not save",
		"category":    "其他",
		"description": "# Cancel\n\nOriginal only.\n",
	})
	edit, err := client.Get(app.baseURL + location + "/edit")
	if err != nil {
		t.Fatalf("GET edit page: %v", err)
	}
	editBody, _ := io.ReadAll(edit.Body)
	_ = edit.Body.Close()
	if edit.StatusCode != http.StatusOK {
		t.Fatalf("GET edit page status = %d, want 200", edit.StatusCode)
	}
	cancelHref := findLinkWithText(t, string(editBody), "取消")
	cancel, err := client.Get(app.baseURL + cancelHref)
	if err != nil {
		t.Fatalf("GET cancel target %s: %v", cancelHref, err)
	}
	cancelBody, _ := io.ReadAll(cancel.Body)
	_ = cancel.Body.Close()
	if cancel.StatusCode != http.StatusOK {
		t.Fatalf("GET cancel target status = %d, want 200", cancel.StatusCode)
	}
	if !strings.Contains(string(cancelBody), "Original only.") {
		t.Fatalf("cancel target does not show the original content: %s", cancelBody)
	}
	versions := extractVersionNumbers(t, string(cancelBody))
	if len(versions) != 1 || versions[0] != "1" {
		t.Fatalf("cancel created version history: %v", versions)
	}
}

func findLinkWithText(t *testing.T, document, linkText string) string {
	t.Helper()
	pattern := regexp.MustCompile(`<a[^>]+href="([^"]+)"[^>]*>` + regexp.QuoteMeta(linkText) + `</a>`)
	match := pattern.FindStringSubmatch(document)
	if len(match) != 2 {
		t.Fatalf("document has no link labelled %q: %s", linkText, document)
	}
	return strings.ReplaceAll(match[1], "&amp;", "&")
}

func TestCompareShowsAddedRemovedAndChangedLines(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Diffable skill",
		"summary":     "Compare versions",
		"category":    "其他",
		"description": "# Diff\n\nkeep line\nremove me\nchange old\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Diffable skill",
		"summary":     "Compare versions",
		"category":    "其他",
		"description": "# Diff\n\nkeep line\nadded me\nchange new\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("second version save status = %d, want 303", saved.StatusCode)
	}

	compare, err := client.Get(app.baseURL + location + "/compare?from=1&to=2")
	if err != nil {
		t.Fatalf("GET compare: %v", err)
	}
	body, _ := io.ReadAll(compare.Body)
	_ = compare.Body.Close()
	if compare.StatusCode != http.StatusOK {
		t.Fatalf("GET compare status = %d, want 200; body: %s", compare.StatusCode, body)
	}
	text := string(body)
	if !strings.Contains(text, "Diffable skill") {
		t.Fatalf("compare page does not identify the Skill: %s", text)
	}
	for _, expected := range []string{"added me", "remove me", "change new", "change old"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("compare page does not contain %q: %s", expected, text)
		}
	}
	if !strings.Contains(text, "-remove me") || !strings.Contains(text, "+added me") {
		t.Fatalf("compare page does not show readable add/remove markers: %s", text)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail compare form: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(detailBody), `action="/skills/`+skillID+`/compare"`) ||
		strings.Count(string(detailBody), `<option value="2">v2</option>`) < 2 ||
		strings.Count(string(detailBody), `<option value="1">v1</option>`) < 2 {
		t.Fatalf("detail does not let the user select any two versions to compare: %s", detailBody)
	}
}

func TestCompareRejectsInvalidVersionParametersAndEscapesContent(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Compare safety",
		"summary":     "Escapes diff output",
		"category":    "其他",
		"description": "# Compare\n\n<script>alert(1)</script>\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Compare safety",
		"summary":     "Escapes diff output",
		"category":    "其他",
		"description": "# Compare\n\n<script>alert(2)</script>\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("second version save status = %d, want 303", saved.StatusCode)
	}

	invalid := []string{"?from=0&to=2", "?from=1&to=99", "?from=x&to=2"}
	for _, query := range invalid {
		response, err := client.Get(app.baseURL + location + "/compare" + query)
		if err != nil {
			t.Fatalf("GET invalid compare %s: %v", query, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusBadRequest && response.StatusCode != http.StatusNotFound {
			t.Fatalf("GET invalid compare %s status = %d, want 400 or 404", query, response.StatusCode)
		}
	}

	response, err := client.Get(app.baseURL + location + "/compare?from=1&to=2")
	if err != nil {
		t.Fatalf("GET safe compare: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("safe compare status = %d, want 200", response.StatusCode)
	}
	text := string(body)
	if strings.Contains(strings.ToLower(text), "<script") {
		t.Fatalf("compare page contains executable script markup: %s", text)
	}
	if !strings.Contains(text, "&lt;script&gt;") {
		t.Fatalf("compare page did not preserve escaped diff text: %s", text)
	}
}

func TestCompareKeepsUnchangedLinesAsContextWhenALineIsInserted(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Context diff",
		"summary":     "Insertion keeps context",
		"category":    "其他",
		"description": "alpha\nbeta\ngamma\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Context diff",
		"summary":     "Insertion keeps context",
		"category":    "其他",
		"description": "alpha\ninserted\nbeta\ngamma\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("second version save status = %d, want 303", saved.StatusCode)
	}
	response, err := client.Get(app.baseURL + location + "/compare?from=1&to=2")
	if err != nil {
		t.Fatalf("GET compare: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("compare status = %d, want 200", response.StatusCode)
	}
	text := string(body)
	if !strings.Contains(text, "+inserted") {
		t.Fatalf("inserted line is not shown as added: %s", text)
	}
	if strings.Contains(text, "-beta") || strings.Contains(text, "+beta") || strings.Contains(text, "-gamma") || !strings.Contains(text, " beta") || !strings.Contains(text, " gamma") {
		t.Fatalf("unchanged lines are not kept as context after insertion: %s", text)
	}
}

func loginForCSRF(t *testing.T, client *http.Client, baseURL string) string {
	t.Helper()
	login := postLogin(t, client, baseURL, testAccessPassword)
	body, err := io.ReadAll(login.Body)
	_ = login.Body.Close()
	if err != nil {
		t.Fatalf("read login response: %v", err)
	}
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body: %s", login.StatusCode, body)
	}
	return extractCSRFToken(t, body)
}

func createSkillLocation(t *testing.T, client *http.Client, baseURL, csrf string, fields map[string]string) string {
	t.Helper()
	response := createSkill(t, client, baseURL, csrf, fields)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /skills status = %d, want 303; body: %s", response.StatusCode, body)
	}
	location := response.Header.Get("Location")
	if !skillPathPattern.MatchString(location) || strings.Contains(location, "/edit") {
		t.Fatalf("POST /skills Location = %q, want skill detail", location)
	}
	return location
}

func postSkillEdit(t *testing.T, client *http.Client, baseURL, skillID, csrf string, fields map[string]string) *http.Response {
	t.Helper()
	request := newSkillEditRequest(t, baseURL, skillID, csrf, fields)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST edit: %v", err)
	}
	return response
}

func newSkillEditRequest(t *testing.T, baseURL, skillID, csrf string, fields map[string]string) *http.Request {
	t.Helper()
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	if form.Get("revision") == "" {
		form.Set("revision", "1")
	}
	form.Set("_csrf", csrf)
	request, err := http.NewRequest(http.MethodPost, baseURL+"/skills/"+skillID+"/edit", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create edit request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	return request
}

func extractVersionNumbers(t *testing.T, document string) []string {
	t.Helper()
	matches := regexp.MustCompile(`/skills/[a-f0-9]+/versions/([0-9]+)`).FindAllStringSubmatch(document, -1)
	seen := map[string]bool{}
	var versions []string
	for _, match := range matches {
		if !seen[match[1]] {
			seen[match[1]] = true
			versions = append(versions, match[1])
		}
	}
	return versions
}
