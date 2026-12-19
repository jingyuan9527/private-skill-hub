package importers

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type Limits struct {
	MaxFileBytes  int64
	MaxTotalBytes int64
	MaxFiles      int
}

func DefaultLimits() Limits {
	return Limits{
		MaxFileBytes:  10 * 1024 * 1024,
		MaxTotalBytes: 50 * 1024 * 1024,
		MaxFiles:      1000,
	}
}

type File struct {
	Path string
	Data []byte
	Mode fs.FileMode
}

type Candidate struct {
	Root        string
	Name        string
	Summary     string
	Markdown    []byte
	Files       []File
	SourceKind  string
	SourceLabel string
}

type Snapshot struct {
	ID         string
	Candidates []Candidate
	Files      []File
}

var (
	ErrUnsafePackage = errors.New("unsafe skill package")
	ErrTooLarge      = errors.New("skill package is too large")
)

func ScanZIP(archivePath string, limits Limits) (Snapshot, error) {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("open zip: %w", err)
	}
	defer reader.Close()

	if limits.MaxFiles <= 0 || limits.MaxFileBytes <= 0 || limits.MaxTotalBytes <= 0 {
		return Snapshot{}, fmt.Errorf("%w: invalid limits", ErrUnsafePackage)
	}
	files := make([]File, 0)
	seen := make(map[string]struct{})
	var total int64
	var declaredTotal uint64
	for _, member := range reader.File {
		rawName := strings.ReplaceAll(member.Name, "\\", "/")
		isDirectoryEntry := strings.HasSuffix(rawName, "/")
		trimmedName := strings.TrimSuffix(rawName, "/")
		name, err := cleanMemberPath(trimmedName)
		if err != nil {
			return Snapshot{}, err
		}
		if isDirectoryEntry {
			continue
		}
		if member.FileInfo().Mode()&os.ModeSymlink != 0 {
			return Snapshot{}, fmt.Errorf("%w: symlink %q", ErrUnsafePackage, member.Name)
		}
		if member.FileInfo().IsDir() {
			continue
		}
		if !member.FileInfo().Mode().IsRegular() {
			return Snapshot{}, fmt.Errorf("%w: non-regular entry %q", ErrUnsafePackage, member.Name)
		}
		if _, exists := seen[name]; exists {
			return Snapshot{}, fmt.Errorf("%w: duplicate path %q", ErrUnsafePackage, name)
		}
		seen[name] = struct{}{}
		if len(files) >= limits.MaxFiles {
			return Snapshot{}, fmt.Errorf("%w: more than %d files", ErrTooLarge, limits.MaxFiles)
		}
		if member.UncompressedSize64 > uint64(limits.MaxFileBytes) {
			return Snapshot{}, fmt.Errorf("%w: file %q exceeds %d bytes", ErrTooLarge, name, limits.MaxFileBytes)
		}
		declaredTotal += member.UncompressedSize64
		if declaredTotal > uint64(limits.MaxTotalBytes) {
			return Snapshot{}, fmt.Errorf("%w: declared package exceeds %d bytes", ErrTooLarge, limits.MaxTotalBytes)
		}
		if member.UncompressedSize64 > uint64(limits.MaxTotalBytes) {
			return Snapshot{}, fmt.Errorf("%w: package exceeds %d bytes", ErrTooLarge, limits.MaxTotalBytes)
		}
		readerFile, err := member.Open()
		if err != nil {
			return Snapshot{}, fmt.Errorf("open zip member %q: %w", name, err)
		}
		data, readErr := readBounded(readerFile, limits.MaxFileBytes)
		_ = readerFile.Close()
		if readErr != nil {
			return Snapshot{}, readErr
		}
		total += int64(len(data))
		if total > limits.MaxTotalBytes {
			return Snapshot{}, fmt.Errorf("%w: package exceeds %d bytes", ErrTooLarge, limits.MaxTotalBytes)
		}
		files = append(files, File{Path: name, Data: data, Mode: member.FileInfo().Mode().Perm()})
	}
	if len(files) == 0 {
		return Snapshot{}, fmt.Errorf("%w: archive contains no files", ErrUnsafePackage)
	}
	snapshot, err := candidatesFromFiles(files)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.ID, err = randomID()
	if err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

func ScanDirectory(root string, limits Limits) (Snapshot, error) {
	return ScanDirectoryWithin(root, ".", limits)
}

// ScanDirectoryWithin confines both path resolution and file reads to baseRoot.
func ScanDirectoryWithin(baseRoot, requested string, limits Limits) (Snapshot, error) {
	absolute, err := filepath.Abs(baseRoot)
	if err != nil {
		return Snapshot{}, fmt.Errorf("resolve import directory: %w", err)
	}
	if limits.MaxFiles <= 0 || limits.MaxFileBytes <= 0 || limits.MaxTotalBytes <= 0 {
		return Snapshot{}, fmt.Errorf("%w: invalid limits", ErrUnsafePackage)
	}
	requested = strings.TrimSpace(filepath.ToSlash(requested))
	if requested == "" {
		requested = "."
	}
	if path.IsAbs(requested) || path.Clean(requested) != requested || requested == ".." || strings.HasPrefix(requested, "../") {
		return Snapshot{}, fmt.Errorf("%w: invalid import directory %q", ErrUnsafePackage, requested)
	}
	base, err := os.OpenRoot(absolute)
	if err != nil {
		return Snapshot{}, fmt.Errorf("open import root: %w", err)
	}
	defer base.Close()

	files := make([]File, 0)
	var total int64
	var walk func(string) error
	walk = func(relative string) error {
		info, err := base.Lstat(relative)
		if err != nil {
			return fmt.Errorf("inspect import path %q: %w", relative, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink %q", ErrUnsafePackage, relative)
		}
		if info.IsDir() {
			directory, err := base.Open(relative)
			if err != nil {
				return fmt.Errorf("open import directory %q: %w", relative, err)
			}
			entries, readErr := directory.ReadDir(-1)
			closeErr := directory.Close()
			if readErr != nil {
				return fmt.Errorf("read import directory %q: %w", relative, readErr)
			}
			if closeErr != nil {
				return closeErr
			}
			for _, entry := range entries {
				child := entry.Name()
				if relative != "." {
					child = relative + "/" + child
				}
				if err := walk(child); err != nil {
					return err
				}
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: non-regular file %q", ErrUnsafePackage, relative)
		}
		clean, err := cleanMemberPath(relative)
		if err != nil {
			return err
		}
		if info.Size() > limits.MaxFileBytes {
			return fmt.Errorf("%w: file %q exceeds %d bytes", ErrTooLarge, clean, limits.MaxFileBytes)
		}
		if len(files) >= limits.MaxFiles {
			return fmt.Errorf("%w: more than %d files", ErrTooLarge, limits.MaxFiles)
		}
		file, err := base.Open(relative)
		if err != nil {
			return fmt.Errorf("open import file %q: %w", relative, err)
		}
		data, readErr := readBounded(file, limits.MaxFileBytes)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		total += int64(len(data))
		if total > limits.MaxTotalBytes || int64(len(data)) > limits.MaxFileBytes {
			return fmt.Errorf("%w: package exceeds limits", ErrTooLarge)
		}
		files = append(files, File{Path: clean, Data: data, Mode: info.Mode().Perm()})
		return nil
	}
	err = walk(requested)
	if err != nil {
		return Snapshot{}, err
	}
	if len(files) == 0 {
		return Snapshot{}, fmt.Errorf("%w: directory contains no files", ErrUnsafePackage)
	}
	snapshot, err := candidatesFromFiles(files)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.ID, err = randomID()
	if err != nil {
		return Snapshot{}, err
	}
	return snapshot, nil
}

func candidatesFromFiles(files []File) (Snapshot, error) {
	roots := make(map[string]struct{})
	for _, file := range files {
		if path.Base(file.Path) != "SKILL.md" {
			continue
		}
		root := path.Dir(file.Path)
		if root == "." {
			root = ""
		}
		roots[root] = struct{}{}
	}
	if len(roots) == 0 {
		return Snapshot{}, fmt.Errorf("%w: no SKILL.md candidate found", ErrUnsafePackage)
	}
	orderedRoots := make([]string, 0, len(roots))
	for root := range roots {
		orderedRoots = append(orderedRoots, root)
	}
	for _, root := range orderedRoots {
		for _, other := range orderedRoots {
			if root == other || root == "" {
				continue
			}
			if other == "" || strings.HasPrefix(root, other+"/") || strings.HasPrefix(other, root+"/") {
				return Snapshot{}, fmt.Errorf("%w: overlapping nested candidates %q and %q", ErrUnsafePackage, root, other)
			}
		}
		if root == "" && otherNestedCandidate(orderedRoots, root) {
			return Snapshot{}, fmt.Errorf("%w: root and nested SKILL.md candidates overlap", ErrUnsafePackage)
		}
	}
	candidates := make([]Candidate, 0, len(roots))
	for root := range roots {
		candidate := Candidate{Root: root, Files: make([]File, 0)}
		prefix := ""
		if root != "" {
			prefix = root + "/"
		}
		for _, file := range files {
			if root != "" && !strings.HasPrefix(file.Path, prefix) {
				continue
			}
			copy := file
			copy.Path = strings.TrimPrefix(copy.Path, prefix)
			if copy.Path == "" {
				return Snapshot{}, fmt.Errorf("%w: invalid candidate path", ErrUnsafePackage)
			}
			candidate.Files = append(candidate.Files, copy)
			if copy.Path == "SKILL.md" {
				candidate.Markdown = copy.Data
			}
		}
		if candidate.Markdown == nil {
			return Snapshot{}, fmt.Errorf("%w: candidate %q has no SKILL.md", ErrUnsafePackage, root)
		}
		candidate.Name = candidateName(root, candidate.Markdown)
		candidate.Summary = candidateSummary(candidate.Markdown)
		candidates = append(candidates, candidate)
	}
	// Preserve a deterministic order for selection handles.
	sortCandidates(candidates)
	return Snapshot{Candidates: candidates, Files: files}, nil
}

// CandidatesFromFiles applies the same candidate and package validation to
// files fetched from a trusted source adapter.
func CandidatesFromFiles(files []File) (Snapshot, error) {
	return candidatesFromFiles(files)
}

func candidateName(root string, markdown []byte) string {
	name := path.Base(root)
	if name == "." || name == "/" || name == "" {
		name = "Skill"
	}
	for _, line := range strings.Split(string(markdown), "\n") {
		if strings.HasPrefix(line, "# ") && strings.TrimSpace(strings.TrimPrefix(line, "# ")) != "" {
			return strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
	}
	return name
}

func candidateSummary(markdown []byte) string {
	for _, line := range strings.Split(string(markdown), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "```") {
			if len([]rune(line)) > 500 {
				return string([]rune(line)[:500])
			}
			return line
		}
	}
	return "Imported Skill"
}

func sortCandidates(candidates []Candidate) {
	for i := 1; i < len(candidates); i++ {
		for j := i; j > 0 && candidates[j].Root < candidates[j-1].Root; j-- {
			candidates[j], candidates[j-1] = candidates[j-1], candidates[j]
		}
	}
}

func cleanMemberPath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("%w: invalid path %q", ErrUnsafePackage, name)
	}
	if path.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "/../") {
		return "", fmt.Errorf("%w: invalid path %q", ErrUnsafePackage, name)
	}
	return name, nil
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: entry exceeds %d bytes", ErrTooLarge, limit)
	}
	return data, nil
}

func randomID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate import snapshot ID: %w", err)
	}
	return hex.EncodeToString(value), nil
}

func otherNestedCandidate(roots []string, root string) bool {
	for _, other := range roots {
		if other != root {
			return true
		}
	}
	return false
}

func Digest(files []File) string {
	hash := sha256.New()
	for _, file := range files {
		hash.Write([]byte(file.Path))
		hash.Write([]byte{0})
		hash.Write(file.Data)
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}
