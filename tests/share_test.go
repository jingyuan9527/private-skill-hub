package tests

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var capabilityPathPattern = regexp.MustCompile(`href="((?:http://|https://|)[^"]*/s/[A-Za-z0-9_-]+)"`)

func TestCreatingShareLinkFixesVersionAndBrowserCanReadInstallPage(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Share browser skill",
		"summary":     "A first version to share",
		"category":    "开发与工程",
		"description": "# Share browser skill\n\nFirst instructions.\n",
	}))
	firstVersion := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"name":        "Share browser skill",
		"summary":     "A first version to share",
		"category":    "开发与工程",
		"description": "# Share browser skill\n\nSecond instructions.\n",
	})
	_ = firstVersion.Body.Close()

	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	if created.StatusCode != http.StatusOK {
		t.Fatalf("POST share status = %d, want 200 with one-time capability", created.StatusCode)
	}
	capabilityURL := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capabilityURL) != 2 {
		t.Fatalf("share creation response does not expose a one-time capability URL: %s", createdBody)
	}
	adminList := getBody(t, client, app.baseURL+"/skills/"+skillID+"/shares")
	if capabilityPathPattern.MatchString(adminList) {
		t.Fatalf("share list must not echo a raw capability URL: %s", adminList)
	}

	page := getBody(t, http.DefaultClient, capabilityURL[1])
	for _, expected := range []string{
		"Share browser skill",
		"v1",
		"First instructions.",
		"SKILL.md",
		"application/zip",
	} {
		if !strings.Contains(page, expected) {
			t.Fatalf("install page does not contain %q: %s", expected, page)
		}
	}
}

func TestReadOnlyShareExposesOnlySelectedVersionAndMatchesZIPDigest(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Pinned share skill",
		"summary":     "Pinned content",
		"category":    "其他",
		"description": "# Pinned share skill\n\nOriginal share body.\n",
	}))
	edit := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"name":        "Pinned share skill",
		"summary":     "Pinned content",
		"category":    "其他",
		"description": "# Pinned share skill\n\nNewer content must not appear.\n",
	})
	_ = edit.Body.Close()
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}

	clientNoJar := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	pageResponse, err := clientNoJar.Get(match[1])
	if err != nil {
		t.Fatalf("read shared page: %v", err)
	}
	pageBody, err := io.ReadAll(pageResponse.Body)
	_ = pageResponse.Body.Close()
	if err != nil {
		t.Fatalf("read shared page body: %v", err)
	}
	if strings.Contains(string(pageBody), "Newer content must not appear") || !strings.Contains(string(pageBody), "Original share body") {
		t.Fatalf("shared page did not stay pinned to v1: %s", pageBody)
	}

	zipURL := regexp.MustCompile(`href="((?:http://|https://|)[^"]*/s/[A-Za-z0-9_-]+/download)"`).FindStringSubmatch(string(pageBody))
	if len(zipURL) != 2 {
		t.Fatalf("shared page has no fixed-version ZIP address: %s", pageBody)
	}
	zipTarget := zipURL[1]
	if strings.HasPrefix(zipTarget, "/") {
		zipTarget = app.baseURL + zipTarget
	}
	response, err := clientNoJar.Get(zipTarget)
	if err != nil {
		t.Fatalf("download shared ZIP: %v", err)
	}
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/zip") {
		t.Fatalf("shared ZIP status=%d content-type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	archiveBytes, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	reader, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		t.Fatalf("shared download is not a ZIP: %v", err)
	}
	var payload []byte
	for _, entry := range reader.File {
		if strings.HasSuffix(entry.Name, "/SKILL.md") {
			file, err := entry.Open()
			if err != nil {
				t.Fatalf("open shared SKILL.md: %v", err)
			}
			payload, err = io.ReadAll(file)
			_ = file.Close()
			if err != nil {
				t.Fatalf("read shared SKILL.md: %v", err)
			}
		}
	}
	if string(payload) != "# Pinned share skill\n\nOriginal share body.\n" {
		t.Fatalf("shared ZIP contains %q instead of pinned v1", payload)
	}
	sum := sha256.Sum256(archiveBytes)
	if !strings.Contains(string(pageBody), hex.EncodeToString(sum[:])) {
		t.Fatalf("install page does not show the ZIP digest %x", sum[:])
	}
}

func TestShareRequiresAuthenticationAndCSRF(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Protected share skill",
		"summary":     "Protected",
		"category":    "其他",
		"description": "# Protected\n",
	}))
	response, err := http.PostForm(app.baseURL+"/skills/"+skillID+"/shares", url.Values{
		"version": {"1"}, "expires_in": {"7d"}, "_csrf": {csrf},
	})
	if err != nil {
		t.Fatalf("anonymous share POST: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous share POST status = %d, want 401", response.StatusCode)
	}
	missing := createShare(t, client, app.baseURL, "", skillID, 1, "7d")
	_ = missing.Body.Close()
	if missing.StatusCode != http.StatusForbidden {
		t.Fatalf("share POST without CSRF status = %d, want 403", missing.StatusCode)
	}
}

func TestShareExpiryDefaultsAndRejectsOverLongLifetime(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Expiry skill",
		"summary":     "Expiry test",
		"category":    "其他",
		"description": "# Expiry\n",
	}))
	tooLong := createShare(t, client, app.baseURL, csrf, skillID, 1, "91d")
	_ = tooLong.Body.Close()
	if tooLong.StatusCode != http.StatusBadRequest {
		t.Fatalf("share lifetime over 90 days status = %d, want 400", tooLong.StatusCode)
	}
	defaultLifetime := createShare(t, client, app.baseURL, csrf, skillID, 1, "")
	_ = defaultLifetime.Body.Close()
	if defaultLifetime.StatusCode != http.StatusOK {
		t.Fatalf("share with default lifetime status = %d, want 200", defaultLifetime.StatusCode)
	}
}

func TestRevokingAndArchivingAReadOnlyShareStopsAllAccess(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Revoke share skill",
		"summary":     "Revoke test",
		"category":    "其他",
		"description": "# Revoke\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	list := getBody(t, client, app.baseURL+"/skills/"+skillID+"/shares")
	shareID := regexp.MustCompile(`name="share_id" value="([^"]+)"`).FindStringSubmatch(list)
	if len(shareID) != 2 {
		t.Fatalf("share list has no revocable share id: %s", list)
	}
	revokeResponse := postAdminForm(t, client, app.baseURL, "/skills/"+skillID+"/shares/revoke", csrf, url.Values{"share_id": {shareID[1]}})
	_ = revokeResponse.Body.Close()
	if revokeResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke status = %d, want 303", revokeResponse.StatusCode)
	}
	response, err := http.Get(match[1])
	if err != nil {
		t.Fatalf("GET revoked share: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("revoked share status = %d, want 404/410", response.StatusCode)
	}

	second := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	secondBody, _ := io.ReadAll(second.Body)
	_ = second.Body.Close()
	secondMatch := capabilityPathPattern.FindStringSubmatch(string(secondBody))
	if len(secondMatch) != 2 {
		t.Fatalf("missing second capability URL: %s", secondBody)
	}
	archive := postAdminForm(t, client, app.baseURL, "/skills/"+skillID+"/archive", csrf, url.Values{"revision": {"1"}})
	_ = archive.Body.Close()
	response, err = http.Get(secondMatch[1])
	if err != nil {
		t.Fatalf("GET archived share: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("archived share status = %d, want 404/410", response.StatusCode)
	}
}

func TestUnarchiveNeverRevivesArchivedShareLink(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Unarchive share skill",
		"summary":     "Unarchive must not resurrect old capability",
		"category":    "其他",
		"description": "# Unarchive\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	capability := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capability) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	archive := postAdminForm(t, client, app.baseURL, "/skills/"+skillID+"/archive", csrf, url.Values{"revision": {"1"}})
	_ = archive.Body.Close()
	if archive.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive status = %d, want 303", archive.StatusCode)
	}
	unarchive := postAdminForm(t, client, app.baseURL, "/archive/"+skillID+"/unarchive", csrf, url.Values{"revision": {"2"}})
	_ = unarchive.Body.Close()
	if unarchive.StatusCode != http.StatusSeeOther {
		t.Fatalf("unarchive status = %d, want 303", unarchive.StatusCode)
	}
	response, err := http.Get(capability[1])
	if err != nil {
		t.Fatalf("GET resurrected share: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("unarchive revived revoked share status = %d, want 404/410", response.StatusCode)
	}
}

func TestExpiredShareCannotReadHTMLDownloadOrJSONLikePaths(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{"SKILLS_LOCAL_HTTP=1", "SKILLS_PUBLIC_BASE_URL=http://example.test"})
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Expiry enforcement skill",
		"summary":     "Short-lived link",
		"category":    "其他",
		"description": "# Expiry\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "1s")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	time.Sleep(1200 * time.Millisecond)
	capabilityTarget := strings.Replace(match[1], "http://example.test", app.baseURL, 1)
	if !strings.HasPrefix(capabilityTarget, "http://") {
		capabilityTarget = app.baseURL + capabilityTarget
	}
	for _, suffix := range []string{"", "/download"} {
		response, err := http.Get(capabilityTarget + suffix)
		if err != nil {
			t.Fatalf("GET expired share suffix %q: %v", suffix, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
			t.Fatalf("expired share suffix %q status = %d, want 404/410", suffix, response.StatusCode)
		}
	}
}

func TestUnknownCapabilityDoesNotRevealAnyShareContent(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Enumeration protection skill",
		"summary":     "Should not be discoverable",
		"category":    "其他",
		"description": "# Secret instructions that must not be exposed.\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	valid := strings.TrimRight(match[1], "/")
	base := valid[:strings.LastIndex(valid, "/")]
	for _, candidate := range []string{base + "/x", base + "/invalid", base + "/download/x"} {
		response, err := http.Get(candidate)
		if err != nil {
			t.Fatalf("GET unknown capability %s: %v", candidate, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown capability %s status = %d, want 404", candidate, response.StatusCode)
		}
		if strings.Contains(string(body), "Secret instructions") || strings.Contains(string(body), skillID) {
			t.Fatalf("unknown capability %s disclosed share content: %s", candidate, body)
		}
	}
}

func TestShareTokenIsNotStoredRawInSQLiteOrApplicationOutput(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Share token storage skill",
		"summary":     "Storage test",
		"category":    "其他",
		"description": "# Storage\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	parts := strings.Split(strings.TrimRight(match[1], "/"), "/")
	token := parts[len(parts)-1]
	if token == "" {
		t.Fatalf("capability token is empty")
	}
	if strings.Contains(app.output.String(), token) {
		t.Fatalf("application output leaked raw share token: %s", app.output.String())
	}
	dbPath := filepath.Join(app.dataDir, "skill-web.db")
	contents, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read SQLite database: %v", err)
	}
	if bytes.Contains(contents, []byte(token)) {
		t.Fatalf("SQLite database stores raw share token %q", token)
	}
}

func TestDeletingArchivedSkillAlsoKillsShareAccess(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Delete shared skill",
		"summary":     "Delete removes shares",
		"category":    "其他",
		"description": "# Delete shared\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	capability := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capability) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	archive := postAdminForm(t, client, app.baseURL, "/skills/"+skillID+"/archive", csrf, url.Values{"revision": {"1"}})
	_ = archive.Body.Close()
	deleteResponse := postAdminForm(t, client, app.baseURL, "/archive/"+skillID+"/delete", csrf, url.Values{"confirm": {"DELETE"}})
	_ = deleteResponse.Body.Close()
	if deleteResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf("permanent delete status = %d, want 303", deleteResponse.StatusCode)
	}
	response, err := http.Get(capability[1])
	if err != nil {
		t.Fatalf("GET deleted share: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("deleted share status = %d, want 404/410", response.StatusCode)
	}
}

func TestShareHTMLIsSafeAndDoesNotLeakCapabilityInHeaders(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Safe share skill",
		"summary":     "Safe share",
		"category":    "其他",
		"description": "# Safe\n\n<script>alert(1)</script>\n<img src=\"https://external.invalid/x\">\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	response, err := http.Get(match[1])
	if err != nil {
		t.Fatalf("GET safe share: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	lower := strings.ToLower(string(body))
	for _, forbidden := range []string{"<script", "<img", "src=\"https://external.invalid"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("share HTML contains unsafe content %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(lower, "x-robots-tag") && !strings.Contains(strings.ToLower(strings.Join(response.Header.Values("X-Robots-Tag"), ",")), "noindex") {
		t.Fatalf("share response lacks noindex guidance")
	}
	for name, values := range response.Header {
		if strings.Contains(strings.ToLower(name), "location") || strings.Contains(strings.ToLower(name), "referer") {
			for _, value := range values {
				if strings.Contains(value, strings.TrimPrefix(match[1], strings.TrimPrefix(match[1], "http://")[:0])) {
					t.Fatalf("response header %s leaks capability: %v", name, values)
				}
			}
		}
	}
}

func createShare(t *testing.T, client *http.Client, baseURL, csrf, skillID string, version int, lifetime string) *http.Response {
	t.Helper()
	values := url.Values{"version": {strconvItoa(version)}, "_csrf": {csrf}}
	if lifetime != "" {
		values.Set("expires_in", lifetime)
	}
	request, err := http.NewRequest(http.MethodPost, baseURL+"/skills/"+skillID+"/shares", strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("create share request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST share: %v", err)
	}
	return response
}

func getBody(t *testing.T, client *http.Client, target string) string {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}
	return string(body)
}

func strconvItoa(value int) string {
	return fmt.Sprintf("%d", value)
}

func skillIDFromLocation(t *testing.T, location string) string {
	t.Helper()
	if !skillPathPattern.MatchString(location) {
		t.Fatalf("location %q is not a Skill detail path", location)
	}
	return strings.TrimPrefix(location, "/skills/")
}

func postAdminForm(t *testing.T, client *http.Client, baseURL, path, csrf string, values url.Values) *http.Response {
	t.Helper()
	if csrf != "" {
		values.Set("_csrf", csrf)
	}
	request, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("create POST %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return response
}
