package upgrade

import (
	"archive/tar"
	"bytes"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

const baselineRevision = "09c2e48"

func TestLegacyBinaryCannotStartFromNewerSchema(t *testing.T) {
	legacy := buildAt(t, baselineRevision, "legacy-skill-web")
	current := buildCurrent(t)
	dataDir := t.TempDir()
	legacyAddress := freeAddress(t)
	runUntilListening(t, legacy, legacyAddress, dataDir)
	if _, err := os.Stat(filepath.Join(dataDir, "skill-web.db")); err != nil {
		t.Fatalf("legacy binary did not initialize its database: %v", err)
	}
	legacyProcess := launchBinary(t, legacy, legacyAddress, dataDir)
	waitForListening(t, legacyAddress, legacyProcess)
	stopProcess(t, legacyProcess)

	upgradeAddress := freeAddress(t)
	upgrade := launchBinary(t, current, upgradeAddress, dataDir)
	waitForListening(t, upgradeAddress, upgrade)
	stopProcess(t, upgrade)

	rollbackAddress := freeAddress(t)
	output, err := runToExit(t, legacy, rollbackAddress, dataDir)
	if err == nil {
		t.Fatalf("legacy binary accepted a newer schema; output: %s", output)
	}
	if !strings.Contains(strings.ToLower(output), "newer") {
		t.Fatalf("legacy binary did not report newer schema: %s", output)
	}
	lowerOutput := strings.ToLower(output)
	if !strings.Contains(lowerOutput, "database schema") {
		t.Fatalf("legacy binary reported an unrelated newer-schema rejection: %s", output)
	}
}

func TestLegacyBackupRestoresTheOldProgramIntoACleanVolume(t *testing.T) {
	legacy := buildAt(t, baselineRevision, "legacy-skill-web")
	current := buildCurrent(t)
	oldData := t.TempDir()
	oldAddress := freeAddress(t)
	oldProcess := launchBinary(t, legacy, oldAddress, oldData)
	waitForListening(t, oldAddress, oldProcess)
	client := testClient(t)
	baseURL := "http://" + oldAddress
	login := postForm(t, client, baseURL+"/login", url.Values{"password": {"test-password"}})
	body := readBody(t, login)
	csrf := csrfFromBody(t, body)
	create := postFormWithCSRF(t, client, baseURL+"/skills", csrf, url.Values{
		"name": {"Legacy backed up Skill"}, "summary": {"old program backup"}, "category": {"其他"},
		"description": {"# Legacy backed up Skill\n\nSurvives paired restore.\n"},
	})
	_ = create.Body.Close()
	if create.StatusCode != http.StatusSeeOther {
		t.Fatalf("legacy create status=%d", create.StatusCode)
	}
	export := postFormWithCSRFHeader(t, client, baseURL+"/backup/export", csrf, url.Values{})
	backupBytes := readBody(t, export)
	_ = export.Body.Close()
	if export.StatusCode != http.StatusOK || len(backupBytes) == 0 {
		t.Fatalf("legacy export status=%d len=%d", export.StatusCode, len(backupBytes))
	}
	stopProcess(t, oldProcess)

	upgradeAddress := freeAddress(t)
	upgrade := launchBinary(t, current, upgradeAddress, oldData)
	waitForListening(t, upgradeAddress, upgrade)
	stopProcess(t, upgrade)

	cleanData := t.TempDir()
	restoredAddress := freeAddress(t)
	restoredProcess := launchBinary(t, legacy, restoredAddress, cleanData)
	waitForListening(t, restoredAddress, restoredProcess)
	restoredClient := testClient(t)
	restoreBase := "http://" + restoredAddress
	login = postForm(t, restoredClient, restoreBase+"/login", url.Values{"password": {"test-password"}})
	_ = login.Body.Close()
	// Get the CSRF token from a fresh management page after login.
	home := getRequest(t, restoredClient, restoreBase+"/")
	csrf = csrfFromBody(t, readBody(t, home))
	_ = home.Body.Close()
	restore := postBackupRestore(t, restoredClient, restoreBase, csrf, backupBytes)
	if restore.StatusCode != http.StatusSeeOther {
		body := readBody(t, restore)
		_ = restore.Body.Close()
		t.Fatalf("legacy restore status=%d body=%s", restore.StatusCode, body)
	}
	_ = restore.Body.Close()
	list := getRequest(t, restoredClient, restoreBase+"/")
	listBody := readBody(t, list)
	_ = list.Body.Close()
	if list.StatusCode != http.StatusOK || !strings.Contains(string(listBody), "Legacy backed up Skill") {
		t.Fatalf("legacy program did not run after paired backup restore: status=%d body=%s", list.StatusCode, listBody)
	}
	stopProcess(t, restoredProcess)
}

func buildAt(t *testing.T, revision, name string) string {
	t.Helper()
	root := sourceRoot(t)
	check := exec.Command("git", "cat-file", "-e", revision+"^{commit}")
	check.Dir = root
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("missing baseline git commit %q: full git history is required (checkout fetch-depth: 0 in CI); run `git fetch --unshallow` or `git fetch origin %s` before running this test: %v\n%s", revision, revision, err, output)
	}
	legacyDir := t.TempDir()
	archive := exec.Command("git", "archive", "--format=tar", revision)
	archive.Dir = root
	archiveBytes, err := archive.Output()
	if err != nil {
		t.Fatalf("archive revision %s: %v", revision, err)
	}
	if err := extractTar(t, bytes.NewReader(archiveBytes), legacyDir); err != nil {
		t.Fatalf("extract revision %s: %v", revision, err)
	}
	binary := t.TempDir() + "/" + name
	if filepath.Ext(binary) == "" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.version="+revision, "-o", binary, "./cmd/skill-web")
	build.Dir = legacyDir
	build.Env = append(build.Environ(), "GOTELEMETRY=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build revision %s: %v\n%s", revision, err, output)
	}
	return binary
}

func extractTar(t *testing.T, reader io.Reader, destination string) error {
	t.Helper()
	archive := tar.NewReader(reader)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(destination, filepath.FromSlash(header.Name))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(header.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(file, archive); err != nil {
				_ = file.Close()
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
		}
	}
}

func buildCurrent(t *testing.T) string {
	t.Helper()
	binary := t.TempDir() + "/current-skill-web"
	if filepath.Ext(binary) == "" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, "./cmd/skill-web")
	build.Dir = sourceRoot(t)
	build.Env = append(build.Environ(), "GOTELEMETRY=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build current binary: %v\n%s", err, output)
	}
	return binary
}

func sourceRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	return address
}

func runUntilListening(t *testing.T, binary, address, dataDir string) {
	t.Helper()
	process := launchBinary(t, binary, address, dataDir)
	waitForListening(t, address, process)
	stopProcess(t, process)
}

func launchBinary(t *testing.T, binary, address, dataDir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = environment(address, dataDir)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", binary, err)
	}
	return cmd
}

func waitForListening(t *testing.T, address string, process *exec.Cmd) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			_ = connection.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = process.Process.Kill()
	_, _ = process.Process.Wait()
	t.Fatalf("application did not listen at %s", address)
}

func stopProcess(t *testing.T, process *exec.Cmd) {
	t.Helper()
	if process.ProcessState == nil {
		_ = process.Process.Kill()
		_, _ = process.Process.Wait()
	}
}

func environment(address, dataDir string) []string {
	return []string{
		"SKILLS_LISTEN_ADDR=" + address,
		"SKILLS_DATA_DIR=" + dataDir,
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_ACCESS_PASSWORD=test-password",
		"PATHEXT=" + os.Getenv("PATHEXT"),
	}
}

func runToExit(t *testing.T, binary, address, dataDir string) (string, error) {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = environment(address, dataDir)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	return output.String(), err
}

func testClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func postForm(t *testing.T, client *http.Client, target string, values url.Values) *http.Response {
	t.Helper()
	response, err := client.PostForm(target, values)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	return response
}

func postFormWithCSRF(t *testing.T, client *http.Client, target, csrf string, values url.Values) *http.Response {
	t.Helper()
	values.Set("_csrf", csrf)
	return postForm(t, client, target, values)
}

func postFormWithCSRFHeader(t *testing.T, client *http.Client, target, csrf string, values url.Values) *http.Response {
	t.Helper()
	values.Set("_csrf", csrf)
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	return response
}

func readBody(t *testing.T, response *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return body
}

func csrfFromBody(t *testing.T, body []byte) string {
	t.Helper()
	match := regexp.MustCompile(`<meta name="csrf-token" content="([A-Za-z0-9_-]+)">`).FindSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("response has no CSRF token: %s", body)
	}
	return string(match[1])
}

func getRequest(t *testing.T, client *http.Client, target string) *http.Response {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return response
}

func postBackupRestore(t *testing.T, client *http.Client, baseURL, csrf string, archive []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("_csrf", csrf)
	_ = writer.WriteField("confirm", "restore")
	part, err := writer.CreateFormFile("backup", "legacy-backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, baseURL+"/backup/restore", &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("POST backup restore: %v", err)
	}
	return response
}
