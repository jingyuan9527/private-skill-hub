package tests

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDeploymentHealthAndVersionEndpointsDescribeRunningBuild(t *testing.T) {
	app := buildVersionedApplication(t, "v1.2.3-test")
	running := launchBuiltApplication(t, app, testAccessPassword)

	health := get(t, running.baseURL+"/healthz", nil)
	defer health.Body.Close()
	if health.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(health.Body)
		t.Fatalf("GET /healthz status = %d, want 200; body: %s", health.StatusCode, body)
	}
	var healthPayload struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(health.Body).Decode(&healthPayload); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if healthPayload.Status != "ok" {
		t.Fatalf("health status = %q, want ok", healthPayload.Status)
	}

	version := get(t, running.baseURL+"/version", nil)
	defer version.Body.Close()
	if version.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(version.Body)
		t.Fatalf("GET /version status = %d, want 200; body: %s", version.StatusCode, body)
	}
	var versionPayload struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(version.Body).Decode(&versionPayload); err != nil {
		t.Fatalf("decode version response: %v", err)
	}
	if versionPayload.Version != "v1.2.3-test" {
		t.Fatalf("version = %q, want injected build version", versionPayload.Version)
	}
}

func TestBinaryCanProbeItsOwnHealthEndpoint(t *testing.T) {
	app := buildVersionedApplication(t, "health-probe-test")
	running := launchBuiltApplication(t, app, testAccessPassword)

	probe := exec.Command(app, "-healthcheck")
	probe.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_ACCESS_PASSWORD_FILE")
	probe.Env = append(probe.Env, "SKILLS_LISTEN_ADDR="+running.address)
	if output, err := probe.CombinedOutput(); err != nil {
		t.Fatalf("healthcheck against a running application failed: %v\n%s", err, output)
	}

	running.stop()
	failedProbe := exec.Command(app, "-healthcheck")
	failedProbe.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_ACCESS_PASSWORD_FILE")
	failedProbe.Env = append(failedProbe.Env, "SKILLS_LISTEN_ADDR="+running.address)
	if err := failedProbe.Run(); err == nil {
		t.Fatal("healthcheck succeeded after the application stopped")
	}
}

func TestBinaryCanProbeItsOwnHealthEndpointInProductionMode(t *testing.T) {
	app := buildVersionedApplication(t, "production-probe-test")
	address := unusedAddress(t)
	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_ACCESS_PASSWORD_FILE", "SKILLS_PUBLIC_BASE_URL", "SKILLS_TRUSTED_PROXIES", "SKILLS_LOCAL_HTTP")
	cmd.Env = append(cmd.Env,
		"SKILLS_LISTEN_ADDR="+address,
		"SKILLS_DATA_DIR="+filepath.Join(t.TempDir(), "data"),
		"SKILLS_ACCESS_PASSWORD="+testAccessPassword,
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
		"SKILLS_TRUSTED_PROXIES=10.0.0.10",
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	running := &runningApplication{baseURL: "http://" + address, address: address, command: cmd}
	t.Cleanup(running.stop)
	deadline := time.Now().Add(4 * time.Second)
	for {
		probe := exec.Command(app, "-healthcheck")
		probe.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD", "SKILLS_ACCESS_PASSWORD_FILE", "SKILLS_PUBLIC_BASE_URL", "SKILLS_TRUSTED_PROXIES", "SKILLS_LOCAL_HTTP")
		probe.Env = append(probe.Env, "SKILLS_LISTEN_ADDR="+address)
		output, _ := probe.CombinedOutput()
		if probe.ProcessState != nil && probe.ProcessState.ExitCode() == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("production-mode healthcheck did not reach the loopback health endpoint: %s", output)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestLoopbackHealthProbeWorksWhenOnlyTheReverseProxyIsTrusted(t *testing.T) {
	_ = buildVersionedApplication(t, "production-health-test")
	running := launchApplicationWithEnvironment(t, []string{
		"SKILLS_PUBLIC_BASE_URL=https://skills.example.test",
		"SKILLS_TRUSTED_PROXIES=10.0.0.10",
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		response := get(t, running.baseURL+"/healthz", nil)
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("loopback health endpoint status = %d, want 200", response.StatusCode)
		}
		time.Sleep(50 * time.Millisecond)
	}
	version := get(t, running.baseURL+"/version", nil)
	_ = version.Body.Close()
	if version.StatusCode != http.StatusForbidden {
		t.Fatalf("production /version from an untrusted direct client status = %d, want 403", version.StatusCode)
	}
}

func TestAccessPasswordCanComeFromAFileWithoutEnteringConfigOrData(t *testing.T) {
	bin := buildVersionedApplication(t, "file-secret-test")
	dataDir := filepath.Join(t.TempDir(), "data")
	passwordFile := filepath.Join(t.TempDir(), "access-password")
	const password = "file-provided-long-test-password"
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		t.Fatalf("write password file: %v", err)
	}

	running := launchApplicationFromFile(t, bin, passwordFile, dataDir)
	client := httpClient(t)
	response := postLogin(t, client, running.baseURL, password)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("login with password file status = %d, want 200; body: %s", response.StatusCode, body)
	}
	databaseBytes, err := os.ReadFile(filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("read persisted database: %v", err)
	}
	if string(databaseBytes) == password {
		t.Fatal("database file contains the configured access password")
	}
}
