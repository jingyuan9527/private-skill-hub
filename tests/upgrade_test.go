package tests

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const legacyShareToken = "legacy-share-capability-token"

type snapshotManifest struct {
	Format            string         `json:"format"`
	FormatVersion     int            `json:"formatVersion"`
	FromSchemaVersion int            `json:"fromSchemaVersion"`
	ToSchemaVersion   int            `json:"toSchemaVersion"`
	Database          snapshotFile   `json:"database"`
	Files             []snapshotFile `json:"files"`
	FilesSHA256       string         `json:"filesSha256"`
}

type snapshotFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode,omitempty"`
}

func TestUpgradeFromSchema21CreatesCompleteInternalSnapshotAndPreservesData(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	createLegacySchema21DataDir(t, dataDir)
	attachment := []byte("attachment bytes that belong to the files tree\x00\x01\xff")
	filesDir := filepath.Join(dataDir, "files")
	if err := os.WriteFile(filepath.Join(filesDir, "legacy-attachment.bin"), attachment, 0o600); err != nil {
		t.Fatalf("write legacy files directory fixture: %v", err)
	}

	app := launchApplication(t, testAccessPassword, dataDir)

	snapshotDirs := findCompletedUpgradeSnapshots(t, dataDir)
	if len(snapshotDirs) != 1 {
		t.Fatalf("completed pre-migration snapshots = %d (%v), want exactly 1", len(snapshotDirs), snapshotDirs)
	}
	snapshotDir := snapshotDirs[0]
	manifest := verifySnapshotDirectory(t, snapshotDir)
	if manifest.FromSchemaVersion != 21 || manifest.ToSchemaVersion != 22 {
		t.Fatalf("snapshot schema transition = %d -> %d, want 21 -> 22", manifest.FromSchemaVersion, manifest.ToSchemaVersion)
	}

	snapshotDB, err := sql.Open("sqlite", filepath.Join(snapshotDir, "snapshot.db"))
	if err != nil {
		t.Fatalf("open database inside internal snapshot: %v", err)
	}
	defer snapshotDB.Close()
	var snapshotSchema int
	if err := snapshotDB.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&snapshotSchema); err != nil {
		t.Fatalf("read snapshot schema version: %v", err)
	}
	if snapshotSchema != 21 {
		t.Fatalf("snapshot schema version = %d, want 21", snapshotSchema)
	}
	var snapshotName string
	if err := snapshotDB.QueryRow(`SELECT name FROM skills WHERE id = 'legacy-skill'`).Scan(&snapshotName); err != nil {
		t.Fatalf("snapshot lacks pre-upgrade skill: %v", err)
	}
	if snapshotName != "Legacy upgrade fixture" {
		t.Fatalf("snapshot skill name = %q", snapshotName)
	}
	snapshotAttachment, err := os.ReadFile(filepath.Join(snapshotDir, "files", "legacy-attachment.bin"))
	if err != nil {
		t.Fatalf("read copied attachment from snapshot: %v", err)
	}
	if !bytes.Equal(snapshotAttachment, attachment) {
		t.Fatal("internal snapshot did not preserve files directory bytes")
	}

	liveDB, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open upgraded database: %v", err)
	}
	defer liveDB.Close()
	var liveSchema int
	if err := liveDB.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&liveSchema); err != nil {
		t.Fatalf("read upgraded schema version: %v", err)
	}
	if liveSchema != 22 {
		t.Fatalf("live schema version after upgrade = %d, want 22", liveSchema)
	}
	var dataFormat int
	if err := liveDB.QueryRow(`SELECT data_format FROM repository WHERE singleton = 1`).Scan(&dataFormat); err != nil {
		t.Fatalf("read upgraded data format marker: %v", err)
	}
	if dataFormat != 2 {
		t.Fatalf("upgraded data_format = %d, want 2", dataFormat)
	}

	client := httpClient(t)
	login := postLogin(t, client, app.baseURL, testAccessPassword)
	if login.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(login.Body)
		_ = login.Body.Close()
		t.Fatalf("login after upgrade status = %d, body: %s", login.StatusCode, body)
	}
	_ = login.Body.Close()

	list := getResponse(t, client, app.baseURL+"/")
	listBody := readResponseBody(t, list)
	if list.StatusCode != http.StatusOK || !strings.Contains(listBody, "Legacy upgrade fixture") {
		t.Fatalf("upgraded application lost Skill: status=%d body=%s", list.StatusCode, listBody)
	}
	detail := getResponse(t, client, app.baseURL+"/skills/legacy-skill")
	detailBody := readResponseBody(t, detail)
	if detail.StatusCode != http.StatusOK ||
		!strings.Contains(detailBody, "Legacy upgrade fixture") ||
		!strings.Contains(detailBody, "开发与工程") ||
		!strings.Contains(detailBody, "upgrade-tag") ||
		!strings.Contains(detailBody, "v1") {
		t.Fatalf("upgraded Skill lost content/category/tag/version: status=%d body=%s", detail.StatusCode, detailBody)
	}
	share := getResponse(t, http.DefaultClient, app.baseURL+"/s/"+legacyShareToken)
	shareBody := readResponseBody(t, share)
	if share.StatusCode != http.StatusOK || !strings.Contains(shareBody, "Legacy upgrade fixture") {
		t.Fatalf("upgrade lost existing fixed-version share: status=%d body=%s", share.StatusCode, shareBody)
	}
}

func TestUpgradeRefusesToStartWhenPreMigrationSnapshotCannotBeCreated(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	createLegacySchema21DataDir(t, dataDir)
	if err := os.WriteFile(filepath.Join(dataDir, "internal-snapshots"), []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("block snapshot directory creation: %v", err)
	}

	exitCode, output := runApplicationExpectingExit(t, dataDir)
	if exitCode == 0 {
		t.Fatal("application started successfully even though its pre-migration snapshot could not be created")
	}
	if !strings.Contains(strings.ToLower(output), "snapshot") {
		t.Fatalf("startup failure lacks snapshot diagnostic: %s", output)
	}
	assertSchemaAndFixtureRemain(t, dataDir, 21)
}

func TestUpgradeBetweenSchemaVersionsDoesNotListenWhenMigrationFails(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	createLegacySchema21DataDir(t, dataDir)
	if err := os.WriteFile(filepath.Join(dataDir, "files", "legacy-upgrade.txt"), []byte("must remain in the snapshot"), 0o600); err != nil {
		t.Fatalf("seed legacy files directory: %v", err)
	}
	// The new format adds repository.data_format. A conflicting column makes
	// the real SQLite migration fail after the snapshot has been taken.
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open legacy database for conflict setup: %v", err)
	}
	if _, err := db.Exec(`ALTER TABLE repository ADD COLUMN data_format INTEGER NOT NULL DEFAULT 1`); err != nil {
		_ = db.Close()
		t.Fatalf("install conflicting schema state: %v", err)
	}
	_ = db.Close()

	exitCode, output := runApplicationExpectingExit(t, dataDir)
	if exitCode == 0 {
		t.Fatal("application started successfully after its schema migration failed")
	}
	if !strings.Contains(strings.ToLower(output), "migrat") {
		t.Fatalf("startup failure lacks migration diagnostic: %s", output)
	}
	assertSchemaAndFixtureRemain(t, dataDir, 21)
	snapshotDirs := findCompletedUpgradeSnapshots(t, dataDir)
	if len(snapshotDirs) != 1 {
		t.Fatalf("failed migration did not retain one complete pre-migration snapshot: %v", snapshotDirs)
	}
	verifySnapshotDirectory(t, snapshotDirs[0])
}

func TestCurrentSchemaDoesNotTakeAnotherSnapshotOnRestart(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	first := launchApplication(t, testAccessPassword, dataDir)
	first.stop()
	if snapshots := findCompletedUpgradeSnapshots(t, dataDir); len(snapshots) != 0 {
		t.Fatalf("fresh bootstrap unexpectedly created upgrade snapshots: %v", snapshots)
	}
	second := launchApplication(t, testAccessPassword, dataDir)
	second.stop()
	if snapshots := findCompletedUpgradeSnapshots(t, dataDir); len(snapshots) != 0 {
		t.Fatalf("restart at current schema unexpectedly created upgrade snapshots: %v", snapshots)
	}
}

func TestEmptyFilesSnapshotManifestSerializesFilesAsArray(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	createLegacySchema21DataDir(t, dataDir)
	launchApplication(t, testAccessPassword, dataDir)

	snapshotDirs := findCompletedUpgradeSnapshots(t, dataDir)
	if len(snapshotDirs) != 1 {
		t.Fatalf("completed pre-migration snapshots = %d (%v), want exactly 1", len(snapshotDirs), snapshotDirs)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(snapshotDirs[0], "manifest.json"))
	if err != nil {
		t.Fatalf("read internal snapshot manifest: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(manifestBytes, &raw); err != nil {
		t.Fatalf("decode internal snapshot manifest: %v", err)
	}
	if got := strings.TrimSpace(string(raw["files"])); got != "[]" {
		t.Fatalf("empty snapshot manifest files = %s, want [] rather than null", got)
	}
}

func createLegacySchema21DataDir(t *testing.T, dataDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dataDir, "files"), 0o700); err != nil {
		t.Fatalf("create legacy data directory: %v", err)
	}
	databasePath := filepath.Join(dataDir, "skill-web.db")
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatalf("open legacy schema fixture: %v", err)
	}
	defer db.Close()
	schemaSQL, err := os.ReadFile(filepath.Join("testdata", "schema-21.sql"))
	if err != nil {
		t.Fatalf("read legacy schema fixture: %v", err)
	}
	if _, err := db.Exec(string(schemaSQL)); err != nil {
		t.Fatalf("create schema 21 fixture: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create legacy migration history: %v", err)
	}
	for version := 1; version <= 21; version++ {
		if _, err := db.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, version, "2026-01-01T00:00:00Z"); err != nil {
			t.Fatalf("record legacy migration %d: %v", version, err)
		}
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := db.Exec(`INSERT INTO repository(singleton, id, created_at, display_name) VALUES (1, 'legacy-repository', ?, 'Legacy repository')`, now); err != nil {
		t.Fatalf("seed legacy repository: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO categories(id, name, active, created_at) VALUES ('legacy-category', '开发与工程', 1, ?)`, now); err != nil {
		t.Fatalf("seed legacy category: %v", err)
	}
	markdown := []byte("# Legacy upgrade fixture\n\nExisting instructions survive upgrade.\n")
	digest := sha256.Sum256(markdown)
	if _, err := db.Exec(`INSERT INTO skills(id, name, summary, category, category_id, created_at, revision, archived_at) VALUES ('legacy-skill', 'Legacy upgrade fixture', 'Existing data', '开发与工程', 'legacy-category', ?, 1, NULL)`, now); err != nil {
		t.Fatalf("seed legacy skill: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO skill_versions(skill_id, number, created_at, source, content_digest, original_source, restored_from) VALUES ('legacy-skill', 1, ?, 'web', ?, 'web', 0)`, now, hex.EncodeToString(digest[:])); err != nil {
		t.Fatalf("seed legacy version: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO skill_files(skill_id, version_number, path, content, mode) VALUES ('legacy-skill', 1, 'SKILL.md', ?, 420)`, markdown); err != nil {
		t.Fatalf("seed legacy file: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO tags(id, name, active, created_at) VALUES ('legacy-tag', 'upgrade-tag', 1, ?)`, now); err != nil {
		t.Fatalf("seed legacy tag: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO skill_tags(skill_id, tag_id) VALUES ('legacy-skill', 'legacy-tag')`); err != nil {
		t.Fatalf("seed legacy tag relation: %v", err)
	}
	tokenHash := sha256.Sum256([]byte(legacyShareToken))
	if _, err := db.Exec(`INSERT INTO share_links(id, skill_id, version_number, token_hash, created_at, expires_at, revoked_at) VALUES ('legacy-share', 'legacy-skill', 1, ?, ?, '2099-01-01T00:00:00Z', '')`, hex.EncodeToString(tokenHash[:]), now); err != nil {
		t.Fatalf("seed legacy share: %v", err)
	}
}

func findCompletedUpgradeSnapshots(t *testing.T, dataDir string) []string {
	t.Helper()
	root := filepath.Join(dataDir, "internal-snapshots")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read internal snapshots: %v", err)
	}
	var result []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "pre-migration-") {
			result = append(result, filepath.Join(root, entry.Name()))
		}
	}
	sort.Strings(result)
	return result
}

func verifySnapshotDirectory(t *testing.T, root string) snapshotManifest {
	t.Helper()
	manifestBytes, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		t.Fatalf("read internal snapshot manifest: %v", err)
	}
	var manifest snapshotManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("decode internal snapshot manifest: %v", err)
	}
	if manifest.Format != "private-skill-hub-internal-snapshot" || manifest.FormatVersion != 1 {
		t.Fatalf("unexpected internal snapshot format: %+v", manifest)
	}
	verifySnapshotFile(t, root, manifest.Database)
	if len(manifest.Files) == 0 {
		t.Fatal("internal snapshot manifest has no files entries")
	}
	for _, file := range manifest.Files {
		verifySnapshotFile(t, root, file)
	}
	return manifest
}

func verifySnapshotFile(t *testing.T, root string, entry snapshotFile) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(entry.Path)))
	if err != nil {
		t.Fatalf("read snapshot member %q: %v", entry.Path, err)
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != entry.Size || hex.EncodeToString(sum[:]) != entry.SHA256 {
		t.Fatalf("snapshot member %q failed size/checksum verification", entry.Path)
	}
}

func runApplicationExpectingExit(t *testing.T, dataDir string) (int, string) {
	t.Helper()
	app := buildApplication(t)
	address := unusedAddress(t)
	cmd := exec.Command(app)
	cmd.Dir = t.TempDir()
	cmd.Env = environmentWithout(os.Environ(), "SKILLS_ACCESS_PASSWORD")
	cmd.Env = append(cmd.Env,
		"SKILLS_LISTEN_ADDR="+address,
		"SKILLS_DATA_DIR="+dataDir,
		"SKILLS_LOCAL_HTTP=1",
		"SKILLS_ACCESS_PASSWORD="+testAccessPassword,
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start application: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case <-exited:
	case <-time.After(8 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
		t.Fatalf("application did not exit as required; output: %s", output.String())
	}
	connection, dialErr := net.DialTimeout("tcp", address, 250*time.Millisecond)
	if dialErr == nil {
		_ = connection.Close()
		t.Fatalf("application accepted connections at %s even though startup should have failed", address)
	}
	return cmd.ProcessState.ExitCode(), output.String()
}

func assertSchemaAndFixtureRemain(t *testing.T, dataDir string, wantSchema int) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "skill-web.db"))
	if err != nil {
		t.Fatalf("open unchanged database: %v", err)
	}
	defer db.Close()
	var schema int
	if err := db.QueryRowContext(context.Background(), `SELECT MAX(version) FROM schema_migrations`).Scan(&schema); err != nil {
		t.Fatalf("read unchanged schema version: %v", err)
	}
	if schema != wantSchema {
		t.Fatalf("database schema changed to %d despite startup failure, want %d", schema, wantSchema)
	}
	var name string
	if err := db.QueryRowContext(context.Background(), `SELECT name FROM skills WHERE id = 'legacy-skill'`).Scan(&name); err != nil {
		t.Fatalf("original fixture data is missing: %v", err)
	}
	if name != "Legacy upgrade fixture" {
		t.Fatalf("original fixture changed to %q", name)
	}
}
