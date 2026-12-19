package tests

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRestoreOldVersionCreatesNewVersionWithSource(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Restorable skill",
		"summary":     "Keeps a continuous history",
		"category":    "其他",
		"description": "# Restore\n\nOriginal instructions.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")

	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Restorable skill",
		"summary":     "Keeps a continuous history",
		"category":    "其他",
		"description": "# Restore\n\nIntermediate instructions.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("second version save status = %d, want 303", saved.StatusCode)
	}

	versionPage, err := client.Get(app.baseURL + location + "/versions/1")
	if err != nil {
		t.Fatalf("GET old version: %v", err)
	}
	versionBody, _ := io.ReadAll(versionPage.Body)
	_ = versionPage.Body.Close()
	if versionPage.StatusCode != http.StatusOK {
		t.Fatalf("GET old version status = %d, want 200; body: %s", versionPage.StatusCode, versionBody)
	}
	if !strings.Contains(string(versionBody), "恢复此版本") {
		t.Fatalf("old version page does not offer restore: %s", versionBody)
	}

	confirmation, err := client.Get(app.baseURL + location + "/versions/1/restore")
	if err != nil {
		t.Fatalf("GET restore confirmation: %v", err)
	}
	confirmationBody, _ := io.ReadAll(confirmation.Body)
	_ = confirmation.Body.Close()
	if confirmation.StatusCode != http.StatusOK {
		t.Fatalf("GET restore confirmation status = %d, want 200; body: %s", confirmation.StatusCode, confirmationBody)
	}
	if !strings.Contains(string(confirmationBody), "确认恢复") || !strings.Contains(string(confirmationBody), "v1") {
		t.Fatalf("restore confirmation does not identify the action: %s", confirmationBody)
	}

	restored := postRestore(t, client, app.baseURL, skillID, 1, csrf, map[string]string{
		"version":  "2",
		"revision": "2",
	})
	restoreBody, _ := io.ReadAll(restored.Body)
	_ = restored.Body.Close()
	if restored.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST restore status = %d, want 303; body: %s", restored.StatusCode, restoreBody)
	}
	if restored.Header.Get("Location") != location {
		t.Fatalf("POST restore Location = %q, want %q", restored.Header.Get("Location"), location)
	}

	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after restore: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK || !strings.Contains(string(detailBody), "Original instructions.") || strings.Contains(string(detailBody), "Intermediate instructions.") {
		t.Fatalf("detail does not show restored content: status=%d body=%s", detail.StatusCode, detailBody)
	}
	if !strings.Contains(string(detailBody), "恢复自 v1") {
		t.Fatalf("detail does not identify the restored source version: %s", detailBody)
	}
	versions := extractVersionNumbers(t, string(detailBody))
	if len(versions) != 3 || versions[0] != "3" || versions[1] != "2" || versions[2] != "1" {
		t.Fatalf("versions after restore = %v, want v3, v2, v1", versions)
	}

	oldVersion, err := client.Get(app.baseURL + location + "/versions/1")
	if err != nil {
		t.Fatalf("GET preserved v1: %v", err)
	}
	oldBody, _ := io.ReadAll(oldVersion.Body)
	_ = oldVersion.Body.Close()
	if !strings.Contains(string(oldBody), "Original instructions.") {
		t.Fatalf("restore changed the original version: %s", oldBody)
	}
	middleVersion, err := client.Get(app.baseURL + location + "/versions/2")
	if err != nil {
		t.Fatalf("GET preserved v2: %v", err)
	}
	middleBody, _ := io.ReadAll(middleVersion.Body)
	_ = middleVersion.Body.Close()
	if !strings.Contains(string(middleBody), "Intermediate instructions.") {
		t.Fatalf("restore changed the intermediate version: %s", middleBody)
	}
	newVersion, err := client.Get(app.baseURL + location + "/versions/3")
	if err != nil {
		t.Fatalf("GET restored v3: %v", err)
	}
	newBody, _ := io.ReadAll(newVersion.Body)
	_ = newVersion.Body.Close()
	if !strings.Contains(string(newBody), "Original instructions.") || !strings.Contains(string(newBody), "恢复自 v1") {
		t.Fatalf("new restored version lacks content or source note: %s", newBody)
	}

	compare, err := client.Get(app.baseURL + location + "/compare?from=2&to=3")
	if err != nil {
		t.Fatalf("GET compare after restore: %v", err)
	}
	compareBody, _ := io.ReadAll(compare.Body)
	_ = compare.Body.Close()
	if compare.StatusCode != http.StatusOK || !strings.Contains(string(compareBody), "-Intermediate instructions.") || !strings.Contains(string(compareBody), "+Original instructions.") {
		t.Fatalf("restored version cannot be compared: status=%d body=%s", compare.StatusCode, compareBody)
	}
}

func TestStaleRestoreIsRejectedWithoutChangingHistory(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Stale restore skill",
		"summary":     "Conflicts must not overwrite",
		"category":    "其他",
		"description": "# Stale\n\nOriginal.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	second := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Stale restore skill",
		"summary":     "Conflicts must not overwrite",
		"category":    "其他",
		"description": "# Stale\n\nSecond.\n",
	})
	_ = second.Body.Close()
	if second.StatusCode != http.StatusSeeOther {
		t.Fatalf("create second version status = %d, want 303", second.StatusCode)
	}
	confirmation, err := client.Get(app.baseURL + location + "/versions/1/restore")
	if err != nil {
		t.Fatalf("GET restore confirmation: %v", err)
	}
	confirmationBody, _ := io.ReadAll(confirmation.Body)
	_ = confirmation.Body.Close()
	if confirmation.StatusCode != http.StatusOK {
		t.Fatalf("GET restore confirmation status = %d, want 200; body: %s", confirmation.StatusCode, confirmationBody)
	}
	// The confirmation page saw v2, but another request saves before the restore.
	third := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "2",
		"revision":    "2",
		"name":        "Stale restore skill",
		"summary":     "Conflicts must not overwrite",
		"category":    "其他",
		"description": "# Stale\n\nThird.\n",
	})
	_ = third.Body.Close()
	if third.StatusCode != http.StatusSeeOther {
		t.Fatalf("create third version status = %d, want 303", third.StatusCode)
	}
	stale := postRestore(t, client, app.baseURL, skillID, 1, csrf, map[string]string{
		"version":  "2",
		"revision": "2",
	})
	staleBody, _ := io.ReadAll(stale.Body)
	_ = stale.Body.Close()
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale restore status = %d, want 409; body: %s", stale.StatusCode, staleBody)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after stale restore: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(detailBody), "Third.") || strings.Contains(string(detailBody), "Original.") {
		t.Fatalf("stale restore changed current content: %s", detailBody)
	}
	if versions := extractVersionNumbers(t, string(detailBody)); len(versions) != 3 {
		t.Fatalf("stale restore changed history: %v", versions)
	}
}

func TestFailedRestoreLeavesCurrentVersionAndHistoryUnchanged(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	initialized := launchApplication(t, testAccessPassword, dataDir)
	initialized.stop()
	database, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if _, err := database.ExecContext(context.Background(), `CREATE TRIGGER reject_restore_file
		BEFORE INSERT ON skill_files
		WHEN NEW.version_number > 2
		BEGIN
			SELECT RAISE(ABORT, 'forced restore failure');
		END`); err != nil {
		_ = database.Close()
		t.Fatalf("install restore failure: %v", err)
	}
	_ = database.Close()

	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Atomic restore",
		"summary":     "Failed restore must roll back",
		"category":    "其他",
		"description": "# Atomic\n\nOld.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	saved := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Atomic restore",
		"summary":     "Failed restore must roll back",
		"category":    "其他",
		"description": "# Atomic\n\nCurrent.\n",
	})
	_ = saved.Body.Close()
	if saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("create current version status = %d, want 303", saved.StatusCode)
	}
	failed := postRestore(t, client, app.baseURL, skillID, 1, csrf, map[string]string{
		"version":  "2",
		"revision": "2",
	})
	_ = failed.Body.Close()
	if failed.StatusCode != http.StatusInternalServerError {
		t.Fatalf("failed restore status = %d, want 500", failed.StatusCode)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after failed restore: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(body), "Current.") || strings.Contains(string(body), "Old.") {
		t.Fatalf("failed restore changed current content: %s", body)
	}
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 2 {
		t.Fatalf("failed restore left an extra version: %v", versions)
	}
}

func TestRestoreRequiresAuthenticatedCSRFAndCanBeRepeated(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Restore safety",
		"summary":     "Repeated restore stays continuous",
		"category":    "其他",
		"description": "# Safety\n\nFirst.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	second := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Restore safety",
		"summary":     "Repeated restore stays continuous",
		"category":    "其他",
		"description": "# Safety\n\nSecond.\n",
	})
	_ = second.Body.Close()
	if second.StatusCode != http.StatusSeeOther {
		t.Fatalf("create second version status = %d, want 303", second.StatusCode)
	}

	anonymous := httpClient(t)
	for _, path := range []string{
		location + "/versions/1/restore",
	} {
		response, err := anonymous.Get(app.baseURL + path)
		if err != nil {
			t.Fatalf("anonymous GET %s: %v", path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/login" {
			t.Fatalf("anonymous GET %s status = %d, Location = %q; want 303 to /login", path, response.StatusCode, response.Header.Get("Location"))
		}
	}
	missingCSRF := postRestore(t, client, app.baseURL, skillID, 1, "", map[string]string{
		"version":  "2",
		"revision": "2",
	})
	_ = missingCSRF.Body.Close()
	if missingCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("restore without CSRF status = %d, want 403", missingCSRF.StatusCode)
	}

	firstRestore := postRestore(t, client, app.baseURL, skillID, 1, csrf, map[string]string{
		"version":  "2",
		"revision": "2",
	})
	_ = firstRestore.Body.Close()
	if firstRestore.StatusCode != http.StatusSeeOther {
		t.Fatalf("first restore status = %d, want 303", firstRestore.StatusCode)
	}
	secondRestore := postRestore(t, client, app.baseURL, skillID, 2, csrf, map[string]string{
		"version":  "3",
		"revision": "3",
	})
	_ = secondRestore.Body.Close()
	if secondRestore.StatusCode != http.StatusSeeOther {
		t.Fatalf("second restore status = %d, want 303", secondRestore.StatusCode)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail after repeated restore: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if !strings.Contains(string(body), "Second.") {
		t.Fatalf("repeated restore did not restore v2 content: %s", body)
	}
	if versions := extractVersionNumbers(t, string(body)); len(versions) != 4 {
		t.Fatalf("repeated restore history = %v, want four versions", versions)
	}
}

func TestRestoringContentKeepsCurrentSkillMetadata(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Original name",
		"summary":     "Original summary",
		"category":    "其他",
		"description": "# Metadata\n\nOriginal.\n",
	})
	skillID := strings.TrimPrefix(location, "/skills/")
	renamed := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"version":     "1",
		"revision":    "1",
		"name":        "Current name",
		"summary":     "Current summary",
		"category":    "文档与办公",
		"description": "# Metadata\n\nCurrent.\n",
	})
	_ = renamed.Body.Close()
	if renamed.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit skill status = %d, want 303", renamed.StatusCode)
	}
	restored := postRestore(t, client, app.baseURL, skillID, 1, csrf, map[string]string{
		"version":  "2",
		"revision": "2",
	})
	_ = restored.Body.Close()
	if restored.StatusCode != http.StatusSeeOther {
		t.Fatalf("restore status = %d, want 303", restored.StatusCode)
	}
	detail, err := client.Get(app.baseURL + location)
	if err != nil {
		t.Fatalf("GET detail: %v", err)
	}
	body, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	for _, expected := range []string{"Current name", "Current summary", "文档与办公", "Original."} {
		if !strings.Contains(string(body), expected) {
			t.Fatalf("restored detail lacks %q: %s", expected, body)
		}
	}
	if strings.Contains(string(body), "Original name") || strings.Contains(string(body), "Original summary") {
		t.Fatalf("restore unexpectedly changed current metadata: %s", body)
	}
}

func postRestore(t *testing.T, client *http.Client, baseURL, skillID string, sourceVersion int, csrf string, fields map[string]string) *http.Response {
	t.Helper()
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	form.Set("_csrf", csrf)
	request, err := http.NewRequest(http.MethodPost, baseURL+"/skills/"+skillID+"/versions/"+strconv.Itoa(sourceVersion)+"/restore", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("create restore request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST restore: %v", err)
	}
	return response
}
