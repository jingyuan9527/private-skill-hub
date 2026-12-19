package backup

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"
)

func TestDecodeRejectsManifestPayloadMismatch(t *testing.T) {
	archive, err := Build(Payload{FormatVersion: FormatVersion, SchemaVersion: 1, Files: []File{
		{SkillID: "skill-1", Version: 1, Path: "SKILL.md", Content: []byte("# hello")},
	}}, "")
	if err != nil {
		t.Fatalf("build backup: %v", err)
	}
	entries := zipEntries(t, archive)
	var manifest Manifest
	if err := json.Unmarshal(entries["manifest.json"], &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	manifest.Files[0].SHA256 = "00"
	tampered := rewriteZip(t, entries, manifest)
	if _, err := Decode(tampered, "", 99); !errors.Is(err, ErrCorruptBackup) {
		t.Fatalf("Decode tampered manifest error = %v, want ErrCorruptBackup", err)
	}
}

func TestDecodeRejectsNewerSchemaBeforeDecrypting(t *testing.T) {
	archive, err := Build(Payload{FormatVersion: FormatVersion, SchemaVersion: 8}, "password")
	if err != nil {
		t.Fatalf("build backup: %v", err)
	}
	if _, err := Decode(archive, "password", 7); !errors.Is(err, ErrNewerBackup) {
		t.Fatalf("Decode newer schema error = %v, want ErrNewerBackup", err)
	}
}

func TestEncryptedBuildDoesNotContainPlaintextAndWrongPasswordFails(t *testing.T) {
	plaintext := "# SECRET-SKILL\n\nprivate instructions\n"
	archive, err := Build(Payload{FormatVersion: FormatVersion, SchemaVersion: 1, Files: []File{
		{SkillID: "skill-1", Version: 1, Path: "SKILL.md", Content: []byte(plaintext)},
	}}, "correct-password")
	if err != nil {
		t.Fatalf("build encrypted backup: %v", err)
	}
	if bytes.Contains(archive, []byte("SECRET-SKILL")) {
		t.Fatal("encrypted archive contains plaintext")
	}
	if _, err := Decode(archive, "wrong-password", 99); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password error = %v, want ErrWrongPassword", err)
	}
	payload, err := Decode(archive, "correct-password", 99)
	if err != nil {
		t.Fatalf("decode correct password: %v", err)
	}
	if len(payload.Files) != 1 || string(payload.Files[0].Content) != plaintext {
		t.Fatalf("decoded payload lost file content: %+v", payload.Files)
	}
}

func zipEntries(t *testing.T, archive []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	result := make(map[string][]byte, len(reader.File))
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
		result[file.Name] = data
	}
	return result
}

func rewriteZip(t *testing.T, entries map[string][]byte, manifest Manifest) []byte {
	t.Helper()
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	entries["manifest.json"] = manifestBytes
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for name, data := range entries {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := file.Write(data); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close archive: %v", err)
	}
	return archive.Bytes()
}
