package backup

import (
	"archive/zip"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"
)

const (
	Format         = "private-skill-hub-backup"
	FormatVersion  = 1
	payloadJSON    = "payload.json"
	payloadBin     = "payload.bin"
	kdfIterations  = 200000
	saltSize       = 16
	nonceSize      = 12
	keySize        = 32
	maxArchiveData = 256 << 20
)

var (
	ErrInvalidBackup = errors.New("invalid backup")
	ErrNewerBackup   = errors.New("backup is newer than this application")
	ErrWrongPassword = errors.New("invalid backup password")
	ErrCorruptBackup = errors.New("backup integrity check failed")
)

type Payload struct {
	Format        string     `json:"format"`
	FormatVersion int        `json:"formatVersion"`
	SchemaVersion int        `json:"schemaVersion"`
	CreatedAt     string     `json:"createdAt"`
	Categories    []Category `json:"categories"`
	Tags          []Tag      `json:"tags"`
	Skills        []Skill    `json:"skills"`
	Versions      []Version  `json:"versions"`
	Files         []File     `json:"files"`
	SkillTags     []SkillTag `json:"skillTags"`
}

type Category struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Active    bool   `json:"active"`
	CreatedAt string `json:"createdAt"`
}

type Tag struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Active    bool   `json:"active"`
	CreatedAt string `json:"createdAt"`
}

type Skill struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Summary    string `json:"summary"`
	Category   string `json:"category"`
	CategoryID string `json:"categoryId"`
	CreatedAt  string `json:"createdAt"`
	Revision   int    `json:"revision"`
	ArchivedAt string `json:"archivedAt"`
}

type Version struct {
	SkillID             string `json:"skillId"`
	Number              int    `json:"number"`
	CreatedAt           string `json:"createdAt"`
	Source              string `json:"source"`
	ContentDigest       string `json:"contentDigest"`
	OriginalSource      string `json:"originalSource"`
	RestoredFrom        int    `json:"restoredFrom"`
	SourceRepositoryURL string `json:"sourceRepositoryUrl"`
	SourceDirectory     string `json:"sourceDirectory"`
	SourceCommit        string `json:"sourceCommit"`
	SourceURL           string `json:"sourceUrl"`
	SourceImportedAt    string `json:"sourceImportedAt"`
}

type File struct {
	SkillID string `json:"skillId"`
	Version int    `json:"versionNumber"`
	Path    string `json:"path"`
	Content []byte `json:"content"`
	Mode    uint32 `json:"mode"`
}

type SkillTag struct {
	SkillID string `json:"skillId"`
	TagID   string `json:"tagId"`
}

type Manifest struct {
	Format        string        `json:"format"`
	FormatVersion int           `json:"formatVersion"`
	SchemaVersion int           `json:"schemaVersion"`
	CreatedAt     string        `json:"createdAt"`
	Encrypted     bool          `json:"encrypted"`
	Payload       string        `json:"payload"`
	PayloadSize   int64         `json:"payloadSize"`
	PayloadSHA256 string        `json:"payloadSha256"`
	Files         []FileEntry   `json:"files"`
	Crypto        *CryptoParams `json:"crypto,omitempty"`
}

type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type CryptoParams struct {
	Algorithm  string `json:"algorithm"`
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
}

// Build serializes the complete user-data payload into a versioned archive.
// The password is used only for this archive and is never persisted by Build.
func Build(payload Payload, password string) ([]byte, error) {
	payload.Format = Format
	payload.FormatVersion = FormatVersion
	if payload.CreatedAt == "" {
		payload.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode backup payload: %w", err)
	}
	manifest := Manifest{
		Format:        Format,
		FormatVersion: FormatVersion,
		SchemaVersion: payload.SchemaVersion,
		CreatedAt:     payload.CreatedAt,
		Files:         manifestFiles(payload.Files),
	}
	data := plain
	if password != "" {
		manifest.Encrypted = true
		manifest.Payload = payloadBin
		ciphertext, params, err := encrypt(plain, password)
		if err != nil {
			return nil, err
		}
		data = ciphertext
		manifest.Crypto = params
	} else {
		manifest.Payload = payloadJSON
	}
	manifest.PayloadSize = int64(len(data))
	manifest.PayloadSHA256 = sha256Hex(data)
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("encode backup manifest: %w", err)
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	if err := writeZipFile(writer, "manifest.json", manifestBytes); err != nil {
		return nil, err
	}
	if err := writeZipFile(writer, manifest.Payload, data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close backup archive: %w", err)
	}
	return archive.Bytes(), nil
}

// Decode validates the archive, its manifest, checksums, optional password,
// and schema compatibility before returning data that can be staged.
func Decode(archive []byte, password string, currentSchema int) (Payload, error) {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return Payload{}, fmt.Errorf("%w: not a readable backup archive", ErrInvalidBackup)
	}
	files := make(map[string][]byte, len(reader.File))
	for _, entry := range reader.File {
		name := entry.Name
		if name != "manifest.json" && name != payloadJSON && name != payloadBin {
			return Payload{}, fmt.Errorf("%w: unexpected archive member %q", ErrInvalidBackup, name)
		}
		if _, exists := files[name]; exists {
			return Payload{}, fmt.Errorf("%w: duplicate archive member %q", ErrInvalidBackup, name)
		}
		file, err := entry.Open()
		if err != nil {
			return Payload{}, fmt.Errorf("%w: open %s", ErrInvalidBackup, name)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxArchiveData+1))
		_ = file.Close()
		if readErr != nil || len(data) > maxArchiveData {
			return Payload{}, fmt.Errorf("%w: read %s", ErrInvalidBackup, name)
		}
		files[name] = data
	}
	manifestBytes, ok := files["manifest.json"]
	if !ok {
		return Payload{}, fmt.Errorf("%w: manifest.json is missing", ErrInvalidBackup)
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return Payload{}, fmt.Errorf("%w: manifest is not valid JSON", ErrInvalidBackup)
	}
	if manifest.Format != Format || manifest.FormatVersion < 1 {
		return Payload{}, fmt.Errorf("%w: unsupported backup format", ErrInvalidBackup)
	}
	if manifest.FormatVersion > FormatVersion {
		return Payload{}, fmt.Errorf("%w: backup format is newer", ErrNewerBackup)
	}
	if manifest.FormatVersion != FormatVersion {
		return Payload{}, fmt.Errorf("%w: backup format version has no migration", ErrInvalidBackup)
	}
	if manifest.SchemaVersion <= 0 {
		return Payload{}, fmt.Errorf("%w: invalid schema version", ErrInvalidBackup)
	}
	if manifest.SchemaVersion > currentSchema {
		return Payload{}, fmt.Errorf("%w: database schema %d is newer than supported %d", ErrNewerBackup, manifest.SchemaVersion, currentSchema)
	}
	if manifest.Payload != payloadJSON && manifest.Payload != payloadBin {
		return Payload{}, fmt.Errorf("%w: invalid payload entry", ErrInvalidBackup)
	}
	if manifest.Encrypted != (manifest.Payload == payloadBin) {
		return Payload{}, fmt.Errorf("%w: inconsistent encryption marker", ErrInvalidBackup)
	}
	data, ok := files[manifest.Payload]
	if !ok {
		return Payload{}, fmt.Errorf("%w: payload entry is missing", ErrInvalidBackup)
	}
	if int64(len(data)) != manifest.PayloadSize || sha256Hex(data) != manifest.PayloadSHA256 {
		return Payload{}, fmt.Errorf("%w: payload size or checksum mismatch", ErrCorruptBackup)
	}
	plain := data
	if manifest.Encrypted {
		if password == "" {
			return Payload{}, ErrWrongPassword
		}
		plain, err = decrypt(data, password, manifest.Crypto)
		if err != nil {
			return Payload{}, err
		}
	}
	var payload Payload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return Payload{}, fmt.Errorf("%w: payload is not valid JSON", ErrCorruptBackup)
	}
	if payload.Format != Format || payload.FormatVersion != manifest.FormatVersion || payload.SchemaVersion != manifest.SchemaVersion {
		return Payload{}, fmt.Errorf("%w: payload metadata does not match manifest", ErrCorruptBackup)
	}
	if err := verifyManifestFiles(manifest.Files, payload.Files); err != nil {
		return Payload{}, err
	}
	return payload, nil
}

func manifestFiles(files []File) []FileEntry {
	entries := make([]FileEntry, 0, len(files))
	for _, file := range files {
		entries = append(entries, FileEntry{
			Path:   fmt.Sprintf("skills/%s/versions/%d/%s", file.SkillID, file.Version, file.Path),
			Size:   int64(len(file.Content)),
			SHA256: sha256Hex(file.Content),
		})
	}
	return entries
}

func verifyManifestFiles(entries []FileEntry, files []File) error {
	expected := manifestFiles(files)
	if len(entries) != len(expected) {
		return fmt.Errorf("%w: file manifest count mismatch", ErrCorruptBackup)
	}
	byPath := make(map[string]FileEntry, len(expected))
	for _, entry := range expected {
		byPath[entry.Path] = entry
	}
	for _, entry := range entries {
		expectedEntry, ok := byPath[entry.Path]
		if !ok || expectedEntry.Size != entry.Size || expectedEntry.SHA256 != entry.SHA256 {
			return fmt.Errorf("%w: file manifest mismatch for %q", ErrCorruptBackup, entry.Path)
		}
		delete(byPath, entry.Path)
	}
	if len(byPath) != 0 {
		return fmt.Errorf("%w: file manifest is incomplete", ErrCorruptBackup)
	}
	return nil
}

func encrypt(plain []byte, password string) ([]byte, *CryptoParams, error) {
	salt := make([]byte, saltSize)
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, nil, fmt.Errorf("generate backup salt: %w", err)
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("generate backup nonce: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, kdfIterations, keySize)
	if err != nil {
		return nil, nil, fmt.Errorf("derive backup key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, fmt.Errorf("create backup cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, fmt.Errorf("create authenticated cipher: %w", err)
	}
	ciphertext := gcm.Seal(nil, nonce, plain, []byte(Format))
	params := &CryptoParams{
		Algorithm:  "aes-256-gcm",
		KDF:        "pbkdf2-sha256",
		Iterations: kdfIterations,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
	}
	return ciphertext, params, nil
}

func decrypt(ciphertext []byte, password string, params *CryptoParams) ([]byte, error) {
	if params == nil || params.Algorithm != "aes-256-gcm" || params.KDF != "pbkdf2-sha256" || params.Iterations < 10000 {
		return nil, fmt.Errorf("%w: unsupported encryption parameters", ErrInvalidBackup)
	}
	salt, err := base64.StdEncoding.DecodeString(params.Salt)
	if err != nil || len(salt) < saltSize {
		return nil, fmt.Errorf("%w: invalid encryption salt", ErrInvalidBackup)
	}
	nonce, err := base64.StdEncoding.DecodeString(params.Nonce)
	if err != nil || len(nonce) != nonceSize {
		return nil, fmt.Errorf("%w: invalid encryption nonce", ErrInvalidBackup)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, params.Iterations, keySize)
	if err != nil {
		return nil, fmt.Errorf("derive backup key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid encryption key", ErrInvalidBackup)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid authenticated cipher", ErrInvalidBackup)
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte(Format))
	if err != nil {
		return nil, ErrWrongPassword
	}
	return plain, nil
}

func writeZipFile(writer *zip.Writer, name string, data []byte) error {
	if name == "" || strings.Contains(name, "\\") || path.Clean(name) != name || strings.HasPrefix(name, "/") {
		return fmt.Errorf("%w: unsafe archive member %q", ErrInvalidBackup, name)
	}
	entry, err := writer.Create(name)
	if err != nil {
		return fmt.Errorf("create backup member %s: %w", name, err)
	}
	if _, err := entry.Write(data); err != nil {
		return fmt.Errorf("write backup member %s: %w", name, err)
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
