package tests

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestArchiveHidesSkillAndCanBeUnarchived(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archive me",
		"summary":     "Temporary skill",
		"category":    "其他",
		"description": "# Archive me\n\nBody.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	detail := getResponse(t, client, app.baseURL+location)
	if detail.StatusCode != http.StatusOK {
		t.Fatalf("GET detail status = %d, want 200", detail.StatusCode)
	}
	detailBody := readResponseBody(t, detail)
	if !strings.Contains(detailBody, "归档") {
		t.Fatalf("detail does not offer archive action: %s", detailBody)
	}

	posted := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	if posted.StatusCode != http.StatusSeeOther {
		body := readResponseBody(t, posted)
		t.Fatalf("POST archive status = %d, want 303; body: %s", posted.StatusCode, body)
	}
	_ = posted.Body.Close()

	list := getResponse(t, client, app.baseURL+"/")
	listBody := readResponseBody(t, list)
	if strings.Contains(listBody, "Archive me") {
		t.Fatalf("archived skill still appears in normal list: %s", listBody)
	}

	archivedPage := getResponse(t, client, app.baseURL+location)
	if archivedPage.StatusCode != http.StatusNotFound {
		body := readResponseBody(t, archivedPage)
		t.Fatalf("archived detail status = %d, want 404; body: %s", archivedPage.StatusCode, body)
	}

	archiveList := getResponse(t, client, app.baseURL+"/archive")
	archiveBody := readResponseBody(t, archiveList)
	if archiveList.StatusCode != http.StatusOK || !strings.Contains(archiveBody, "Archive me") {
		t.Fatalf("archive listing does not show archived skill: status=%d body=%s", archiveList.StatusCode, archiveBody)
	}

	unarchived := postArchive(t, client, app.baseURL+"/archive/"+skillID+"/unarchive", csrf, "2")
	if unarchived.StatusCode != http.StatusSeeOther {
		body := readResponseBody(t, unarchived)
		t.Fatalf("POST unarchive status = %d, want 303; body: %s", unarchived.StatusCode, body)
	}
	_ = unarchived.Body.Close()

	restored := getResponse(t, client, app.baseURL+location)
	if restored.StatusCode != http.StatusOK {
		t.Fatalf("unarchived detail status = %d, want 200", restored.StatusCode)
	}
	_ = restored.Body.Close()
}

func TestArchivedSkillRejectsEditorWrites(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archive editor",
		"summary":     "Do not edit",
		"category":    "其他",
		"description": "# Original\n\nBody.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST archive status = %d, want 303", archived.StatusCode)
	}

	editPage := getResponse(t, client, app.baseURL+location+"/edit")
	if editPage.StatusCode != http.StatusNotFound {
		t.Fatalf("archived edit page status = %d, want 404", editPage.StatusCode)
	}
	_ = editPage.Body.Close()

	edit := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"name":        "Archive editor",
		"summary":     "Changed",
		"category":    "其他",
		"description": "# Changed\n",
		"version":     "1",
		"revision":    "2",
	})
	if edit.StatusCode != http.StatusNotFound {
		body := readResponseBody(t, edit)
		t.Fatalf("archived edit write status = %d, want 404; body: %s", edit.StatusCode, body)
	}
	_ = edit.Body.Close()
}

func TestArchivedSkillBlocksContentRoutesAndKeepsHistoryForUnarchive(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archived routes",
		"summary":     "No content access while archived",
		"category":    "其他",
		"description": "# Original\n\nKeep this history.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"name":        "Archived routes",
		"summary":     "No content access while archived",
		"category":    "其他",
		"description": "# Revised\n\nKeep this history.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit before archive status = %d, want 303", saved.StatusCode)
	}
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "2")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST archive status = %d, want 303", archived.StatusCode)
	}

	for _, path := range []string{
		location + "/download",
		location + "/versions/1",
		location + "/compare?from=1&to=2",
		location + "/versions/1/restore",
		location + "/edit",
	} {
		response := getResponse(t, client, app.baseURL+path)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("archived content route %s status = %d, want 404", path, response.StatusCode)
		}
	}

	unarchived := postArchive(t, client, app.baseURL+"/archive/"+skillID+"/unarchive", csrf, "3")
	_ = unarchived.Body.Close()
	if unarchived.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST unarchive status = %d, want 303", unarchived.StatusCode)
	}
	detail := getResponse(t, client, app.baseURL+location)
	detailBody := readResponseBody(t, detail)
	if detail.StatusCode != http.StatusOK || !strings.Contains(detailBody, "Revised") || !strings.Contains(detailBody, "/versions/1") {
		t.Fatalf("unarchived skill lost content or history: status=%d body=%s", detail.StatusCode, detailBody)
	}
}

func TestArchiveRejectsImportAsExistingVersion(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archive import",
		"summary":     "No import while archived",
		"category":    "其他",
		"description": "# Archive import\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	_ = archived.Body.Close()

	archive := makeZip(t, []zipMember{
		{name: "incoming/SKILL.md", content: []byte("# Incoming\n"), mode: 0o644},
	})
	scanID, candidate := scanResponse(t, client, app.baseURL, csrf, archive)
	form := url.Values{
		"_csrf":     {csrf},
		"scan":      {scanID},
		"candidate": {candidate},
		"name":      {"Archive import"},
		"mode":      {"version"},
		"existing":  {skillID},
	}
	response, err := client.PostForm(app.baseURL+"/skills/import", form)
	if err != nil {
		t.Fatalf("POST import to archived skill: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("import to archived skill status = %d, want 404", response.StatusCode)
	}
}

func TestFailedPermanentDeleteRollsBackAndLeavesArchivedSkill(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	initialized := launchApplication(t, testAccessPassword, dataDir)
	initialized.stop()
	database, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), `CREATE TRIGGER reject_skill_delete
		BEFORE DELETE ON skills
		BEGIN
			SELECT RAISE(ABORT, 'forced delete failure');
		END`); err != nil {
		_ = database.Close()
		t.Fatalf("install delete failure: %v", err)
	}
	_ = database.Close()

	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Atomic delete",
		"summary":     "Failed delete must roll back",
		"category":    "其他",
		"description": "# Atomic delete\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive before failed delete status = %d, want 303", archived.StatusCode)
	}
	deleted := postDelete(t, client, app.baseURL+"/archive/"+skillID+"/delete", csrf, "DELETE")
	_ = deleted.Body.Close()
	if deleted.StatusCode != http.StatusInternalServerError {
		t.Fatalf("forced delete failure status = %d, want 500", deleted.StatusCode)
	}
	archivedPage := getResponse(t, client, app.baseURL+"/archive/"+skillID)
	archiveBody := readResponseBody(t, archivedPage)
	if archivedPage.StatusCode != http.StatusOK || !strings.Contains(archiveBody, "Atomic delete") {
		t.Fatalf("failed delete removed archived skill: status=%d body=%s", archivedPage.StatusCode, archiveBody)
	}
}

func TestPermanentDeleteRemovesHistoryAndFilesAcrossRestart(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Delete all history",
		"summary":     "All versions disappear",
		"category":    "其他",
		"description": "# First\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Delete all history",
		"summary":     "All versions disappear",
		"category":    "其他",
		"description": "# Second\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("create second version status = %d, want 303", saved.StatusCode)
	}
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "2")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive before delete status = %d, want 303", archived.StatusCode)
	}
	deleted := postDelete(t, client, app.baseURL+"/archive/"+skillID+"/delete", csrf, "DELETE")
	_ = deleted.Body.Close()
	if deleted.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete status = %d, want 303", deleted.StatusCode)
	}
	database, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open database after delete: %v", err)
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM skills WHERE id = ?`,
		`SELECT COUNT(*) FROM skill_versions WHERE skill_id = ?`,
		`SELECT COUNT(*) FROM skill_files WHERE skill_id = ?`,
	} {
		var count int
		if err := database.QueryRowContext(context.Background(), query, skillID).Scan(&count); err != nil {
			_ = database.Close()
			t.Fatalf("count deleted records with %q: %v", query, err)
		}
		if count != 0 {
			_ = database.Close()
			t.Fatalf("deleted skill left %d rows for %q", count, query)
		}
	}
	_ = database.Close()
	app.stop()

	restarted := launchApplication(t, testAccessPassword, dataDir)
	restartedClient := httpClient(t)
	loginForCSRF(t, restartedClient, restarted.baseURL)
	for _, path := range []string{location, "/archive/" + skillID} {
		response := getResponse(t, restartedClient, restarted.baseURL+path)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("deleted %s after restart status = %d, want 404", path, response.StatusCode)
		}
	}
}

func TestArchiveWritesRequireAuthenticationAndCSRF(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "CSRF archive",
		"summary":     "Protected archive",
		"category":    "其他",
		"description": "# CSRF\n",
	})
	noCSRF := postArchive(t, client, app.baseURL+location+"/archive", "", "1")
	if noCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("archive without CSRF status = %d, want 403", noCSRF.StatusCode)
	}
	_ = noCSRF.Body.Close()

	anonymous := httpClient(t)
	anonymousResponse, err := anonymous.PostForm(app.baseURL+location+"/archive", url.Values{"revision": {"1"}})
	if err != nil {
		t.Fatalf("anonymous archive request: %v", err)
	}
	if anonymousResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous archive status = %d, want 401", anonymousResponse.StatusCode)
	}
	_ = anonymousResponse.Body.Close()
}

func TestArchiveAndUnarchiveRejectStaleRevisions(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archive concurrency",
		"summary":     "Stale actions rejected",
		"category":    "其他",
		"description": "# Concurrent\n",
	})
	staleArchive := postArchive(t, client, app.baseURL+location+"/archive", csrf, "99")
	if staleArchive.StatusCode != http.StatusConflict {
		t.Fatalf("stale archive revision status = %d, want 409", staleArchive.StatusCode)
	}
	_ = staleArchive.Body.Close()

	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive status = %d, want 303", archived.StatusCode)
	}
	skillID := strings.TrimPrefix(location, "/skills/")
	staleUnarchive := postArchive(t, client, app.baseURL+"/archive/"+skillID+"/unarchive", csrf, "99")
	if staleUnarchive.StatusCode != http.StatusConflict {
		t.Fatalf("stale unarchive revision status = %d, want 409", staleUnarchive.StatusCode)
	}
	_ = staleUnarchive.Body.Close()
}

func TestPermanentDeleteRequiresArchivedStateAndExplicitConfirmation(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Delete me",
		"summary":     "Only after archive",
		"category":    "其他",
		"description": "# Delete me\n",
	})

	attempt := postDelete(t, client, app.baseURL+location+"/delete", csrf, "")
	if attempt.StatusCode != http.StatusConflict {
		body := readResponseBody(t, attempt)
		t.Fatalf("delete active skill status = %d, want 409; body: %s", attempt.StatusCode, body)
	}
	_ = attempt.Body.Close()

	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "1")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST archive status = %d, want 303", archived.StatusCode)
	}
	skillID := strings.TrimPrefix(location, "/skills/")

	confirmPage := getResponse(t, client, app.baseURL+"/archive/"+skillID)
	confirmBody := readResponseBody(t, confirmPage)
	if confirmPage.StatusCode != http.StatusOK || !strings.Contains(confirmBody, "永久删除") {
		t.Fatalf("archived confirmation page does not request explicit confirmation: status=%d body=%s", confirmPage.StatusCode, confirmBody)
	}

	notConfirmed := postDelete(t, client, app.baseURL+"/archive/"+skillID+"/delete", csrf, "")
	if notConfirmed.StatusCode != http.StatusBadRequest {
		body := readResponseBody(t, notConfirmed)
		t.Fatalf("delete without confirmation status = %d, want 400; body: %s", notConfirmed.StatusCode, body)
	}
	_ = notConfirmed.Body.Close()

	confirmed := postDelete(t, client, app.baseURL+"/archive/"+skillID+"/delete", csrf, "DELETE")
	if confirmed.StatusCode != http.StatusSeeOther {
		body := readResponseBody(t, confirmed)
		t.Fatalf("confirmed delete status = %d, want 303; body: %s", confirmed.StatusCode, body)
	}
	_ = confirmed.Body.Close()

	for _, path := range []string{location, "/archive/" + skillID} {
		response := getResponse(t, client, app.baseURL+path)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("GET deleted %s status = %d, want 404", path, response.StatusCode)
		}
	}
}

func postArchive(t *testing.T, client *http.Client, target, csrf, revision string) *http.Response {
	t.Helper()
	form := url.Values{"_csrf": {csrf}}
	if revision != "" {
		form.Set("revision", revision)
	}
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create archive request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST archive: %v", err)
	}
	return response
}

func postDelete(t *testing.T, client *http.Client, target, csrf, confirmation string) *http.Response {
	t.Helper()
	form := url.Values{"_csrf": {csrf}}
	if confirmation != "" {
		form.Set("confirm", confirmation)
	}
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create delete request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST delete: %v", err)
	}
	return response
}

func getResponse(t *testing.T, client *http.Client, target string) *http.Response {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return response
}

func readResponseBody(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return string(body)
}
