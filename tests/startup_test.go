package tests

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
	if !strings.Contains(string(body), "私人 Skill 仓库") {
		t.Fatalf("successful login does not show the management page; body: %s", body)
	}

	logout, err := client.PostForm(baseURL+"/logout", nil)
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

func startApplication(t *testing.T, accessPassword string) (string, string, *bytes.Buffer) {
	t.Helper()
	app := buildApplication(t)
	address := unusedAddress(t)

	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD")
	cmd.Env = append(cmd.Env, "SKILLS_LISTEN_ADDR="+address)
	cmd.Env = append(cmd.Env, "SKILLS_DATA_DIR="+filepath.Join(t.TempDir(), "data"))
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
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	baseURL := "http://" + address
	waitForServer(t, baseURL, &output)
	return baseURL, address, &output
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

func buildApplication(t *testing.T) string {
	t.Helper()
	root := repositoryRoot(t)
	name := "skill-web"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(t.TempDir(), name)

	cmd := exec.Command("go", "build", "-o", binary, "./cmd/skill-web")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOTELEMETRY=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build application: %v\n%s", err, output)
	}
	return binary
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
