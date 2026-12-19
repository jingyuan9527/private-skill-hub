package tests

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

type agentManifest struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Version int    `json:"version"`
	Files   []struct {
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"files"`
	Package struct {
		URL       string `json:"url"`
		MediaType string `json:"mediaType"`
		Size      int64  `json:"size"`
		SHA256    string `json:"sha256"`
	} `json:"package"`
}

func TestShareURLReturnsAgentManifestForThePinnedVersion(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
	})
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	location := createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Agent manifest skill",
		"summary":     "Installs from a machine-readable manifest",
		"category":    "开发与工程",
		"description": "# Agent manifest skill\n\nPinned first version.\n",
	})
	skillID := skillIDFromLocation(t, location)
	edit := postSkillEdit(t, client, app.baseURL, skillID, csrf, map[string]string{
		"name":        "Agent manifest skill",
		"summary":     "Installs from a machine-readable manifest",
		"category":    "开发与工程",
		"description": "# Agent manifest skill\n\nNewer version must not appear.\n",
	})
	_ = edit.Body.Close()

	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	capability := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capability) != 2 {
		t.Fatalf("share creation did not return a capability URL: %s", createdBody)
	}
	capabilityURL := strings.Replace(capability[1], "https://skills.example.test", app.baseURL, 1)

	request, err := http.NewRequest(http.MethodGet, capabilityURL, nil)
	if err != nil {
		t.Fatalf("create manifest request: %v", err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET JSON manifest: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manifest status = %d, want 200; body: %s", response.StatusCode, body)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("manifest Content-Type = %q, want application/json", contentType)
	}
	for name, expected := range map[string]string{
		"Cache-Control":   "no-store",
		"Referrer-Policy": "no-referrer",
	} {
		if actual := response.Header.Get(name); expected != "" && !strings.Contains(actual, expected) {
			t.Fatalf("manifest %s = %q, want it to contain %q", name, actual, expected)
		}
	}
	if robots := strings.ToLower(strings.Join(response.Header.Values("X-Robots-Tag"), ",")); !strings.Contains(robots, "noindex") {
		t.Fatalf("manifest lacks noindex guidance: %q", response.Header.Values("X-Robots-Tag"))
	}

	var manifest agentManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("decode manifest %q: %v", body, err)
	}
	if manifest.Name != "Agent manifest skill" || manifest.Summary != "Installs from a machine-readable manifest" || manifest.Version != 1 {
		t.Fatalf("manifest identifies wrong Skill/version: %+v", manifest)
	}
	if len(manifest.Files) != 1 || manifest.Files[0].Path != "SKILL.md" {
		t.Fatalf("manifest files = %+v, want only SKILL.md", manifest.Files)
	}
	markdown := []byte("# Agent manifest skill\n\nPinned first version.\n")
	markdownSum := sha256.Sum256(markdown)
	if manifest.Files[0].Size != int64(len(markdown)) || manifest.Files[0].SHA256 != hex.EncodeToString(markdownSum[:]) {
		t.Fatalf("manifest file metadata = %+v, want the pinned SKILL.md metadata", manifest.Files[0])
	}
	if manifest.Package.MediaType != "application/zip" || manifest.Package.Size <= 0 || len(manifest.Package.SHA256) != 64 {
		t.Fatalf("manifest package metadata is incomplete: %+v", manifest.Package)
	}
	_, capabilityToken, found := strings.Cut(capabilityURL, "/s/")
	if !found || capabilityToken == "" || manifest.Package.URL != "https://skills.example.test/s/"+capabilityToken+"/download" {
		t.Fatalf("manifest package URL = %q, want absolute configured public URL carrying the same capability", manifest.Package.URL)
	}
	if strings.Contains(string(body), "Newer version must not appear") {
		t.Fatalf("manifest followed a later version instead of the pinned v1: %s", body)
	}
}

func TestAgentManifestDownloadMatchesItsPackageMetadata(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
	})
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Manifest download skill",
		"summary":     "Package metadata matches download",
		"category":    "其他",
		"description": "# Manifest download\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	match := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(match) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	manifestURL := strings.Replace(match[1], "https://skills.example.test", app.baseURL, 1)
	manifest := getAgentManifest(t, manifestURL)
	downloadURL := strings.Replace(manifest.Package.URL, "https://skills.example.test", app.baseURL, 1)

	request, err := http.NewRequest(http.MethodGet, downloadURL, nil)
	if err != nil {
		t.Fatalf("create ZIP request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET manifest package: %v", err)
	}
	defer response.Body.Close()
	archiveBytes, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read manifest package: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manifest package status = %d, want 200", response.StatusCode)
	}
	sum := sha256.Sum256(archiveBytes)
	if manifest.Package.Size != int64(len(archiveBytes)) || manifest.Package.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("package metadata = %+v, actual bytes=%d sha256=%x", manifest.Package, len(archiveBytes), sum)
	}
	if !bytes.HasPrefix(archiveBytes, []byte("PK")) {
		t.Fatalf("manifest package is not a ZIP archive")
	}
}

func TestAgentManifestUsesSameAuthorizationFailuresAsHTML(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
	})
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Manifest auth skill",
		"summary":     "All representations enforce the same grant",
		"category":    "其他",
		"description": "# Manifest auth\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	capability := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capability) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	target := strings.Replace(capability[1], "https://skills.example.test", app.baseURL, 1)
	list := getBody(t, client, app.baseURL+"/skills/"+skillID+"/shares")
	shareID := regexp.MustCompile(`name="share_id" value="([^"]+)"`).FindStringSubmatch(list)
	if len(shareID) != 2 {
		t.Fatalf("share list has no revocable share id: %s", list)
	}
	revoke := postAdminForm(t, client, app.baseURL, "/skills/"+skillID+"/shares/revoke", csrf, url.Values{"share_id": {shareID[1]}})
	_ = revoke.Body.Close()
	if revoke.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke status = %d, want 303", revoke.StatusCode)
	}
	for _, accept := range []string{"text/html", "application/json"} {
		response := getWithAccept(t, target, accept)
		if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
			t.Fatalf("revoked %s representation status = %d, want 404/410", accept, response.StatusCode)
		}
		if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
			t.Errorf("revoked %s request returned a JSON manifest", accept)
		}
	}

	short := createShare(t, client, app.baseURL, csrf, skillID, 1, "1s")
	shortBody, _ := io.ReadAll(short.Body)
	_ = short.Body.Close()
	shortCapability := capabilityPathPattern.FindStringSubmatch(string(shortBody))
	if len(shortCapability) != 2 {
		t.Fatalf("missing short capability URL: %s", shortBody)
	}
	shortTarget := strings.Replace(shortCapability[1], "https://skills.example.test", app.baseURL, 1)
	time.Sleep(1200 * time.Millisecond)
	response := getWithAccept(t, shortTarget, "application/json")
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("expired JSON representation status = %d, want 404/410", response.StatusCode)
	}
}

func TestShareRepresentationHonorsAcceptPreferencesAndKeepsHTMLDefault(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Negotiated share skill",
		"summary":     "HTML by default, JSON when requested",
		"category":    "其他",
		"description": "# Negotiated share\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	capability := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capability) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}

	for _, tc := range []struct {
		accept      string
		contentType string
	}{
		{"text/html", "text/html"},
		{"application/json;q=0.9, text/html;q=0.8", "application/json"},
		{"application/json;q=0.5, text/html;q=0.9", "text/html"},
		{"application/json;q=0, */*;q=0.8", "text/html"},
		{"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", "text/html"},
	} {
		response := getWithAccept(t, capability[1], tc.accept)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("Accept %q status = %d, want 200", tc.accept, response.StatusCode)
		}
		if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, tc.contentType) {
			t.Fatalf("Accept %q Content-Type = %q, want prefix %q", tc.accept, contentType, tc.contentType)
		}
		if vary := strings.ToLower(response.Header.Get("Vary")); !strings.Contains(vary, "accept") {
			t.Fatalf("Accept %q Vary = %q, want Accept so representations do not share a cache entry", tc.accept, vary)
		}
	}

	manifest := getAgentManifest(t, capability[1])
	if !strings.HasPrefix(manifest.Package.URL, app.baseURL+"/s/") {
		t.Fatalf("local manifest package URL = %q, want absolute URL for this instance", manifest.Package.URL)
	}
}

func TestAgentManifestCannotBypassArchiveOrPermanentDelete(t *testing.T) {
	app := launchApplication(t, testAccessPassword, t.TempDir()+"/data")
	client := httpClient(t)
	csrf := loginForCSRF(t, client, app.baseURL)
	skillID := skillIDFromLocation(t, createSkillLocation(t, client, app.baseURL, csrf, map[string]string{
		"name":        "Archived manifest skill",
		"summary":     "Archive and delete must deny JSON too",
		"category":    "其他",
		"description": "# Archived manifest\n",
	}))
	created := createShare(t, client, app.baseURL, csrf, skillID, 1, "7d")
	createdBody, _ := io.ReadAll(created.Body)
	_ = created.Body.Close()
	capability := capabilityPathPattern.FindStringSubmatch(string(createdBody))
	if len(capability) != 2 {
		t.Fatalf("missing capability URL: %s", createdBody)
	}
	target := capability[1]
	if manifest := getAgentManifest(t, target); manifest.Version != 1 {
		t.Fatalf("manifest before archive version = %d, want 1", manifest.Version)
	}

	archive := postAdminForm(t, client, app.baseURL, "/skills/"+skillID+"/archive", csrf, url.Values{"revision": {"1"}})
	_ = archive.Body.Close()
	if archive.StatusCode != http.StatusSeeOther {
		t.Fatalf("archive status = %d, want 303", archive.StatusCode)
	}
	response := getWithAccept(t, target, "application/json")
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("archived JSON status = %d, want 404/410", response.StatusCode)
	}

	unarchive := postAdminForm(t, client, app.baseURL, "/archive/"+skillID+"/unarchive", csrf, url.Values{"revision": {"2"}})
	_ = unarchive.Body.Close()
	if unarchive.StatusCode != http.StatusSeeOther {
		t.Fatalf("unarchive status = %d, want 303", unarchive.StatusCode)
	}
	response = getWithAccept(t, target, "application/json")
	if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusGone {
		t.Fatalf("unarchive revived JSON status = %d, want 404/410", response.StatusCode)
	}
}

func getAgentManifest(t *testing.T, target string) agentManifest {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create manifest request: %v", err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET manifest: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read manifest response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manifest status = %d, body: %s", response.StatusCode, body)
	}
	var manifest agentManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return manifest
}

func getWithAccept(t *testing.T, target, accept string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	request.Header.Set("Accept", accept)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s with Accept %s: %v", target, accept, err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response
}
