package tests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

const testAccessPassword = "a-test-only-long-passphrase"

func TestConfiguredApplicationServesLoginPage(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	loginURL := baseURL + "/login"
	response, err := http.Get(loginURL)
	if err != nil {
		t.Fatalf("GET %s: %v", loginURL, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read login page: %v", err)
	}

	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200; body: %s", response.StatusCode, body)
	}
	if !strings.Contains(string(body), `type="password"`) {
		t.Fatalf("login page does not contain a password form; body: %s", body)
	}
	lowerBody := strings.ToLower(string(body))
	for _, expected := range []string{`name="viewport"`, `id="password"`, `for="password"`, `/login/assets/login.css`, "skill vault"} {
		if !strings.Contains(lowerBody, expected) {
			t.Fatalf("login page lacks %q: %s", expected, body)
		}
	}

	style, err := http.Get(baseURL + "/login/assets/login.css")
	if err != nil {
		t.Fatalf("GET login stylesheet: %v", err)
	}
	defer style.Body.Close()
	if style.StatusCode != http.StatusOK || !strings.HasPrefix(style.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("login stylesheet status = %d, Content-Type = %q", style.StatusCode, style.Header.Get("Content-Type"))
	}
	styleBody, err := io.ReadAll(style.Body)
	if err != nil {
		t.Fatalf("read login stylesheet: %v", err)
	}
	if !strings.Contains(string(styleBody), "prefers-reduced-motion") || !strings.Contains(string(styleBody), "input:focus") {
		t.Fatalf("login stylesheet does not include focus and reduced-motion treatment")
	}
}

func TestLoginWithConfiguredPasswordGrantsManagementAccess(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)

	assertRedirectsToLogin(t, client, baseURL+"/")

	incorrect := postLogin(t, client, baseURL, "not-the-password")
	if incorrect.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /login with an incorrect password status = %d, want 401", incorrect.StatusCode)
	}
	_ = incorrect.Body.Close()
	assertRedirectsToLogin(t, client, baseURL+"/")

	success := postLogin(t, client, baseURL, testAccessPassword)
	defer success.Body.Close()
	if success.StatusCode != http.StatusOK {
		t.Fatalf("POST /login with the configured password status = %d, want 200", success.StatusCode)
	}
	body, err := io.ReadAll(success.Body)
	if err != nil {
		t.Fatalf("read management page: %v", err)
	}
	if !strings.Contains(string(body), "Skill Vault") || !strings.Contains(string(body), "/app/assets/") {
		t.Fatalf("successful login does not show the Skill Vault management shell; body: %s", body)
	}

	management, err := client.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET / after login: %v", err)
	}
	managementBody, err := io.ReadAll(management.Body)
	_ = management.Body.Close()
	if err != nil {
		t.Fatalf("read management page: %v", err)
	}
	logoutRequest, err := http.NewRequest(http.MethodPost, baseURL+"/logout", nil)
	if err != nil {
		t.Fatalf("create logout request: %v", err)
	}
	logoutRequest.Header.Set("X-CSRF-Token", extractCSRFToken(t, managementBody))
	logout, err := client.Do(logoutRequest)
	if err != nil {
		t.Fatalf("POST /logout: %v", err)
	}
	_ = logout.Body.Close()
	if logout.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /logout status = %d, want 303", logout.StatusCode)
	}
	assertRedirectsToLogin(t, client, baseURL+"/")
}

func TestApplicationOutputDoesNotExposeAccessPassword(t *testing.T) {
	baseURL, _, output := startApplication(t, testAccessPassword)
	client := httpClient(t)

	response := postLogin(t, client, baseURL, testAccessPassword)
	_ = response.Body.Close()
	if strings.Contains(output.String(), testAccessPassword) {
		t.Fatalf("application output exposes the configured access password: %s", output.String())
	}
}

func TestManagementWriteRequiresCSRFAndPersists(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)

	login := postLogin(t, client, baseURL, testAccessPassword)
	loginBody, err := io.ReadAll(login.Body)
	_ = login.Body.Close()
	if err != nil {
		t.Fatalf("read login response: %v", err)
	}
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body: %s", login.StatusCode, loginBody)
	}
	csrfToken := extractCSRFToken(t, loginBody)

	for _, token := range []string{"", "wrong-csrf-token"} {
		response := patchRepository(t, client, baseURL, token, "不应保存的名称")
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("PATCH /api/repository with CSRF token %q status = %d, want 403", token, response.StatusCode)
		}
	}
	unchanged := readRepository(t, client, baseURL)
	if unchanged.DisplayName == "不应保存的名称" {
		t.Fatal("repository changed despite missing or invalid CSRF token")
	}

	response := patchRepository(t, client, baseURL, csrfToken, "我的技能仓库")
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read repository update response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/repository with CSRF token status = %d, want 200; body: %s", response.StatusCode, body)
	}

	updated := readRepository(t, client, baseURL)
	if updated.DisplayName != "我的技能仓库" {
		t.Fatalf("repository display name = %q, want %q", updated.DisplayName, "我的技能仓库")
	}
}

func TestLoginAttemptsAreRateLimitedAcrossRestart(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	first := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	badPassword := "an-incorrect-secret-sentinel-4729"

	for attempt := 1; attempt <= 5; attempt++ {
		response := postLogin(t, client, first.baseURL, badPassword)
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("read failed login response: %v", err)
		}
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("failed login attempt %d status = %d, want 401; body: %s", attempt, response.StatusCode, body)
		}
		if strings.Contains(string(body), badPassword) || strings.Contains(first.output.String(), badPassword) {
			t.Fatalf("failed login attempt %d exposed the submitted password", attempt)
		}
	}

	limited := postLogin(t, client, first.baseURL, testAccessPassword)
	_ = limited.Body.Close()
	if limited.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("login immediately after five failures status = %d, want 429", limited.StatusCode)
	}
	first.stop()

	second := launchApplication(t, testAccessPassword, dataDir)
	stillLimited := postLogin(t, httpClient(t), second.baseURL, testAccessPassword)
	_ = stillLimited.Body.Close()
	if stillLimited.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("login after restarting while limited status = %d, want 429", stillLimited.StatusCode)
	}
}

func TestRepositoryPersistsAcrossRestartAndOldSessionIsRejected(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")

	first := launchApplication(t, testAccessPassword, dataDir)
	firstClient := httpClient(t)
	loginResponse := postLogin(t, firstClient, first.baseURL, testAccessPassword)
	_ = loginResponse.Body.Close()
	if loginResponse.StatusCode != http.StatusOK {
		t.Fatalf("first login status = %d, want 200", loginResponse.StatusCode)
	}
	repository := readRepository(t, firstClient, first.baseURL)
	if repository.ID == "" {
		t.Fatal("repository API returned an empty repository ID")
	}
	base, err := url.Parse(first.baseURL)
	if err != nil {
		t.Fatalf("parse application URL: %v", err)
	}
	oldCookies := firstClient.Jar.Cookies(base)
	if len(oldCookies) == 0 {
		t.Fatal("login did not issue a session cookie")
	}
	first.stop()

	if _, err := os.Stat(filepath.Join(dataDir, "skill-web.db")); err != nil {
		t.Fatalf("SQLite database was not created in the persistent data directory: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dataDir, "files")); err != nil || !info.IsDir() {
		t.Fatalf("persistent files directory was not created: %v", err)
	}

	second := launchApplication(t, testAccessPassword, dataDir)
	replayed := get(t, second.baseURL+"/api/repository", oldCookies)
	if replayed.StatusCode != http.StatusUnauthorized {
		body, _ := io.ReadAll(replayed.Body)
		_ = replayed.Body.Close()
		t.Fatalf("old session after restart status = %d, want 401; body: %s", replayed.StatusCode, body)
	}
	_ = replayed.Body.Close()

	secondClient := httpClient(t)
	loginResponse = postLogin(t, secondClient, second.baseURL, testAccessPassword)
	_ = loginResponse.Body.Close()
	if loginResponse.StatusCode != http.StatusOK {
		t.Fatalf("login after restart status = %d, want 200", loginResponse.StatusCode)
	}
	restartedRepository := readRepository(t, secondClient, second.baseURL)
	if restartedRepository.ID != repository.ID {
		t.Fatalf("repository ID after restart = %q, want %q", restartedRepository.ID, repository.ID)
	}
	if restartedRepository.CreatedAt != repository.CreatedAt {
		t.Fatalf("repository creation time after restart = %q, want %q", restartedRepository.CreatedAt, repository.CreatedAt)
	}
}

type repositoryDescription struct {
	ID          string `json:"id"`
	CreatedAt   string `json:"createdAt"`
	DisplayName string `json:"displayName"`
}

func readRepository(t *testing.T, client *http.Client, baseURL string) repositoryDescription {
	t.Helper()
	response, err := client.Get(baseURL + "/api/repository")
	if err != nil {
		t.Fatalf("GET /api/repository: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read repository response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/repository status = %d, want 200; body: %s", response.StatusCode, body)
	}
	var repository repositoryDescription
	if err := json.Unmarshal(body, &repository); err != nil {
		t.Fatalf("decode repository response %q: %v", body, err)
	}
	return repository
}

func extractCSRFToken(t *testing.T, document []byte) string {
	t.Helper()
	match := regexp.MustCompile(`<meta name="csrf-token" content="([A-Za-z0-9_-]+)">`).FindSubmatch(document)
	if len(match) != 2 {
		t.Fatalf("management document has no CSRF token: %s", document)
	}
	return string(match[1])
}

func patchRepository(t *testing.T, client *http.Client, baseURL, csrfToken, displayName string) *http.Response {
	t.Helper()
	body, err := json.Marshal(map[string]string{"displayName": displayName})
	if err != nil {
		t.Fatalf("encode repository update: %v", err)
	}
	request, err := http.NewRequest(http.MethodPatch, baseURL+"/api/repository", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("create repository update request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if csrfToken != "" {
		request.Header.Set("X-CSRF-Token", csrfToken)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("PATCH /api/repository: %v", err)
	}
	return response
}

func get(t *testing.T, target string, cookies []*http.Cookie) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create GET request: %v", err)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return response
}

func startApplication(t *testing.T, accessPassword string) (string, string, *bytes.Buffer) {
	app := launchApplication(t, accessPassword, filepath.Join(t.TempDir(), "data"))
	return app.baseURL, app.address, app.output
}

type runningApplication struct {
	baseURL string
	address string
	dataDir string
	output  *bytes.Buffer
	command *exec.Cmd
	stopped bool
}

func (app *runningApplication) stop() {
	if app.stopped {
		return
	}
	app.stopped = true
	if app.command.ProcessState == nil {
		_ = app.command.Process.Kill()
		_ = app.command.Wait()
	}
}

func launchApplication(t *testing.T, accessPassword, dataDir string) *runningApplication {
	t.Helper()
	app := buildApplication(t)
	address := unusedAddress(t)

	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD")
	cmd.Env = append(cmd.Env, "SKILLS_LISTEN_ADDR="+address)
	cmd.Env = append(cmd.Env, "SKILLS_DATA_DIR="+dataDir)
	cmd.Env = append(cmd.Env, "SKILLS_LOCAL_HTTP=1")
	if accessPassword != "" {
		cmd.Env = append(cmd.Env, "SKILLS_ACCESS_PASSWORD="+accessPassword)
	}

	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	baseURL := "http://" + address
	waitForServer(t, baseURL, &output)
	running := &runningApplication{
		baseURL: baseURL,
		address: address,
		dataDir: dataDir,
		output:  &output,
		command: cmd,
	}
	t.Cleanup(running.stop)
	return running
}

func waitForServer(t *testing.T, baseURL string, output *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(baseURL + "/login")
		if err == nil {
			_ = response.Body.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("application did not start at %s; output: %s", baseURL, output.String())
}

func httpClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("create cookie jar: %v", err)
	}
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client
}

func postLogin(t *testing.T, client *http.Client, baseURL, password string) *http.Response {
	t.Helper()
	response, err := client.PostForm(baseURL+"/login", url.Values{"password": {password}})
	if err != nil {
		t.Fatalf("POST /login: %v", err)
	}
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/app" {
		return response
	}
	_ = response.Body.Close()
	request, err := http.NewRequest(http.MethodGet, baseURL+"/app", nil)
	if err != nil {
		t.Fatalf("create login landing request: %v", err)
	}
	response, err = client.Do(request)
	if err != nil {
		t.Fatalf("GET /app after login: %v", err)
	}
	return response
}

func assertRedirectsToLogin(t *testing.T, client *http.Client, target string) {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/login" {
		t.Fatalf("GET %s status = %d, Location = %q; want 303 to /login", target, response.StatusCode, response.Header.Get("Location"))
	}
}

func TestStartupRejectsMissingAccessPassword(t *testing.T) {
	app := buildApplication(t)
	address := unusedAddress(t)

	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD")
	cmd.Env = append(cmd.Env, "SKILLS_LISTEN_ADDR="+address)

	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
	}()

	select {
	case err := <-exited:
		if err == nil {
			t.Fatalf("application exited successfully without an access password; output: %s", output.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("application remained running without an access password; output: %s", output.String())
	}

	connection, err := net.DialTimeout("tcp", address, 250*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		t.Fatalf("application accepted connections at %s without an access password", address)
	}
}

func TestProductionRequiresHTTPSAndTrustedProxy(t *testing.T) {
	for _, environment := range [][]string{
		{"SKILLS_TRUSTED_PROXIES=127.0.0.1"},
		{"SKILLS_PUBLIC_BASE_URL=https://skills.example.test"},
	} {
		exited := startApplicationWithEnvironment(t, environment)
		if exited == nil {
			t.Fatalf("application served with incomplete production configuration: %v", environment)
		}
		if *exited == nil {
			t.Fatalf("application exited successfully with incomplete production configuration: %v", environment)
		}
	}
}

func TestProxyHeadersOnlyWorkFromConfiguredProxyWithHTTPS(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
		"SKILLS_TRUSTED_PROXIES=127.0.0.1",
	})
	plain := getWithHeaders(t, app.baseURL+"/login", map[string]string{"X-Forwarded-Proto": "http"})
	_ = plain.Body.Close()
	if plain.StatusCode != http.StatusForbidden {
		t.Fatalf("HTTP forwarded by trusted proxy status = %d, want 403", plain.StatusCode)
	}
	https := getWithHeaders(t, app.baseURL+"/login", map[string]string{"X-Forwarded-Proto": "https"})
	_ = https.Body.Close()
	if https.StatusCode != http.StatusOK {
		t.Fatalf("HTTPS forwarded by trusted proxy status = %d, want 200", https.StatusCode)
	}
}

func TestSessionCookieIsSecureAndExpires(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
		"SKILLS_TRUSTED_PROXIES=127.0.0.1",
		"SKILLS_SESSION_TTL=1s",
	})
	loginURL := app.baseURL + "/login"
	request, err := http.NewRequest(http.MethodPost, loginURL, strings.NewReader(url.Values{"password": {testAccessPassword}}.Encode()))
	if err != nil {
		t.Fatalf("create login request: %v", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Forwarded-Proto", "https")
	client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("HTTPS login: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read login response: %v", err)
	}
	if response.StatusCode != http.StatusSeeOther || response.Header.Get("Location") != "/app" {
		t.Fatalf("HTTPS login status = %d, Location = %q, want 303 to /app; body: %s", response.StatusCode, response.Header.Get("Location"), body)
	}

	var session *http.Cookie
	for _, cookie := range response.Cookies() {
		if strings.HasPrefix(cookie.Name, "__Host-") {
			session = cookie
			break
		}
	}
	if session == nil {
		t.Fatalf("HTTPS login did not issue a __Host- session cookie: %v", response.Cookies())
	}
	if !session.Secure || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.Path != "/" {
		t.Fatalf("session cookie lacks required security attributes: %+v", session)
	}

	authenticated := getWithHeaders(t, app.baseURL+"/api/repository", map[string]string{
		"X-Forwarded-Proto": "https",
		"Cookie":            session.Name + "=" + session.Value,
	})
	_ = authenticated.Body.Close()
	if authenticated.StatusCode != http.StatusOK {
		t.Fatalf("new HTTPS session status = %d, want 200", authenticated.StatusCode)
	}
	time.Sleep(1300 * time.Millisecond)
	expired := getWithHeaders(t, app.baseURL+"/api/repository", map[string]string{
		"X-Forwarded-Proto": "https",
		"Cookie":            session.Name + "=" + session.Value,
	})
	_ = expired.Body.Close()
	if expired.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired HTTPS session status = %d, want 401", expired.StatusCode)
	}
}

func TestUnauthenticatedManagementRequestsAreRejected(t *testing.T) {
	baseURL, _, _ := startApplication(t, testAccessPassword)
	client := httpClient(t)

	read := get(t, baseURL+"/api/repository", nil)
	body, _ := io.ReadAll(read.Body)
	_ = read.Body.Close()
	if read.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/repository status = %d, want 401; body: %s", read.StatusCode, body)
	}
	write := patchRepository(t, client, baseURL, "", "未登录不应保存")
	_ = write.Body.Close()
	if write.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated PATCH /api/repository status = %d, want 401", write.StatusCode)
	}
}

func TestUntrustedClientCannotForgeProxyHeaders(t *testing.T) {
	app := launchApplicationWithEnvironment(t, []string{
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
		"SKILLS_TRUSTED_PROXIES=10.0.0.10",
	})
	response := getWithHeaders(t, app.baseURL+"/login", map[string]string{"X-Forwarded-Proto": "https"})
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("untrusted direct request with forged proxy header status = %d, want 403", response.StatusCode)
	}
}

func TestPersistentDataDoesNotStorePasswordOrSessionToken(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	app := launchApplication(t, testAccessPassword, dataDir)
	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	_ = login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d, want 200", login.StatusCode)
	}
	base, err := url.Parse(app.baseURL)
	if err != nil {
		t.Fatalf("parse base URL: %v", err)
	}
	cookies := client.Jar.Cookies(base)
	if len(cookies) == 0 {
		t.Fatal("login issued no session cookie")
	}
	app.stop()

	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("read data directory: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dataDir, entry.Name()))
		if err != nil {
			t.Fatalf("read persistent file %s: %v", entry.Name(), err)
		}
		if bytes.Contains(content, []byte(testAccessPassword)) {
			t.Fatalf("persistent file %s contains the configured access password", entry.Name())
		}
		for _, cookie := range cookies {
			if bytes.Contains(content, []byte(cookie.Value)) {
				t.Fatalf("persistent file %s contains a raw session token", entry.Name())
			}
		}
	}
}

func launchApplicationWithEnvironment(t *testing.T, extra []string) *runningApplication {
	t.Helper()
	app := buildApplication(t)
	address := unusedAddress(t)
	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_PUBLIC_BASE_URL", "SKILLS_TRUSTED_PROXIES", "SKILLS_LOCAL_HTTP")
	cmd.Env = append(cmd.Env,
		"SKILLS_LISTEN_ADDR="+address,
		"SKILLS_DATA_DIR="+filepath.Join(t.TempDir(), "data"),
		"SKILLS_ACCESS_PASSWORD="+testAccessPassword,
	)
	cmd.Env = append(cmd.Env, extra...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	running := &runningApplication{baseURL: "http://" + address, address: address, output: &output, command: cmd}
	t.Cleanup(running.stop)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(running.baseURL + "/login")
		if err == nil {
			_ = response.Body.Close()
			return running
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("application did not listen at %s; output: %s", running.baseURL, output.String())
	return nil
}

func getWithHeaders(t *testing.T, target string, headers map[string]string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("create GET %s: %v", target, err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return response
}

func startApplicationWithEnvironment(t *testing.T, extra []string) *error {
	t.Helper()
	app := buildApplication(t)
	address := unusedAddress(t)
	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_PUBLIC_BASE_URL", "SKILLS_TRUSTED_PROXIES", "SKILLS_LOCAL_HTTP")
	cmd.Env = append(cmd.Env,
		"SKILLS_LISTEN_ADDR="+address,
		"SKILLS_DATA_DIR="+filepath.Join(t.TempDir(), "data"),
		"SKILLS_ACCESS_PASSWORD="+testAccessPassword,
	)
	cmd.Env = append(cmd.Env, extra...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		return &err
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil
	}
}

func buildApplication(t *testing.T) string {
	return buildVersionedApplication(t, "dev")
}

func buildVersionedApplication(t *testing.T, version string) string {
	t.Helper()
	root := repositoryRoot(t)
	name := "skill-web"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)

	cmd := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", binary, "./cmd/skill-web")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOTELEMETRY=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build application: %v\n%s", err, output)
	}
	return binary
}

func launchBuiltApplication(t *testing.T, binary, accessPassword string) *runningApplication {
	t.Helper()
	address := unusedAddress(t)
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD")
	cmd.Env = append(cmd.Env, "SKILLS_LISTEN_ADDR="+address)
	cmd.Env = append(cmd.Env, "SKILLS_DATA_DIR="+filepath.Join(t.TempDir(), "data"))
	cmd.Env = append(cmd.Env, "SKILLS_LOCAL_HTTP=1")
	cmd.Env = append(cmd.Env, "SKILLS_ACCESS_PASSWORD="+accessPassword)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	baseURL := "http://" + address
	waitForServer(t, baseURL, &output)
	running := &runningApplication{baseURL: baseURL, address: address, output: &output, command: cmd}
	t.Cleanup(running.stop)
	return running
}

func launchApplicationFromFile(t *testing.T, binary, passwordFile, dataDir string) *runningApplication {
	t.Helper()
	address := unusedAddress(t)
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_ACCESS_PASSWORD_FILE")
	cmd.Env = append(cmd.Env, "SKILLS_LISTEN_ADDR="+address)
	cmd.Env = append(cmd.Env, "SKILLS_DATA_DIR="+dataDir)
	cmd.Env = append(cmd.Env, "SKILLS_LOCAL_HTTP=1")
	cmd.Env = append(cmd.Env, "SKILLS_ACCESS_PASSWORD_FILE="+passwordFile)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	baseURL := "http://" + address
	waitForServer(t, baseURL, &output)
	running := &runningApplication{baseURL: baseURL, address: address, dataDir: dataDir, output: &output, command: cmd}
	t.Cleanup(running.stop)
	return running
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate startup test")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), ".."))
}

func unusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve local address: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("release local address: %v", err)
	}
	return address
}

func environmentWithout(environment []string, names ...string) []string {
	excluded := make(map[string]struct{}, len(names))
	for _, name := range names {
		excluded[strings.ToUpper(name)] = struct{}{}
	}
	result := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if _, skip := excluded[strings.ToUpper(name)]; !skip {
			result = append(result, entry)
		}
	}
	return result
}

func Example_environmentWithout() {
	fmt.Println(environmentWithout([]string{"KEEP=yes", "SKILLS_ACCESS_PASSWORD=secret"}, "SKILLS_ACCESS_PASSWORD"))
	// Output: [KEEP=yes]
}
