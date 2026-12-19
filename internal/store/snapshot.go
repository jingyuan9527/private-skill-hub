package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const internalSnapshotFormat = "private-skill-hub-internal-snapshot"

type internalSnapshotManifest struct {
	Format            string                 `json:"format"`
	FormatVersion     int                    `json:"formatVersion"`
	CreatedAt         string                 `json:"createdAt"`
	FromSchemaVersion int                    `json:"fromSchemaVersion"`
	ToSchemaVersion   int                    `json:"toSchemaVersion"`
	Database          internalSnapshotFile   `json:"database"`
	Files             []internalSnapshotFile `json:"files"`
	FilesSHA256       string                 `json:"filesSha256"`
}

type internalSnapshotFile struct {
	Path   string      `json:"path"`
	Size   int64       `json:"size"`
	SHA256 string      `json:"sha256"`
	Mode   fs.FileMode `json:"mode,omitempty"`
}

func (s *Store) createPreMigrationSnapshot(ctx context.Context, fromSchema, toSchema int) error {
	root := filepath.Join(s.dataDir, "internal-snapshots")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create internal snapshot root: %w", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return fmt.Errorf("restrict internal snapshot root: %w", err)
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("name internal snapshot: %w", err)
	}
	finalName := fmt.Sprintf("pre-migration-%d-to-%d-%s", fromSchema, toSchema, hex.EncodeToString(suffix))
	finalPath := filepath.Join(root, finalName)
	stagingPath, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return fmt.Errorf("create internal snapshot staging directory: %w", err)
	}
	completed := false
	defer func() {
		if !completed {
			_ = os.RemoveAll(stagingPath)
		}
	}()

	databasePath := filepath.Join(stagingPath, "snapshot.db")
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, databasePath); err != nil {
		return fmt.Errorf("snapshot SQLite database: %w", err)
	}
	databaseEntry, err := snapshotFileEntry(databasePath, "snapshot.db", 0)
	if err != nil {
		return fmt.Errorf("verify database snapshot: %w", err)
	}

	filesRoot := filepath.Join(stagingPath, "files")
	if err := os.Mkdir(filesRoot, 0o700); err != nil {
		return fmt.Errorf("create files snapshot: %w", err)
	}
	fileEntries, err := copyFilesSnapshot(s.filesRoot, filesRoot)
	if err != nil {
		return err
	}
	filesDigest, err := digestSnapshotFiles(fileEntries)
	if err != nil {
		return err
	}
	manifest := internalSnapshotManifest{
		Format:            internalSnapshotFormat,
		FormatVersion:     1,
		CreatedAt:         time.Now().UTC().Format(time.RFC3339Nano),
		FromSchemaVersion: fromSchema,
		ToSchemaVersion:   toSchema,
		Database:          databaseEntry,
		Files:             fileEntries,
		FilesSHA256:       filesDigest,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode internal snapshot manifest: %w", err)
	}
	manifestPath := filepath.Join(stagingPath, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestBytes, 0o600); err != nil {
		return fmt.Errorf("write internal snapshot manifest: %w", err)
	}
	// The server has not started listening yet, so no request can modify the
	// database or files tree while this point-in-time snapshot is being built.
	if err := verifyInternalSnapshot(stagingPath); err != nil {
		return err
	}
	if err := os.Rename(stagingPath, finalPath); err != nil {
		return fmt.Errorf("publish internal snapshot: %w", err)
	}
	completed = true
	return nil
}

func copyFilesSnapshot(source, destination string) ([]internalSnapshotFile, error) {
	info, err := os.Lstat(source)
	if err != nil {
		return nil, fmt.Errorf("inspect files directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("files snapshot source is not a plain directory")
	}
	entries := make([]internalSnapshotFile, 0)
	err = filepath.WalkDir(source, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, current)
		if err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect files snapshot entry %q: %w", relative, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("files snapshot refuses symlink %q", relative)
		}
		target := filepath.Join(destination, relative)
		if info.IsDir() {
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return fmt.Errorf("copy files snapshot directory %q: %w", relative, err)
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("files snapshot refuses non-regular file %q", relative)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := copySnapshotBytes(current, target, info.Mode().Perm()); err != nil {
			return fmt.Errorf("copy files snapshot entry %q: %w", relative, err)
		}
		snapshotPath := filepath.ToSlash(filepath.Join("files", relative))
		fileEntry, err := snapshotFileEntry(target, snapshotPath, info.Mode().Perm())
		if err != nil {
			return err
		}
		entries = append(entries, fileEntry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func copySnapshotBytes(source, destination string, mode fs.FileMode) error {
	reader, err := os.Open(source)
	if err != nil {
		return err
	}
	defer reader.Close()
	writer, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(writer, reader); err != nil {
		_ = writer.Close()
		return err
	}
	return writer.Close()
}

func snapshotFileEntry(path, snapshotPath string, mode fs.FileMode) (internalSnapshotFile, error) {
	file, err := os.Open(path)
	if err != nil {
		return internalSnapshotFile{}, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return internalSnapshotFile{}, err
	}
	return internalSnapshotFile{
		Path:   snapshotPath,
		Size:   size,
		SHA256: hex.EncodeToString(hash.Sum(nil)),
		Mode:   mode,
	}, nil
}

func digestSnapshotFiles(entries []internalSnapshotFile) (string, error) {
	hash := sha256.New()
	for _, entry := range entries {
		if _, err := io.WriteString(hash, entry.Path+"\x00"); err != nil {
			return "", err
		}
		if _, err := io.WriteString(hash, fmt.Sprintf("%d\x00%s\x00%s\x00", entry.Size, entry.SHA256, entry.Mode.Perm())); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func verifyInternalSnapshot(root string) error {
	manifestBytes, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		return fmt.Errorf("read internal snapshot manifest: %w", err)
	}
	var manifest internalSnapshotManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return fmt.Errorf("decode internal snapshot manifest: %w", err)
	}
	if manifest.Format != internalSnapshotFormat || manifest.FormatVersion != 1 {
		return fmt.Errorf("unsupported internal snapshot format")
	}
	if err := verifySnapshotEntry(root, manifest.Database); err != nil {
		return err
	}
	for _, entry := range manifest.Files {
		if err := verifySnapshotEntry(root, entry); err != nil {
			return err
		}
	}
	digest, err := digestSnapshotFiles(manifest.Files)
	if err != nil {
		return err
	}
	if digest != manifest.FilesSHA256 {
		return fmt.Errorf("internal snapshot files digest mismatch")
	}
	return nil
}

func verifySnapshotEntry(root string, entry internalSnapshotFile) error {
	clean := filepath.Clean(filepath.FromSlash(entry.Path))
	if clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("internal snapshot contains invalid path %q", entry.Path)
	}
	path := filepath.Join(root, clean)
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open internal snapshot entry %q: %w", entry.Path, err)
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return fmt.Errorf("hash internal snapshot entry %q: %w", entry.Path, err)
	}
	if size != entry.Size || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return fmt.Errorf("internal snapshot entry %q failed size/checksum validation", entry.Path)
	}
	return nil
}
