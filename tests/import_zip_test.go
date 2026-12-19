package tests

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type zipMember struct {
	name     string
	content  []byte
	mode     fs.FileMode
	external uint32
}

func makeZip(t *testing.T, members []zipMember) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for _, member := range members {
		header := &zip.FileHeader{Name: member.name, Method: zip.Deflate}
		header.SetMode(member.mode)
		if member.external != 0 {
			header.ExternalAttrs = member.external
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("create ZIP member %q: %v", member.name, err)
		}
		if _, err := entry.Write(member.content); err != nil {
			t.Fatalf("write ZIP member %q: %v", member.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP: %v", err)
	}
	return archive.Bytes()
}

func loginClient(t *testing.T, app *runningApplication) (*http.Client, string) {
	t.Helper()
	client := httpClient(t)
	response := postLogin(t, client, app.baseURL, testAccessPassword)
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read login response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body: %s", response.StatusCode, body)
	}
	return client, extractCSRFToken(t, body)
}

func uploadZIP(t *testing.T, client *http.Client, baseURL, csrf string, archive []byte, filename string) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("_csrf", csrf); err != nil {
		t.Fatalf("write CSRF field: %v", err)
	}
	part, err := writer.CreateFormFile("archive", filename)
	if err != nil {
		t.Fatalf("create archive part: %v", err)
	}
	if _, err := part.Write(archive); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, baseURL+"/skills/import/scan", &body)
	if err != nil {
		t.Fatalf("create scan request: %v", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST /skills/import/scan: %v", err)
	}
	return response
}

func TestZIPImportScansCandidatesBeforeSaving(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "pack/hello/SKILL.md", content: []byte("# Hello\n\nImport me.\n"), mode: 0o644},
		{name: "pack/hello/reference.txt", content: []byte("reference text"), mode: 0o644},
		{name: "pack/hello/assets/data.bin", content: []byte{0, 1, 2, 255}, mode: 0o644},
		{name: "pack/hello/run.sh", content: []byte("#!/bin/sh\necho never\n"), mode: 0o755},
	})

	scan := uploadZIP(t, client, app.baseURL, csrf, archive, "pack.zip")
	defer scan.Body.Close()
	scanBody, err := io.ReadAll(scan.Body)
	if err != nil {
		t.Fatalf("read scan response: %v", err)
	}
	if scan.StatusCode != http.StatusOK {
		t.Fatalf("scan status = %d, want 200; body: %s", scan.StatusCode, scanBody)
	}
	text := string(scanBody)
	for _, expected := range []string{"pack/hello", "Hello"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("scan response does not show candidate %q: %s", expected, text)
		}
	}

	listBefore, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET / before import: %v", err)
	}
	beforeBody, _ := io.ReadAll(listBefore.Body)
	_ = listBefore.Body.Close()
	if strings.Contains(string(beforeBody), "Hello") {
		t.Fatalf("scanning saved a Skill before selection: %s", beforeBody)
	}

	importForm := strings.NewReader("_csrf=" + csrf)
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, app.baseURL+"/skills/import", importForm)
	if err != nil {
		t.Fatalf("create import request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST /skills/import without candidate: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("import without candidate status = %d, want 400", response.StatusCode)
	}
}

func importCandidate(t *testing.T, client *http.Client, baseURL, csrf, scanID, candidate, name string) *http.Response {
	t.Helper()
	form := url.Values{"_csrf": {csrf}, "scan": {scanID}, "candidate": {candidate}, "name": {name}, "category": {"开发与工程"}}
	response, err := client.PostForm(baseURL+"/skills/import", form)
	if err != nil {
		t.Fatalf("POST /skills/import: %v", err)
	}
	return response
}

func scanResponse(t *testing.T, client *http.Client, baseURL, csrf string, archive []byte) (string, string) {
	t.Helper()
	response := uploadZIP(t, client, baseURL, csrf, archive, "pack.zip")
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read scan response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("scan status = %d: %s", response.StatusCode, body)
	}
	text := string(body)
	name := regexpForValue(t, text, `name="scan" value="([^"]+)"`)
	candidate := regexpForValue(t, text, `name="candidate" value="([^"]+)"`)
	return name, candidate
}

func regexpForValue(t *testing.T, text, expression string) string {
	t.Helper()
	match := regexp.MustCompile(expression).FindStringSubmatch(text)
	if len(match) != 2 {
		t.Fatalf("could not find %q in response: %s", expression, text)
	}
	return match[1]
}

func TestSelectedZIPImportPreservesFullPackage(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "pack/demo/SKILL.md", content: []byte("# Demo\n\nUse the files.\n"), mode: 0o644},
		{name: "pack/demo/docs/指南.txt", content: []byte("中文 reference"), mode: 0o644},
		{name: "pack/demo/assets/image.bin", content: []byte{0, 1, 2, 255}, mode: 0o644},
		{name: "pack/demo/run.sh", content: []byte("#!/bin/sh\necho ok\n"), mode: 0o755},
	})
	scanID, candidate := scanResponse(t, client, app.baseURL, csrf, archive)
	response := importCandidate(t, client, app.baseURL, csrf, scanID, candidate, "Demo imported")
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("import status = %d, want 303; body: %s", response.StatusCode, body)
	}
	location := response.Header.Get("Location")

	download, err := client.Get(app.baseURL + location + "/download")
	if err != nil {
		t.Fatalf("download imported skill: %v", err)
	}
	defer download.Body.Close()
	if download.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(download.Body)
		t.Fatalf("download status = %d: %s", download.StatusCode, data)
	}
	entries := readZip(t, download)
	want := map[string][]byte{
		"docs/指南.txt":      []byte("中文 reference"),
		"assets/image.bin": {0, 1, 2, 255},
		"run.sh":           []byte("#!/bin/sh\necho ok\n"),
	}
	for suffix, expected := range want {
		found := false
		for name, data := range entries {
			if strings.HasSuffix(name, "/"+suffix) {
				found = true
				if string(data) != string(expected) {
					t.Fatalf("member %s data = %v, want %v", name, data, expected)
				}
			}
		}
		if !found {
			t.Fatalf("downloaded ZIP is missing %s: %v", suffix, entries)
		}
	}
}

func TestImportSafetyRejectsUnsafeEntriesAndLeavesNoSkill(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client, csrf := loginClient(t, app)
	unsafe := []struct {
		name string
		zip  []byte
	}{
		{"traversal", makeZip(t, []zipMember{{name: "../escape/SKILL.md", content: []byte("# Escape"), mode: 0o644}})},
		{"absolute", makeZip(t, []zipMember{{name: "/absolute/SKILL.md", content: []byte("# Absolute"), mode: 0o644}})},
		{"duplicate", makeZip(t, []zipMember{{name: "x/SKILL.md", content: []byte("# A"), mode: 0o644}, {name: "x/SKILL.md", content: []byte("# B"), mode: 0o644}})},
		{"symlink", makeZip(t, []zipMember{{name: "x/SKILL.md", content: []byte("# A"), mode: 0o644}, {name: "x/link", content: []byte("target"), mode: 0o777 | fs.ModeSymlink}})},
	}
	for _, test := range unsafe {
		t.Run(test.name, func(t *testing.T) {
			scan := uploadZIP(t, client, app.baseURL, csrf, test.zip, "unsafe.zip")
			body, _ := io.ReadAll(scan.Body)
			_ = scan.Body.Close()
			if scan.StatusCode == http.StatusOK {
				t.Fatalf("unsafe archive %s was accepted: %s", test.name, body)
			}
		})
	}
	list, err := client.Get(app.baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(list.Body)
	_ = list.Body.Close()
	if strings.Contains(string(body), "Escape") || strings.Contains(string(body), "Absolute") {
		t.Fatalf("unsafe archive left a visible skill: %s", body)
	}
}

func TestImportedExecutableModeIsPreservedOnDownload(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "demo/SKILL.md", content: []byte("# Mode\n"), mode: 0o644},
		{name: "demo/tool.sh", content: []byte("#!/bin/sh\n"), mode: 0o755},
	})
	scanID, candidate := scanResponse(t, client, app.baseURL, csrf, archive)
	response := importCandidate(t, client, app.baseURL, csrf, scanID, candidate, "Mode")
	location := response.Header.Get("Location")
	_ = response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("import status = %d, want 303", response.StatusCode)
	}
	download, err := client.Get(app.baseURL + location + "/download")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer download.Body.Close()
	modes := readZipModes(t, download)
	sawMode := false
	for name, mode := range modes {
		if strings.HasSuffix(name, "/tool.sh") && mode.Perm()&0o111 != 0 {
			sawMode = true
		}
	}
	if !sawMode {
		t.Fatalf("executable attachment mode was not preserved: %v", modes)
	}
}

func readZipModes(t *testing.T, response *http.Response) map[string]fs.FileMode {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read ZIP response: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("decode ZIP response: %v", err)
	}
	modes := make(map[string]fs.FileMode, len(archive.File))
	for _, file := range archive.File {
		modes[file.Name] = file.Mode()
	}
	return modes
}

func TestImportLimitsAreEnforcedBeforeSaving(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_IMPORT_MAX_FILE_BYTES=8",
		"SKILLS_IMPORT_MAX_TOTAL_BYTES=64",
		"SKILLS_IMPORT_MAX_FILES=2",
	})
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "x/SKILL.md", content: []byte("# Limit\n"), mode: 0o644},
		{name: "x/large.txt", content: []byte("123456789"), mode: 0o644},
	})
	response := uploadZIP(t, client, app.baseURL, csrf, archive, "large.zip")
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatalf("oversized archive was accepted: %s", body)
	}
}

func TestImportFileCountLimitIsEnforcedBeforeSaving(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_IMPORT_MAX_FILES=2",
	})
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "x/SKILL.md", content: []byte("# Count\n"), mode: 0o644},
		{name: "x/a.txt", content: []byte("a"), mode: 0o644},
		{name: "x/b.txt", content: []byte("b"), mode: 0o644},
	})
	response := uploadZIP(t, client, app.baseURL, csrf, archive, "count.zip")
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatalf("over-file-count archive was accepted: %s", body)
	}
}

func TestDuplicateNameRequiresAdminChoice(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "one/SKILL.md", content: []byte("# Duplicate\n\nFirst.\n"), mode: 0o644},
	})
	scanID, candidate := scanResponse(t, client, app.baseURL, csrf, archive)
	first := importCandidate(t, client, app.baseURL, csrf, scanID, candidate, "Duplicate")
	_ = first.Body.Close()
	if first.StatusCode != http.StatusSeeOther {
		t.Fatalf("first import status = %d, want 303", first.StatusCode)
	}

	secondScan, secondCandidate := scanResponse(t, client, app.baseURL, csrf, archive)
	second := importCandidate(t, client, app.baseURL, csrf, secondScan, secondCandidate, "Duplicate")
	body, _ := io.ReadAll(second.Body)
	_ = second.Body.Close()
	if second.StatusCode != http.StatusOK {
		t.Fatalf("duplicate import status = %d, want 200 choice page; body: %s", second.StatusCode, body)
	}
	text := string(body)
	if !strings.Contains(text, "新增独立 Skill") || !strings.Contains(text, "追加为版本") {
		t.Fatalf("duplicate choice page is incomplete: %s", text)
	}
	if !strings.Contains(text, `name="mode" value="new"`) || !strings.Contains(text, `name="mode" value="version"`) {
		t.Fatalf("duplicate choice page does not expose both choices: %s", text)
	}
	form := url.Values{"_csrf": {csrf}, "scan": {secondScan}, "candidate": {secondCandidate}, "name": {"Duplicate"}, "mode": {"new"}}
	chosen, err := client.PostForm(app.baseURL+"/skills/import", form)
	if err != nil {
		t.Fatalf("POST duplicate choice: %v", err)
	}
	_ = chosen.Body.Close()
	if chosen.StatusCode != http.StatusSeeOther {
		t.Fatalf("explicit new choice status = %d, want 303", chosen.StatusCode)
	}
	thirdScan, thirdCandidate := scanResponse(t, client, app.baseURL, csrf, archive)
	third := importCandidate(t, client, app.baseURL, csrf, thirdScan, thirdCandidate, "Duplicate")
	_ = third.Body.Close()
	if third.StatusCode != http.StatusOK {
		t.Fatalf("third duplicate should still ask for choice, status = %d", third.StatusCode)
	}
	// Extract the existing Skill id from the first import's redirect.
	firstLocation := first.Header.Get("Location")
	existingID := strings.TrimPrefix(firstLocation, "/skills/")
	form = url.Values{"_csrf": {csrf}, "scan": {thirdScan}, "candidate": {thirdCandidate}, "name": {"Duplicate"}, "mode": {"version"}, "existing": {existingID}}
	versioned, err := client.PostForm(app.baseURL+"/skills/import", form)
	if err != nil {
		t.Fatalf("POST version choice: %v", err)
	}
	_ = versioned.Body.Close()
	if versioned.StatusCode != http.StatusSeeOther {
		t.Fatalf("explicit version choice status = %d, want 303", versioned.StatusCode)
	}
	detail, err := client.Get(app.baseURL + "/skills/" + existingID)
	if err != nil {
		t.Fatalf("GET skill after appended import: %v", err)
	}
	detailBody, _ := io.ReadAll(detail.Body)
	_ = detail.Body.Close()
	if detail.StatusCode != http.StatusOK || !strings.Contains(string(detailBody), "v2") {
		t.Fatalf("appended import did not create version two: status=%d body=%s", detail.StatusCode, detailBody)
	}
}

func TestConfiguredLocalDirectoryImportScansAndImports(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "local", "dir-skill")
	if err := os.MkdirAll(filepath.Join(skillDir, "assets"), 0o755); err != nil {
		t.Fatalf("create import fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# Local skill\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "assets", "thing.bin"), []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatalf("write attachment: %v", err)
	}
	app := launchApplicationWithEnvironment(t, []string{"SKILLS_LOCAL_HTTP=1", "SKILLS_IMPORT_ROOT=" + root})
	client, csrf := loginClient(t, app)
	response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{"_csrf": {csrf}, "directory": {"local"}})
	if err != nil {
		t.Fatalf("POST directory scan: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("directory scan status = %d: %s", response.StatusCode, body)
	}
	if !strings.Contains(string(body), "dir-skill") {
		t.Fatalf("directory scan did not list candidate: %s", body)
	}
	scanID := regexpForValue(t, string(body), `name="scan" value="([^"]+)"`)
	candidate := regexpForValue(t, string(body), `name="candidate" value="([^"]+)"`)
	created := importCandidate(t, client, app.baseURL, csrf, scanID, candidate, "Local skill")
	_ = created.Body.Close()
	if created.StatusCode != http.StatusSeeOther {
		t.Fatalf("import local directory status = %d, want 303", created.StatusCode)
	}
}

func TestNestedCandidatesAreRejectedAsAmbiguous(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client, csrf := loginClient(t, app)
	archive := makeZip(t, []zipMember{
		{name: "pack/SKILL.md", content: []byte("# Outer\n"), mode: 0o644},
		{name: "pack/child/SKILL.md", content: []byte("# Inner\n"), mode: 0o644},
		{name: "pack/child/private.txt", content: []byte("child only"), mode: 0o644},
	})
	response := uploadZIP(t, client, app.baseURL, csrf, archive, "nested.zip")
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatalf("ambiguous nested candidates were accepted: %s", body)
	}
}

func TestConfiguredLocalDirectoryCannotReadOutsideRootViaSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("# Outside\n"), 0o644); err != nil {
		t.Fatalf("create outside file: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlink unavailable on this platform: %v", err)
	}
	app := launchApplicationWithEnvironment(t, []string{"SKILLS_LOCAL_HTTP=1", "SKILLS_IMPORT_ROOT=" + root})
	client, csrf := loginClient(t, app)
	response, err := client.PostForm(app.baseURL+"/skills/import/scan", url.Values{"_csrf": {csrf}, "directory": {"escape"}})
	if err != nil {
		t.Fatalf("POST directory scan: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK && strings.Contains(string(body), "Outside") {
		t.Fatalf("directory scan followed a symlink outside import root: %s", body)
	}
}
