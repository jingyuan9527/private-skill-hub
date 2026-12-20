package web

import (
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"private-skill-hub/internal/backup"
	githubimporter "private-skill-hub/internal/github"
	"private-skill-hub/internal/importers"
	"private-skill-hub/internal/store"
)

func (s *Server) appRoutes() {
	s.mux.HandleFunc("GET /app", s.appShell)
	s.mux.HandleFunc("GET /app/", s.appStatic)
	s.mux.HandleFunc("GET /api/app/skills", s.requireSession(s.appListSkills))
	s.mux.HandleFunc("POST /api/app/skills", s.requireCSRF(s.appCreateSkill))
	s.mux.HandleFunc("GET /api/app/skills/{id}", s.requireSession(s.appGetSkill))
	s.mux.HandleFunc("PUT /api/app/skills/{id}", s.requireCSRF(s.appUpdateSkill))
	s.mux.HandleFunc("POST /api/app/skills/{id}/archive", s.requireCSRF(s.appArchiveSkill))
	s.mux.HandleFunc("PUT /api/app/skills/{id}/tags", s.requireCSRF(s.appSetTags))
	s.mux.HandleFunc("PUT /api/app/skills/{id}/move", s.requireCSRF(s.appMoveCategory))
	s.mux.HandleFunc("GET /api/app/skills/{id}/versions", s.requireSession(s.appListVersions))
	s.mux.HandleFunc("GET /api/app/skills/{id}/versions/{number}/files", s.requireSession(s.appVersionFiles))
	s.mux.HandleFunc("GET /api/app/skills/{id}/versions/{number}/files/{path...}", s.requireSession(s.appVersionFile))
	s.mux.HandleFunc("POST /api/app/skills/{id}/restore", s.requireCSRF(s.appRestoreVersion))
	s.mux.HandleFunc("GET /api/app/skills/{id}/compare", s.requireSession(s.appCompare))
	s.mux.HandleFunc("GET /api/app/skills/{id}/shares", s.requireSession(s.appListShares))
	s.mux.HandleFunc("POST /api/app/skills/{id}/shares", s.requireCSRF(s.appCreateShare))
	s.mux.HandleFunc("POST /api/app/skills/{id}/shares/{shareID}/revoke", s.requireCSRF(s.appRevokeShare))
	s.mux.HandleFunc("GET /api/app/categories", s.requireSession(s.appCategories))
	s.mux.HandleFunc("POST /api/app/categories", s.requireCSRF(s.appCreateCategory))
	s.mux.HandleFunc("POST /api/app/categories/stop", s.requireCSRF(s.appStopCategory))
	s.mux.HandleFunc("GET /api/app/tags", s.requireSession(s.appTags))
	s.mux.HandleFunc("POST /api/app/tags", s.requireCSRF(s.appCreateTag))
	s.mux.HandleFunc("POST /api/app/tags/stop", s.requireCSRF(s.appStopTag))
	s.mux.HandleFunc("GET /api/app/archive", s.requireSession(s.appArchiveList))
	s.mux.HandleFunc("POST /api/app/archive/{id}/unarchive", s.requireCSRF(s.appUnarchive))
	s.mux.HandleFunc("POST /api/app/archive/{id}/delete", s.requireCSRF(s.appDeleteArchived))
	s.mux.HandleFunc("POST /api/app/import/scan", s.requireAppForm(s.appScanImport))
	s.mux.HandleFunc("POST /api/app/import", s.requireAppForm(s.appImportSelected))
	s.mux.HandleFunc("POST /api/app/backup/export", s.requireCSRF(s.appExportBackup))
	s.mux.HandleFunc("POST /api/app/backup/restore", s.requireBackupForm(s.appRestoreBackup))
	s.mux.HandleFunc("POST /api/app/logout", s.requireCSRF(s.appLogout))
	s.mux.HandleFunc("GET /api/app/mcp/keys", s.requireSession(s.appListMCPKeys))
	s.mux.HandleFunc("POST /api/app/mcp/keys", s.requireCSRF(s.appCreateMCPKey))
	s.mux.HandleFunc("POST /api/app/mcp/keys/{id}/revoke", s.requireCSRF(s.appRevokeMCPKey))
}

const appIndexPlaceholder = "SKILL_HUB_APP_INDEX"

func (s *Server) appStatic(w http.ResponseWriter, r *http.Request) {
	asset := strings.TrimPrefix(r.URL.Path, "/app/")
	if asset == "" || asset == "index.html" {
		s.appShell(w, r)
		return
	}
	data, media, ok := frontendAsset(asset)
	if !ok {
		// Client-side routes should still load the single-page app.
		s.appShell(w, r)
		return
	}
	w.Header().Set("Content-Type", media)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) appShell(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authenticated(r); !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	rawIndex, err := frontendIndex()
	if err != nil {
		http.Error(w, "前端资源不可用", http.StatusInternalServerError)
		return
	}
	session, _ := s.authenticated(r)
	index := strings.Replace(string(rawIndex), "</head>", `<meta name="csrf-token" content="`+session.csrfToken+`"></head>`, 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, string(index))
}

func (s *Server) appLogout(w http.ResponseWriter, r *http.Request) {
	s.logout(w, r)
}

func (s *Server) requireAppForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.authenticated(r)
		if !ok {
			writeAppError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		if err := r.ParseMultipartForm(48 << 20); err != nil && len(r.PostForm) == 0 {
			writeAppError(w, http.StatusBadRequest, "无法读取请求")
			return
		}
		if !secureEqual(r.Header.Get("X-CSRF-Token"), session.csrfToken) {
			writeAppError(w, http.StatusForbidden, "跨站请求校验失败")
			return
		}
		next(w, r)
	}
}

func decodeAppJSON(r *http.Request, target any, limit int64) error {
	r.Body = http.MaxBytesReader(nil, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func writeAppJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if value != nil {
		_ = json.NewEncoder(w).Encode(value)
	}
}

func writeAppError(w http.ResponseWriter, status int, message string) {
	writeAppJSON(w, status, map[string]string{"error": message})
}

func secureEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type appSkillJSON struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Summary          string   `json:"summary"`
	Category         string   `json:"category"`
	CreatedAt        string   `json:"createdAt"`
	Source           string   `json:"source"`
	Version          int      `json:"version"`
	Revision         int      `json:"revision"`
	Tags             []string `json:"tags"`
	Archived         bool     `json:"archived"`
	Markdown         string   `json:"markdown"`
	SourceRepository string   `json:"sourceRepository"`
	SourceDirectory  string   `json:"sourceDirectory"`
	SourceCommit     string   `json:"sourceCommit"`
	SourceURL        string   `json:"sourceUrl"`
	SourceImportedAt string   `json:"sourceImportedAt"`
}

func appSkillFromStore(skill store.Skill, detail *store.SkillDetail) appSkillJSON {
	result := appSkillJSON{
		ID: skill.ID, Name: skill.Name, Summary: skill.Summary, Category: skill.Category,
		CreatedAt: skill.CreatedAt, Source: skill.Source, Version: skill.Version,
		Revision: skill.Revision, Tags: skill.Tags, Archived: skill.Archived,
	}
	if detail != nil {
		result.Markdown = detail.SkillMarkdown
		result.SourceRepository = detail.SourceRepositoryURL
		result.SourceDirectory = detail.SourceDirectory
		result.SourceCommit = detail.SourceCommit
		result.SourceURL = detail.SourceURL
		result.SourceImportedAt = detail.SourceImportedAt
	}
	if result.Tags == nil {
		result.Tags = []string{}
	}
	return result
}

func (s *Server) appListSkills(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	skills, err := s.store.SearchSkills(r.Context(), store.SearchFilter{
		Query: query.Get("q"), Category: query.Get("category"), Tag: query.Get("tag"),
	})
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法读取 Skill 列表")
		return
	}
	result := make([]appSkillJSON, 0, len(skills))
	for _, skill := range skills {
		result = append(result, appSkillFromStore(skill, nil))
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"skills": result})
}

func (s *Server) appCreateSkill(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name     string `json:"name"`
		Summary  string `json:"summary"`
		Category string `json:"category"`
		Markdown string `json:"markdown"`
	}
	if err := decodeAppJSON(r, &input, 512<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取 Skill 内容")
		return
	}
	normalized, err := store.ValidateNewSkill(store.NewSkill(input))
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "请填写名称、简介、主分类和 SKILL.md")
		return
	}
	skill, err := s.store.CreateSkill(r.Context(), normalized)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法保存 Skill")
		return
	}
	detail, _ := s.store.GetSkill(r.Context(), skill.ID)
	writeAppJSON(w, http.StatusCreated, appSkillFromStore(skill, &detail))
}

func (s *Server) appGetSkill(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "Skill 不存在")
		return
	}
	detail.Tags, _ = s.store.TagsForSkill(r.Context(), detail.ID)
	writeAppJSON(w, http.StatusOK, appSkillFromStore(detail.Skill, &detail))
}

func (s *Server) appUpdateSkill(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name             string `json:"name"`
		Summary          string `json:"summary"`
		Category         string `json:"category"`
		Markdown         string `json:"markdown"`
		ExpectedVersion  int    `json:"expectedVersion"`
		ExpectedRevision int    `json:"expectedRevision"`
	}
	if err := decodeAppJSON(r, &input, 512<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取 Skill 修改")
		return
	}
	skill, err := s.store.UpdateSkill(r.Context(), r.PathValue("id"), input.ExpectedVersion, input.ExpectedRevision, store.NewSkill{
		Name: input.Name, Summary: input.Summary, Category: input.Category, Markdown: input.Markdown,
	})
	if errors.Is(err, store.ErrVersionConflict) {
		writeAppError(w, http.StatusConflict, "版本已变化，请重新加载并比较后再保存")
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeAppError(w, http.StatusNotFound, "Skill 不存在")
		return
	}
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "无法保存 Skill 修改")
		return
	}
	detail, _ := s.store.GetSkill(r.Context(), skill.ID)
	writeAppJSON(w, http.StatusOK, appSkillFromStore(skill, &detail))
}

func (s *Server) appArchiveSkill(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ExpectedRevision int `json:"expectedRevision"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取归档请求")
		return
	}
	if err := s.store.ArchiveSkill(r.Context(), r.PathValue("id"), input.ExpectedRevision); err != nil {
		writeAppError(w, http.StatusConflict, "条目已变化或无法归档")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appSetTags(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Tags []string `json:"tags"`
	}
	if err := decodeAppJSON(r, &input, 32<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取标签")
		return
	}
	if err := s.store.SetSkillTags(r.Context(), r.PathValue("id"), input.Tags); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法保存标签")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appMoveCategory(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Category string `json:"category"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取分类")
		return
	}
	if err := s.store.MoveSkillCategory(r.Context(), r.PathValue("id"), input.Category); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法调整分类")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type appVersionJSON struct {
	Number       int    `json:"number"`
	CreatedAt    string `json:"createdAt"`
	Source       string `json:"source"`
	RestoredFrom int    `json:"restoredFrom"`
	Markdown     string `json:"markdown"`
}

func (s *Server) appListVersions(w http.ResponseWriter, r *http.Request) {
	versions, err := s.store.ListSkillVersions(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "版本不存在")
		return
	}
	result := make([]appVersionJSON, 0, len(versions))
	for _, version := range versions {
		result = append(result, appVersionJSON{version.Number, version.CreatedAt, version.Source, version.RestoredFrom, version.Markdown})
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"versions": result})
}

func (s *Server) appRestoreVersion(w http.ResponseWriter, r *http.Request) {
	var input struct {
		SourceVersion    int `json:"sourceVersion"`
		ExpectedVersion  int `json:"expectedVersion"`
		ExpectedRevision int `json:"expectedRevision"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取恢复请求")
		return
	}
	if input.ExpectedRevision < 1 {
		detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
		if err != nil {
			writeAppError(w, http.StatusNotFound, "Skill 不存在")
			return
		}
		input.ExpectedRevision = detail.Revision
	}
	if _, err := s.store.RestoreSkillVersion(r.Context(), r.PathValue("id"), input.SourceVersion, input.ExpectedVersion, input.ExpectedRevision); err != nil {
		if errors.Is(err, store.ErrVersionConflict) {
			writeAppError(w, http.StatusConflict, "版本已变化，请重新加载后再恢复")
		} else {
			writeAppError(w, http.StatusBadRequest, "无法恢复该版本")
		}
		return
	}
	detail, _ := s.store.GetSkill(r.Context(), r.PathValue("id"))
	writeAppJSON(w, http.StatusOK, appSkillFromStore(detail.Skill, &detail))
}

func (s *Server) appCompare(w http.ResponseWriter, r *http.Request) {
	from, err := strconv.Atoi(r.URL.Query().Get("from"))
	if err != nil || from < 1 {
		writeAppError(w, http.StatusBadRequest, "请选择有效的起始版本")
		return
	}
	to, err := strconv.Atoi(r.URL.Query().Get("to"))
	if err != nil || to < 1 {
		writeAppError(w, http.StatusBadRequest, "请选择有效的目标版本")
		return
	}
	fromVersion, err := s.store.GetSkillVersion(r.Context(), r.PathValue("id"), from)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "起始版本不存在")
		return
	}
	toVersion, err := s.store.GetSkillVersion(r.Context(), r.PathValue("id"), to)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "目标版本不存在")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "diff": readableLineDiff(fromVersion.Markdown, toVersion.Markdown)})
}

func (s *Server) appVersionFiles(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		writeAppError(w, http.StatusBadRequest, "无效版本")
		return
	}
	files, err := s.store.SkillVersionFiles(r.Context(), r.PathValue("id"), number)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "版本文件不存在")
		return
	}
	type item struct {
		Path        string `json:"path"`
		Size        int    `json:"size"`
		Mode        uint32 `json:"mode"`
		Previewable bool   `json:"previewable"`
	}
	result := make([]item, 0, len(files))
	for _, file := range files {
		ext := strings.ToLower(filePathExt(file.Path))
		previewable := ext == ".md" || ext == ".txt" || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".csv" || ext == ".log" || ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" || ext == ".bmp"
		result = append(result, item{file.Path, len(file.Data), file.Mode, previewable})
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"files": result})
}

func (s *Server) appVersionFile(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		writeAppError(w, http.StatusBadRequest, "无效版本")
		return
	}
	files, err := s.store.SkillVersionFiles(r.Context(), r.PathValue("id"), number)
	if err != nil {
		writeAppError(w, http.StatusNotFound, "文件不存在")
		return
	}
	requested := strings.TrimPrefix(r.PathValue("path"), "/")
	for _, file := range files {
		if file.Path != requested {
			continue
		}
		ext := strings.ToLower(filePathExt(file.Path))
		if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" || ext == ".bmp" {
			media := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp"}[ext]
			writeAppJSON(w, http.StatusOK, map[string]string{"kind": "image", "dataUrl": dataURL(media, file.Data)})
			return
		}
		if ext == ".md" || ext == ".txt" || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".csv" || ext == ".log" || ext == "" {
			writeAppJSON(w, http.StatusOK, map[string]string{"kind": "text", "text": string(file.Data)})
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]string{"kind": "binary"})
		return
	}
	writeAppError(w, http.StatusNotFound, "文件不存在")
}

func filePathExt(path string) string {
	index := strings.LastIndex(path, ".")
	if index < 0 {
		return ""
	}
	return path[index:]
}

func dataURL(media string, data []byte) string {
	return "data:" + media + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func (s *Server) appListShares(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "Skill 不存在")
		return
	}
	links, err := s.store.ListShareLinks(r.Context(), detail.ID)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法读取分享链接")
		return
	}
	result := make([]map[string]any, 0, len(links))
	for _, link := range links {
		result = append(result, map[string]any{"id": link.ID, "version": link.Version, "createdAt": link.CreatedAt, "expiresAt": link.ExpiresAt, "revokedAt": link.RevokedAt})
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"links": result})
}

func (s *Server) appCreateShare(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Version int    `json:"version"`
		Expires string `json:"expires_in"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil || input.Version < 1 {
		writeAppError(w, http.StatusBadRequest, "请选择要分享的版本")
		return
	}
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "Skill 不存在")
		return
	}
	lifetime, err := shareLifetime(input.Expires)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "分享有效期必须在 1 到 90 天之间")
		return
	}
	token, err := randomToken()
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法创建分享链接")
		return
	}
	now := s.sessions.now().UTC()
	id, err := randomShareID()
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法创建分享链接")
		return
	}
	hash := sha256HexString(token)
	if _, err := s.store.CreateShareLink(r.Context(), id, detail.ID, input.Version, hash, now.Format(time.RFC3339Nano), now.Add(lifetime).Format(time.RFC3339Nano)); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法创建分享链接")
		return
	}
	base := s.publicBaseURL()
	if base == "" {
		base = requestPublicBase(r)
	}
	writeAppJSON(w, http.StatusCreated, map[string]any{"id": id, "version": input.Version, "url": base + "/s/" + token})
}

func (s *Server) appRevokeShare(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RevokeShareLink(r.Context(), r.PathValue("id"), r.PathValue("shareID"), s.sessions.now().UTC().Format(time.RFC3339Nano)); err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeAppError(w, http.StatusInternalServerError, "无法撤销分享链接")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appCategories(w http.ResponseWriter, r *http.Request) {
	categories, err := s.store.Categories(r.Context(), true)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法读取分类")
		return
	}
	result := make([]map[string]any, 0, len(categories))
	for _, category := range categories {
		result = append(result, map[string]any{"id": category.ID, "name": category.Name, "active": category.Active})
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"categories": result})
}

func (s *Server) appCreateCategory(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取分类")
		return
	}
	if _, err := s.store.CreateCategory(r.Context(), input.Name); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法保存分类")
		return
	}
	writeAppJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) appStopCategory(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取分类")
		return
	}
	if err := s.store.StopCategory(r.Context(), input.Name); err != nil {
		writeAppError(w, http.StatusConflict, "仍被有效 Skill 使用的分类不能停用")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.store.Tags(r.Context(), true)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法读取标签")
		return
	}
	result := make([]map[string]any, 0, len(tags))
	for _, tag := range tags {
		result = append(result, map[string]any{"id": tag.ID, "name": tag.Name, "active": tag.Active})
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"tags": result})
}

func (s *Server) appCreateTag(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取标签")
		return
	}
	if _, err := s.store.CreateTag(r.Context(), input.Name); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法保存标签")
		return
	}
	writeAppJSON(w, http.StatusCreated, map[string]bool{"ok": true})
}

func (s *Server) appStopTag(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := decodeAppJSON(r, &input, 16<<10); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法读取标签")
		return
	}
	if err := s.store.StopTag(r.Context(), input.Name); err != nil {
		writeAppError(w, http.StatusConflict, "仍被有效 Skill 使用的标签不能停用")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appArchiveList(w http.ResponseWriter, r *http.Request) {
	skills, err := s.store.ListArchivedSkills(r.Context())
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法读取归档列表")
		return
	}
	result := make([]appSkillJSON, 0, len(skills))
	for _, skill := range skills {
		result = append(result, appSkillFromStore(skill, nil))
	}
	writeAppJSON(w, http.StatusOK, map[string]any{"skills": result})
}

func (s *Server) appUnarchive(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetArchivedSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAppError(w, http.StatusNotFound, "归档 Skill 不存在")
		return
	}
	if err := s.store.UnarchiveSkill(r.Context(), detail.ID, detail.Revision); err != nil {
		writeAppError(w, http.StatusConflict, "无法恢复归档 Skill")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appDeleteArchived(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteArchivedSkill(r.Context(), r.PathValue("id")); err != nil {
		writeAppError(w, http.StatusBadRequest, "无法永久删除该 Skill")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) appScanImport(w http.ResponseWriter, r *http.Request) {
	// Reuse the same scan and candidate rules as the SSR import route.
	limits := importers.Limits{MaxFileBytes: s.config.ImportLimits.MaxFileBytes, MaxTotalBytes: s.config.ImportLimits.MaxTotalBytes, MaxFiles: s.config.ImportLimits.MaxFiles}
	if rawURL := strings.TrimSpace(r.FormValue("github_url")); rawURL != "" {
		parsed, err := githubimporter.ParsePublicURL(rawURL)
		if err != nil {
			writeAppError(w, http.StatusBadRequest, "请输入公开 GitHub 仓库或目录地址")
			return
		}
		scanned, source, err := githubimporter.NewClient(s.config.GitHubAPIBase).Scan(r.Context(), parsed, limits)
		if err != nil {
			writeAppError(w, http.StatusBadGateway, "无法从公开 GitHub 扫描")
			return
		}
		id := s.scans.put(scanned, "github")
		s.scans.setGitHub(id, source)
		writeAppJSON(w, http.StatusOK, appScanResponse(id, scanned.Candidates, "github"))
		return
	}
	if header, _, formErr := r.FormFile("archive"); formErr == nil {
		defer header.Close()
		file, err := os.CreateTemp("", "skill-app-import-*.zip")
		if err != nil {
			writeAppError(w, http.StatusInternalServerError, "无法保存上传的 ZIP")
			return
		}
		path := file.Name()
		defer os.Remove(path)
		if _, err = io.Copy(file, header); err != nil {
			_ = file.Close()
			writeAppError(w, http.StatusBadRequest, "无法读取 ZIP")
			return
		}
		_ = file.Close()
		snapshot, err := importers.ScanZIP(path, limits)
		if err != nil {
			writeAppError(w, http.StatusBadRequest, "无法扫描导入包: "+err.Error())
			return
		}
		id := s.scans.put(snapshot, "zip")
		writeAppJSON(w, http.StatusOK, appScanResponse(id, snapshot.Candidates, "zip"))
		return
	}
	if s.config.ImportRoot != "" {
		requested := strings.TrimSpace(r.FormValue("directory"))
		if requested == "" {
			requested = "."
		}
		if filepath.IsAbs(requested) || strings.Contains(requested, "..") || strings.Contains(requested, "\\") {
			writeAppError(w, http.StatusBadRequest, "导入目录名无效")
			return
		}
		snapshot, err := importers.ScanDirectoryWithin(s.config.ImportRoot, requested, limits)
		if err != nil {
			writeAppError(w, http.StatusBadRequest, "无法扫描导入目录: "+err.Error())
			return
		}
		id := s.scans.put(snapshot, "directory")
		writeAppJSON(w, http.StatusOK, appScanResponse(id, snapshot.Candidates, "directory"))
		return
	}
	writeAppError(w, http.StatusBadRequest, "请选择 ZIP 或公开 GitHub 来源")
}

func appScanResponse(id string, candidates []importers.Candidate, kind string) map[string]any {
	items := make([]map[string]any, 0, len(candidates))
	for _, candidate := range candidates {
		files := make([]string, 0, len(candidate.Files))
		for _, file := range candidate.Files {
			files = append(files, file.Path)
		}
		items = append(items, map[string]any{"root": candidate.Root, "name": candidate.Name, "summary": candidate.Summary, "files": files})
	}
	return map[string]any{"scanId": id, "kind": kind, "candidates": items}
}

func (s *Server) appImportSelected(w http.ResponseWriter, r *http.Request) {
	scan, ok := s.scans.get(r.FormValue("scan"))
	if !ok {
		writeAppError(w, http.StatusBadRequest, "导入候选已过期，请重新扫描")
		return
	}
	root := r.FormValue("candidate")
	var selected *importers.Candidate
	for i := range scan.Snapshot.Candidates {
		if scan.Snapshot.Candidates[i].Root == root {
			selected = &scan.Snapshot.Candidates[i]
			break
		}
	}
	if selected == nil {
		writeAppError(w, http.StatusBadRequest, "请选择要导入的候选 Skill")
		return
	}
	name := r.FormValue("name")
	if name == "" {
		name = selected.Name
	}
	summary := r.FormValue("summary")
	if summary == "" {
		summary = selected.Summary
	}
	category := r.FormValue("category")
	if category == "" {
		category = "其他"
	}
	mode := r.FormValue("mode")
	existingID := r.FormValue("existing")
	if mode != "new" && mode != "version" {
		matches, err := s.store.FindSkillsByName(r.Context(), name)
		if err != nil {
			writeAppError(w, http.StatusInternalServerError, "无法检查同名 Skill")
			return
		}
		if len(matches) > 0 {
			items := make([]map[string]any, 0, len(matches))
			for _, match := range matches {
				items = append(items, map[string]any{"id": match.ID, "name": match.Name, "version": match.Version})
			}
			writeAppJSON(w, http.StatusOK, map[string]any{
				"duplicate": true, "matches": items,
				"scanId": scan.Snapshot.ID, "candidate": selected.Root,
				"name": name, "summary": summary, "category": category,
			})
			return
		}
		mode = "new"
	}
	if mode == "version" && existingID == "" {
		writeAppError(w, http.StatusBadRequest, "请选择要追加版本的现有 Skill")
		return
	}
	files := make([]store.PackageFile, 0, len(selected.Files))
	for _, file := range selected.Files {
		files = append(files, store.PackageFile{Path: file.Path, Data: file.Data, Mode: uint32(file.Mode)})
	}
	skill, err := s.store.ImportSkill(r.Context(), store.ImportedSkill{
		Name: name, Summary: summary, Category: category, Files: files,
		SourceKind: scan.SourceKind, SourceLabel: selected.Root,
		ExistingID:          existingID,
		SourceRepositoryURL: githubSourceRepositoryURL(scan.GitHub),
		SourceDirectory:     githubSourceDirectory(scan.GitHub, selected.Root),
		SourceCommit:        githubSourceCommit(scan.GitHub),
		SourceURL:           githubSourceURL(scan.GitHub, selected.Root),
		SourceImportedAt:    time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "无法保存导入的 Skill")
		return
	}
	writeAppJSON(w, http.StatusCreated, map[string]any{"id": skill.ID})
}

func (s *Server) appExportBackup(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	_ = decodeAppJSON(r, &input, 32<<10)
	payload, err := s.store.ExportBackup(r.Context())
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法生成完整备份")
		return
	}
	archive, err := backup.Build(payload, input.Password)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "无法生成完整备份")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]string{"archive": base64.StdEncoding.EncodeToString(archive), "filename": "private-skill-hub-backup.zip"})
}

func (s *Server) appRestoreBackup(w http.ResponseWriter, r *http.Request) {
	archive, err := readUploadedFile(r, "backup", maxBackupUploadBytes)
	if err != nil {
		writeAppError(w, http.StatusBadRequest, "请上传有效的备份 ZIP")
		return
	}
	payload, err := backup.Decode(archive, r.FormValue("password"), store.SchemaVersion())
	if err != nil {
		writeAppError(w, http.StatusUnprocessableEntity, "备份内容损坏、密码错误或不兼容")
		return
	}
	if err := s.store.RestoreBackup(r.Context(), payload); err != nil {
		writeAppError(w, http.StatusUnprocessableEntity, "恢复备份失败，当前数据未改变")
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
