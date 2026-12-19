package github

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"private-skill-hub/internal/importers"
)

const DefaultAPIBase = "https://api.github.com"

var (
	ErrInvalidURL = errors.New("invalid public GitHub URL")
	ErrGitHub     = errors.New("GitHub request failed")
)

type URL struct {
	Owner   string
	Repo    string
	Ref     string
	Dir     string
	HTMLURL string
}

type Source struct {
	RepositoryURL string
	Directory     string
	Commit        string
	HTMLURL       string
	ImportedAt    string
}

type Client struct {
	HTTP    *http.Client
	APIBase string
}

func NewClient(apiBase string) *Client {
	if strings.TrimSpace(apiBase) == "" {
		apiBase = DefaultAPIBase
	}
	return &Client{
		HTTP: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		APIBase: strings.TrimRight(strings.TrimSpace(apiBase), "/"),
	}
}

func ParsePublicURL(raw string) (URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host != "github.com" || parsed.Scheme != "https" {
		return URL{}, ErrInvalidURL
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return URL{}, ErrInvalidURL
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return URL{}, ErrInvalidURL
	}
	result := URL{Owner: parts[0], Repo: strings.TrimSuffix(parts[1], ".git"), Ref: "HEAD"}
	if strings.Contains(result.Repo, ".git") {
		result.Repo = strings.TrimSuffix(result.Repo, ".git")
	}
	if result.Owner == "" || result.Repo == "" {
		return URL{}, ErrInvalidURL
	}
	result.HTMLURL = "https://github.com/" + result.Owner + "/" + result.Repo
	if len(parts) == 2 {
		return result, nil
	}
	if parts[2] != "tree" || len(parts) < 4 {
		return URL{}, ErrInvalidURL
	}
	result.Ref = parts[3]
	if len(parts) > 4 {
		dir, err := cleanDir(strings.Join(parts[4:], "/"))
		if err != nil {
			return URL{}, err
		}
		result.Dir = dir
	}
	return result, nil
}

func (c *Client) Scan(ctx context.Context, repository URL, limits importers.Limits) (importers.Snapshot, Source, error) {
	api := c.client()
	if c.APIBase == "" {
		c.APIBase = DefaultAPIBase
	}
	if repository.Owner == "" || repository.Repo == "" {
		return importers.Snapshot{}, Source{}, ErrInvalidURL
	}
	repoPath := "/repos/" + url.PathEscape(repository.Owner) + "/" + url.PathEscape(repository.Repo)
	var repoInfo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.getJSON(ctx, api, repoPath, &repoInfo); err != nil {
		return importers.Snapshot{}, Source{}, err
	}
	ref := repository.Ref
	if ref == "" || ref == "HEAD" {
		ref = repoInfo.DefaultBranch
		if ref == "" {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: repository has no default branch", ErrGitHub)
		}
	}
	var commit struct {
		SHA    string `json:"sha"`
		Commit struct {
			Tree struct {
				SHA string `json:"sha"`
			} `json:"tree"`
		} `json:"commit"`
	}
	if err := c.getJSON(ctx, api, repoPath+"/commits/"+url.PathEscape(ref), &commit); err != nil {
		return importers.Snapshot{}, Source{}, err
	}
	if commit.SHA == "" {
		return importers.Snapshot{}, Source{}, fmt.Errorf("%w: commit was not returned", ErrGitHub)
	}
	if commit.Commit.Tree.SHA == "" {
		return importers.Snapshot{}, Source{}, fmt.Errorf("%w: commit tree was not returned", ErrGitHub)
	}

	var treeResponse struct {
		SHA       string `json:"sha"`
		Truncated bool   `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
			Size int64  `json:"size"`
		} `json:"tree"`
	}
	treePath := repoPath + "/git/trees/" + url.PathEscape(commit.Commit.Tree.SHA) + "?recursive=1"
	if err := c.getJSON(ctx, api, treePath, &treeResponse); err != nil {
		return importers.Snapshot{}, Source{}, err
	}
	if treeResponse.Truncated {
		return importers.Snapshot{}, Source{}, fmt.Errorf("%w: repository tree is truncated; choose a narrower directory", ErrGitHub)
	}
	files := make([]importers.File, 0)
	seen := make(map[string]struct{})
	var totalSize int64
	for _, entry := range treeResponse.Tree {
		if entry.Type == "tree" {
			continue
		}
		if entry.Type != "blob" {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: unsupported tree entry %q", ErrGitHub, entry.Path)
		}
		clean, err := cleanTreePath(entry.Path)
		if err != nil {
			return importers.Snapshot{}, Source{}, err
		}
		if repository.Dir != "" {
			if clean == repository.Dir {
				continue
			}
			if !strings.HasPrefix(clean, repository.Dir+"/") {
				continue
			}
			clean = strings.TrimPrefix(clean, repository.Dir+"/")
		}
		if _, exists := seen[clean]; exists {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: duplicate tree path %q", ErrGitHub, clean)
		}
		seen[clean] = struct{}{}
		if entry.Mode != "100644" && entry.Mode != "100755" {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: unsupported file mode %q", ErrGitHub, entry.Mode)
		}
		if entry.Size > limits.MaxFileBytes {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: file %q exceeds limit", importers.ErrTooLarge, clean)
		}
		totalSize += entry.Size
		if totalSize > limits.MaxTotalBytes {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: GitHub directory exceeds total size limit", importers.ErrTooLarge)
		}
		data, err := c.getBlob(ctx, api, repoPath, entry.SHA, limits.MaxFileBytes)
		if err != nil {
			return importers.Snapshot{}, Source{}, err
		}
		mode := fs.FileMode(0o644)
		if entry.Mode == "100755" {
			mode = 0o755
		}
		files = append(files, importers.File{Path: clean, Data: data, Mode: mode})
		if len(files) > limits.MaxFiles {
			return importers.Snapshot{}, Source{}, fmt.Errorf("%w: more than %d files", importers.ErrTooLarge, limits.MaxFiles)
		}
	}
	if len(files) == 0 {
		return importers.Snapshot{}, Source{}, fmt.Errorf("%w: no files found in public GitHub directory", ErrGitHub)
	}
	snapshot, err := importers.CandidatesFromFiles(files)
	if err != nil {
		return importers.Snapshot{}, Source{}, err
	}
	snapshot.ID, err = randomSnapshotID()
	if err != nil {
		return importers.Snapshot{}, Source{}, err
	}
	return snapshot, Source{
		RepositoryURL: repository.HTMLURL,
		Directory:     repository.Dir,
		Commit:        commit.SHA,
		HTMLURL:       repository.HTMLURL + "/tree/" + commit.SHA + "/" + repository.Dir,
		ImportedAt:    time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func randomSnapshotID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("%w: generate snapshot ID", ErrGitHub)
	}
	return hex.EncodeToString(value), nil
}

func (c *Client) getBlob(ctx context.Context, api *http.Client, repoPath, sha string, max int64) ([]byte, error) {
	var response struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		Size     int64  `json:"size"`
	}
	if err := c.getJSON(ctx, api, repoPath+"/git/blobs/"+url.PathEscape(sha), &response); err != nil {
		return nil, err
	}
	if response.Encoding != "base64" {
		return nil, fmt.Errorf("%w: blob %s is not base64 encoded", ErrGitHub, sha)
	}
	if response.Size > max {
		return nil, fmt.Errorf("%w: file exceeds limit", importers.ErrTooLarge)
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(response.Content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid blob content", ErrGitHub)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%w: file exceeds limit", importers.ErrTooLarge)
	}
	return data, nil
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	client := NewClient(c.APIBase)
	return client.HTTP
}

func (c *Client) getJSON(ctx context.Context, client *http.Client, path string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIBase+path, nil)
	if err != nil {
		return fmt.Errorf("%w: create request", ErrGitHub)
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "private-skill-hub")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrGitHub, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusForbidden && response.Header.Get("X-RateLimit-Remaining") == "0" {
		return fmt.Errorf("%w: public GitHub rate limit exceeded", ErrGitHub)
	}
	if response.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: public repository, ref, or directory was not found", ErrGitHub)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("%w: public GitHub returned status %d", ErrGitHub, response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(target); err != nil {
		return fmt.Errorf("%w: invalid response", ErrGitHub)
	}
	return nil
}

func cleanTreePath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\x00') || path.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return "", fmt.Errorf("%w: invalid tree path %q", importers.ErrUnsafePackage, name)
	}
	return name, nil
}

func cleanDir(name string) (string, error) {
	name = strings.Trim(strings.ReplaceAll(name, "\\", "/"), "/")
	if name == "" || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return "", ErrInvalidURL
	}
	return name, nil
}
