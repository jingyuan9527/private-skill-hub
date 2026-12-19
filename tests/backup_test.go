package tests

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestBackupPageExportsRepositoryArchive(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)

	createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "备份测试 Skill",
		"summary":     "可以完整导出",
		"category":    "其他",
		"description": "# 备份测试 Skill\n\n完整导出我的资料。\n",
	})

	page := getResponse(t, client, app.baseURL+"/backup")
	pageBody := readResponseBody(t, page)
	if page.StatusCode != http.StatusOK {
		t.Fatalf("GET /backup status = %d, want 200; body: %s", page.StatusCode, pageBody)
	}
	if !strings.Contains(pageBody, `action="/backup/export"`) {
		t.Fatalf("backup page does not offer an export form: %s", pageBody)
	}

	export := postAdminForm(t, client, app.baseURL, "/backup/export", csrf, url.Values{})
	archiveBytes, err := io.ReadAll(export.Body)
	_ = export.Body.Close()
	if err != nil {
		t.Fatalf("read backup archive: %v", err)
	}
	if export.StatusCode != http.StatusOK {
		t.Fatalf("POST /backup/export status = %d, want 200; body: %s", export.StatusCode, archiveBytes)
	}
	if !strings.Contains(export.Header.Get("Content-Type"), "application/zip") {
		t.Fatalf("backup Content-Type = %q, want application/zip", export.Header.Get("Content-Type"))
	}

	reader, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		t.Fatalf("backup is not a readable ZIP: %v", err)
	}
	entries := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		entry, err := file.Open()
		if err != nil {
			t.Fatalf("open backup member %s: %v", file.Name, err)
		}
		data, err := io.ReadAll(entry)
		_ = entry.Close()
		if err != nil {
			t.Fatalf("read backup member %s: %v", file.Name, err)
		}
		entries[file.Name] = data
	}

	manifestBytes, ok := entries["manifest.json"]
	if !ok {
		t.Fatalf("backup is missing manifest.json; entries: %v", keys(entries))
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("backup manifest is not JSON: %v", err)
	}
	if manifest["format"] == nil || manifest["schemaVersion"] == nil {
		t.Fatalf("backup manifest lacks format/schema version: %s", manifestBytes)
	}
	if _, ok := entries["payload.json"]; !ok {
		t.Fatalf("backup is missing the user data payload; entries: %v", keys(entries))
	}
}

func keys[V any](values map[string]V) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	return result
}

func TestEncryptedBackupRoundTripRestoresWholeRepository(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)

	originalLocation := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "可恢复 Skill",
		"summary":     "导出时已存在",
		"category":    "其他",
		"description": "# 可恢复 Skill\n\n第一版内容。\n",
	})
	originalID := skillIDFromLocation(t, originalLocation)
	createShareResponse := createShare(t, client, app.baseURL, csrf, originalID, 1, "7d")
	createShareBody := readResponseBody(t, createShareResponse)
	capability := regexp.MustCompile(`href="((?:http://|https://|)[^"]*/s/[A-Za-z0-9_-]+)"`).FindStringSubmatch(createShareBody)
	if len(capability) != 2 {
		t.Fatalf("captured backup did not create a share link: %s", createShareBody)
	}
	shareURL := capability[1]
	archive := exportBackup(t, client, app.baseURL, csrf, "backup-passphrase")
	if bytes.Contains(archive, []byte("可恢复 Skill")) || bytes.Contains(archive, []byte("第一版内容")) {
		t.Fatal("encrypted backup exposes plaintext Skill content")
	}

	// Change the repository after the backup: new Skill and new version.
	laterLocation := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "备份后新增",
		"summary":     "恢复时必须删除",
		"category":    "其他",
		"description": "# 备份后新增\n\n不要保留。\n",
	})
	_ = laterLocation

	// Same logged-in session must remain valid after restore.
	restore := restoreBackup(t, client, app.baseURL, csrf, archive, "backup-passphrase")
	restoreBody := readResponseBody(t, restore)
	if restore.StatusCode != http.StatusSeeOther || restore.Header.Get("Location") != "/?restored=1" {
		t.Fatalf("restore status=%d location=%q body=%s", restore.StatusCode, restore.Header.Get("Location"), restoreBody)
	}

	list := getResponse(t, client, app.baseURL+"/")
	listBody := readResponseBody(t, list)
	if list.StatusCode != http.StatusOK || !strings.Contains(listBody, "可恢复 Skill") {
		t.Fatalf("restored Skill is not visible: status=%d body=%s", list.StatusCode, listBody)
	}
	if strings.Contains(listBody, "备份后新增") {
		t.Fatalf("restore kept a Skill created after the backup: %s", listBody)
	}
	shareAfter := getResponse(t, http.DefaultClient, shareURL)
	_ = shareAfter.Body.Close()
	if shareAfter.StatusCode != http.StatusNotFound && shareAfter.StatusCode != http.StatusUnauthorized && shareAfter.StatusCode != http.StatusGone {
		t.Fatalf("restored backup kept an active old share link: status=%d", shareAfter.StatusCode)
	}
	_ = originalLocation

	// New login must still work with the deployment password; repository identity and
	// settings are not part of the restored content.
	second := httpClient(t)
	login := postLogin(t, second, app.baseURL, testAccessPassword)
	_ = login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login after restore status=%d, want 200", login.StatusCode)
	}
	_ = second
}

func TestBackupRestoreRejectsWrongPasswordAndTamperingWithoutChangingData(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "仍应保留",
		"summary":     "当前资料",
		"category":    "其他",
		"description": "# 当前资料\n",
	})
	archive := exportBackup(t, client, app.baseURL, csrf, "correct-passphrase")

	for name, args := range map[string]struct {
		archive  []byte
		password string
	}{
		"wrong password": {archive: archive, password: "wrong-passphrase"},
		"truncated":      {archive: archive[:len(archive)/2], password: "correct-passphrase"},
		"tampered byte":  {archive: flipByte(archive, len(archive)/2), password: "correct-passphrase"},
	} {
		t.Run(name, func(t *testing.T) {
			response := restoreBackup(t, client, app.baseURL, csrf, args.archive, args.password)
			body := readResponseBody(t, response)
			if response.StatusCode == http.StatusSeeOther {
				t.Fatalf("invalid restore unexpectedly succeeded: %s", body)
			}
		})
	}
	list := getResponse(t, client, app.baseURL+"/")
	body := readResponseBody(t, list)
	if list.StatusCode != http.StatusOK || !strings.Contains(body, "仍应保留") {
		t.Fatalf("failed restore changed current data: status=%d body=%s", list.StatusCode, body)
	}
}

func TestBackupManifestHasFileChecksums(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Checksum Skill",
		"summary":     "manifest proof",
		"category":    "其他",
		"description": "# Checksum Skill\n\nproof.\n",
	})
	archive := exportBackup(t, client, app.baseURL, csrf, "")
	entries := readZIPEntries(t, archive)
	var manifest struct {
		Format        string `json:"format"`
		SchemaVersion int    `json:"schemaVersion"`
		PayloadSHA256 string `json:"payloadSha256"`
		Files         []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(entries["manifest.json"], &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	sum := sha256.Sum256(entries["payload.json"])
	if manifest.Format == "" || manifest.SchemaVersion == 0 || manifest.PayloadSHA256 != hexString(sum[:]) {
		t.Fatalf("manifest does not identify format/schema/payload checksum: %+v", manifest)
	}
	if len(manifest.Files) == 0 || manifest.Files[0].SHA256 == "" || manifest.Files[0].Size <= 0 {
		t.Fatalf("manifest has no per-file checksums: %+v", manifest.Files)
	}
}

func TestBackupPreservesArchivedAndInactiveOrganizationAndBinaryFiles(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)

	// A complete imported package includes binary content, nested paths, executable mode.
	archive := makeZip(t, []zipMember{
		{name: "pack/full/SKILL.md", content: []byte("# Full package\n\nBinary and mode.\n"), mode: 0o644},
		{name: "pack/full/assets/data.bin", content: []byte{0, 1, 2, 255}, mode: 0o644},
		{name: "pack/full/tools/run.sh", content: []byte("#!/bin/sh\necho ok\n"), mode: 0o755},
	})
	scanID, candidate := scanResponse(t, client, app.baseURL, csrf, archive)
	imported := importCandidate(t, client, app.baseURL, csrf, scanID, candidate, "Full package")
	importedBody := readResponseBody(t, imported)
	if imported.StatusCode != http.StatusSeeOther {
		t.Fatalf("import status=%d body=%s", imported.StatusCode, importedBody)
	}
	location := imported.Header.Get("Location")
	skillID := skillIDFromLocation(t, location)
	_ = importedBody
	beforeDownload := getResponse(t, client, app.baseURL+location+"/download")
	beforeBytes, err := io.ReadAll(beforeDownload.Body)
	_ = beforeDownload.Body.Close()
	if err != nil || beforeDownload.StatusCode != http.StatusOK {
		t.Fatalf("read pre-backup download: status=%d err=%v", beforeDownload.StatusCode, err)
	}
	beforeEntries := readZIPEntries(t, beforeBytes)
	beforeZIP, err := zip.NewReader(bytes.NewReader(beforeBytes), int64(len(beforeBytes)))
	if err != nil {
		t.Fatalf("read pre-backup ZIP metadata: %v", err)
	}
	beforeModes := make(map[string]uint32, len(beforeZIP.File))
	for _, file := range beforeZIP.File {
		beforeModes[file.Name] = uint32(file.Mode().Perm())
	}

	// A custom category/tag that is later made inactive while no active skill uses it.
	createdCategory := postOrganizeForm(t, client, app.baseURL, "/organize/categories", csrf, url.Values{"name": {"归档分类"}})
	_ = createdCategory.Body.Close()
	move := postOrganizeForm(t, client, app.baseURL, "/skills/"+skillID+"/move", csrf, url.Values{"category": {"归档分类"}})
	_ = move.Body.Close()
	tagged := postOrganizeForm(t, client, app.baseURL, "/skills/"+skillID+"/tags", csrf, url.Values{"tags": {"历史标签,保留"}})
	_ = tagged.Body.Close()
	archived := postArchive(t, client, app.baseURL+location+"/archive", csrf, "2")
	_ = archived.Body.Close()
	if archived.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive status=%d", archived.StatusCode)
	}
	// Stop the custom tag now that the skill is archived; it remains historical.
	stopTag := postOrganizeForm(t, client, app.baseURL, "/organize/tags", csrf, url.Values{"action": {"stop"}, "name": {"保留"}})
	_ = stopTag.Body.Close()
	if stopTag.StatusCode != http.StatusSeeOther {
		t.Fatalf("stop tag status=%d", stopTag.StatusCode)
	}

	backupBytes := exportBackup(t, client, app.baseURL, csrf, "complex-passphrase")
	if restored := restoreBackup(t, client, app.baseURL, csrf, backupBytes, "complex-passphrase"); restored.StatusCode != http.StatusSeeOther {
		t.Fatalf("restore status=%d body=%s", restored.StatusCode, readResponseBody(t, restored))
	}

	// Archived content and all versions remain in the archive view.
	archivePage := getResponse(t, client, app.baseURL+"/archive")
	archiveBody := readResponseBody(t, archivePage)
	if archivePage.StatusCode != http.StatusOK || !strings.Contains(archiveBody, "Full package") {
		t.Fatalf("restored archive view lost archived skill: status=%d body=%s", archivePage.StatusCode, archiveBody)
	}
	archiveDetail := getResponse(t, client, app.baseURL+"/archive/"+skillID)
	archiveDetailBody := readResponseBody(t, archiveDetail)
	if archiveDetail.StatusCode != http.StatusOK || !strings.Contains(archiveDetailBody, "Binary and mode.") || !strings.Contains(archiveDetailBody, "归档分类") {
		t.Fatalf("restored archive detail/content lost: status=%d body=%s", archiveDetail.StatusCode, archiveDetailBody)
	}
	if versions := extractVersionNumbers(t, archiveDetailBody); len(versions) < 1 {
		t.Fatalf("restored archive lost version history: %s", archiveDetailBody)
	}

	// Unarchive, then verify live content and files survive.
	unarchive := postArchive(t, client, app.baseURL+"/archive/"+skillID+"/unarchive", csrf, "3")
	_ = unarchive.Body.Close()
	if unarchive.StatusCode != http.StatusSeeOther {
		t.Fatalf("unarchive status=%d", unarchive.StatusCode)
	}
	detail := getResponse(t, client, app.baseURL+location)
	detailBody := readResponseBody(t, detail)
	if detail.StatusCode != http.StatusOK || !strings.Contains(detailBody, "Binary and mode.") || !strings.Contains(detailBody, "保留") {
		t.Fatalf("restored live detail lost history/tags: status=%d body=%s", detail.StatusCode, detailBody)
	}
	download := getResponse(t, client, app.baseURL+location+"/download")
	downloadBytes, err := io.ReadAll(download.Body)
	_ = download.Body.Close()
	if err != nil {
		t.Fatalf("read restored download: %v", err)
	}
	if download.StatusCode != http.StatusOK {
		t.Fatalf("restored download status=%d body=%s", download.StatusCode, downloadBytes)
	}
	afterEntries := readZIPEntries(t, downloadBytes)
	for name, before := range beforeEntries {
		after, ok := afterEntries[name]
		if !ok || !bytes.Equal(before, after) {
			t.Fatalf("restored package differs at %s: present=%v", name, ok)
		}
	}
	if len(afterEntries) != len(beforeEntries) {
		t.Fatalf("restored package file count = %d, want %d", len(afterEntries), len(beforeEntries))
	}
	afterZIP, err := zip.NewReader(bytes.NewReader(downloadBytes), int64(len(downloadBytes)))
	if err != nil {
		t.Fatalf("read restored ZIP metadata: %v", err)
	}
	for _, file := range afterZIP.File {
		if beforeModes[file.Name] != uint32(file.Mode().Perm()) {
			t.Fatalf("restored mode for %s = %v, want %o", file.Name, file.Mode().Perm(), beforeModes[file.Name])
		}
	}
}

func TestRestoreFailureRollsBackWholeRepository(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name": "保留现有", "summary": "当前库", "category": "其他", "description": "# 保留现有\n",
	})
	backupBytes := exportBackup(t, client, app.baseURL, csrf, "")

	db, err := sql.Open("sqlite", app.dataDir+"/skill-web.db")
	if err != nil {
		t.Fatalf("open database for failure setup: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER reject_restore_file BEFORE INSERT ON skill_files BEGIN SELECT RAISE(ABORT, 'forced restore failure'); END;`); err != nil {
		t.Fatalf("install restore failure: %v", err)
	}
	response := restoreBackup(t, client, app.baseURL, csrf, backupBytes, "")
	body := readResponseBody(t, response)
	if response.StatusCode == http.StatusSeeOther {
		t.Fatalf("forced restore failure unexpectedly succeeded: %s", body)
	}
	list := getResponse(t, client, app.baseURL+"/")
	listBody := readResponseBody(t, list)
	if list.StatusCode != http.StatusOK || !strings.Contains(listBody, "保留现有") {
		t.Fatalf("failed restore destroyed current repository: status=%d body=%s", list.StatusCode, listBody)
	}
}

func TestBackupExcludesShareGrantsAndRestoreRevokesAllCurrentShares(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name": "分享排除测试", "summary": "备份不含分享", "category": "其他", "description": "# 分享排除测试\n",
	})
	id := skillIDFromLocation(t, location)
	first := createShare(t, client, app.baseURL, csrf, id, 1, "7d")
	firstBody := readResponseBody(t, first)
	firstURL := capabilityPathPattern.FindStringSubmatch(firstBody)
	if len(firstURL) != 2 {
		t.Fatalf("first share URL missing: %s", firstBody)
	}
	backupBytes := exportBackup(t, client, app.baseURL, csrf, "")
	payload := readZIPEntries(t, backupBytes)["payload.json"]
	if strings.Contains(string(payload), firstURL[1]) || strings.Contains(string(payload), "token_hash") {
		t.Fatalf("backup payload contains a share capability or grant: %s", payload)
	}
	// Create a second share after backup; it must also stop working after restoring.
	second := createShare(t, client, app.baseURL, csrf, id, 1, "7d")
	secondBody := readResponseBody(t, second)
	secondURL := capabilityPathPattern.FindStringSubmatch(secondBody)
	if len(secondURL) != 2 {
		t.Fatalf("second share URL missing: %s", secondBody)
	}
	restored := restoreBackup(t, client, app.baseURL, csrf, backupBytes, "")
	_ = restored.Body.Close()
	if restored.StatusCode != http.StatusSeeOther {
		t.Fatalf("restore status=%d", restored.StatusCode)
	}
	for _, target := range []string{firstURL[1], secondURL[1]} {
		response, err := http.Get(target)
		if err != nil {
			t.Fatalf("GET share after restore: %v", err)
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			t.Fatalf("share %s remained active after whole repository restore", target)
		}
	}
}

func TestBackupRejectsNewerFormatOrSchema(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name": "兼容性测试", "summary": "当前数据", "category": "其他", "description": "# 兼容性测试\n",
	})
	original := exportBackup(t, client, app.baseURL, csrf, "")
	for name, mutate := range map[string]func(map[string]any){
		"format": func(manifest map[string]any) { manifest["formatVersion"] = 999 },
		"schema": func(manifest map[string]any) { manifest["schemaVersion"] = 999 },
	} {
		t.Run(name, func(t *testing.T) {
			entries := readZIPEntries(t, original)
			var manifest map[string]any
			if err := json.Unmarshal(entries["manifest.json"], &manifest); err != nil {
				t.Fatalf("decode manifest: %v", err)
			}
			mutate(manifest)
			manifestBytes, _ := json.Marshal(manifest)
			archive := makeZip(t, []zipMember{
				{name: "manifest.json", content: manifestBytes, mode: 0o644},
				{name: "payload.json", content: entries["payload.json"], mode: 0o644},
			})
			response := restoreBackup(t, client, app.baseURL, csrf, archive, "")
			body := readResponseBody(t, response)
			if response.StatusCode == http.StatusSeeOther {
				t.Fatalf("newer %s backup was accepted: %s", name, body)
			}
		})
	}
}

func TestBackupRoutesRequireAuthenticationAndRestoreSurvivesRestart(t *testing.T) {
	dataDir := t.TempDir() + "/data"
	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name": "重启持久", "summary": "恢复后重启", "category": "其他", "description": "# 重启持久\n",
	})
	archive := exportBackup(t, client, app.baseURL, csrf, "")

	anonymous := httpClient(t)
	for _, request := range []struct{ method, path string }{{http.MethodGet, "/backup"}, {http.MethodPost, "/backup/export"}} {
		req, _ := http.NewRequest(request.method, app.baseURL+request.path, nil)
		response, err := anonymous.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", request.method, request.path, err)
		}
		_ = response.Body.Close()
		if request.method == http.MethodGet && response.StatusCode == http.StatusSeeOther && response.Header.Get("Location") == "/login" {
			continue
		}
		if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusSeeOther {
			t.Fatalf("anonymous %s %s was allowed: status=%d", request.method, request.path, response.StatusCode)
		}
	}
	restored := restoreBackup(t, client, app.baseURL, csrf, archive, "")
	_ = restored.Body.Close()
	if restored.StatusCode != http.StatusSeeOther {
		t.Fatalf("restore before restart status=%d", restored.StatusCode)
	}
	app.stop()
	second := launchApplication(t, testAccessPassword, dataDir)
	secondClient := httpClient(t)
	_ = loginForCSRF(t, secondClient, second.baseURL)
	list := getResponse(t, secondClient, second.baseURL+"/")
	body := readResponseBody(t, list)
	if list.StatusCode != http.StatusOK || !strings.Contains(body, "重启持久") {
		t.Fatalf("restored content did not survive restart: status=%d body=%s", list.StatusCode, body)
	}
}

func exportBackup(t *testing.T, client *http.Client, baseURL, csrf, password string) []byte {
	t.Helper()
	values := url.Values{"_csrf": {csrf}}
	if password != "" {
		values.Set("password", password)
	}
	response := postAdminForm(t, client, baseURL, "/backup/export", csrf, values)
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read backup export: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("export backup status=%d body=%s", response.StatusCode, body)
	}
	return body
}

func restoreBackup(t *testing.T, client *http.Client, baseURL, csrf string, archive []byte, password string) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("_csrf", csrf)
	if password != "" {
		_ = writer.WriteField("password", password)
	}
	_ = writer.WriteField("confirm", "restore")
	part, err := writer.CreateFormFile("backup", "backup.zip")
	if err != nil {
		t.Fatalf("create backup form file: %v", err)
	}
	if _, err := part.Write(archive); err != nil {
		t.Fatalf("write backup form file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close backup form: %v", err)
	}
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, baseURL+"/backup/restore", &body)
	if err != nil {
		t.Fatalf("create restore request: %v", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST /backup/restore: %v", err)
	}
	return response
}

func readZIPEntries(t *testing.T, archive []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	entries := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		entry, err := file.Open()
		if err != nil {
			t.Fatalf("open %s: %v", file.Name, err)
		}
		data, err := io.ReadAll(entry)
		_ = entry.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file.Name, err)
		}
		entries[file.Name] = data
	}
	return entries
}

func flipByte(data []byte, index int) []byte {
	result := append([]byte(nil), data...)
	if len(result) > 0 {
		result[index%len(result)] ^= 0x01
	}
	return result
}

func hexString(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(data)*2)
	for i, b := range data {
		out[i*2] = digits[b>>4]
		out[i*2+1] = digits[b&0xf]
	}
	return string(out)
}
