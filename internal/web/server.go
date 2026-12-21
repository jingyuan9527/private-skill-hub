package web

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"private-skill-hub/internal/backup"
	"private-skill-hub/internal/config"
	githubimporter "private-skill-hub/internal/github"
	"private-skill-hub/internal/importers"
	"private-skill-hub/internal/store"
)

const hostSessionCookieName = "__Host-skill-web-session"
const maxBackupUploadBytes int64 = 512 << 20
const maxBackupMultipartMemory int64 = 16 << 20

type Server struct {
	config   config.Config
	store    *store.Store
	version  string
	sessions *sessionStore
	mux      *http.ServeMux
	scans    *scanStore
}

func New(cfg config.Config, storage *store.Store, version string) *Server {
	server := &Server{
		config:  cfg,
		store:   storage,
		version: version,
		mux:     http.NewServeMux(),
	}
	server.sessions = &sessionStore{
		sessions: make(map[[32]byte]sessionState),
		lifetime: cfg.SessionLifetime,
		now:      time.Now,
	}
	server.scans = &scanStore{items: make(map[string]stagedScan)}
	server.routes()
	return server
}

func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.mux)
}

func (s *Server) routes() {
	s.appRoutes()
	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.HandleFunc("GET /version", s.buildVersion)
	s.mux.HandleFunc("POST /mcp", s.mcpEndpoint)
	s.mux.HandleFunc("GET /mcp", s.mcpEndpoint)
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("GET /login/assets/login.css", s.loginStylesheet)
	s.mux.HandleFunc("POST /login", s.login)
	s.mux.HandleFunc("POST /logout", s.requireCSRF(s.logout))
	s.mux.HandleFunc("GET /api/repository", s.requireSession(s.repository))
	s.mux.HandleFunc("PATCH /api/repository", s.requireCSRF(s.updateRepository))
	s.mux.HandleFunc("GET /skills/new", s.requirePageSession(s.newSkillPage))
	s.mux.HandleFunc("POST /skills", s.requireSkillForm(s.createSkill))
	s.mux.HandleFunc("GET /skills/{id}/edit", s.requirePageSession(s.editSkillPage))
	s.mux.HandleFunc("POST /skills/{id}/edit", s.requireSkillForm(s.updateSkill))
	s.mux.HandleFunc("GET /skills/{id}", s.requirePageSession(s.skillDetail))
	s.mux.HandleFunc("POST /skills/{id}/archive", s.requireCSRF(s.archiveSkill))
	s.mux.HandleFunc("POST /skills/{id}/delete", s.requireCSRF(s.deleteActiveSkill))
	s.mux.HandleFunc("GET /archive", s.requirePageSession(s.archiveList))
	s.mux.HandleFunc("GET /archive/{id}", s.requirePageSession(s.archivedSkill))
	s.mux.HandleFunc("GET /archive/{id}/delete", s.requirePageSession(s.deleteConfirmPage))
	s.mux.HandleFunc("POST /archive/{id}/unarchive", s.requireCSRF(s.unarchiveSkill))
	s.mux.HandleFunc("POST /archive/{id}/delete", s.requireCSRF(s.deleteArchivedSkill))
	s.mux.HandleFunc("GET /skills/{id}/versions/{number}", s.requirePageSession(s.skillVersion))
	s.mux.HandleFunc("GET /skills/{id}/versions/{number}/restore", s.requirePageSession(s.restoreSkillPage))
	s.mux.HandleFunc("POST /skills/{id}/versions/{number}/restore", s.requireRestoreForm(s.restoreSkill))
	s.mux.HandleFunc("GET /skills/{id}/compare", s.requirePageSession(s.compareSkill))
	s.mux.HandleFunc("GET /skills/{id}/download", s.requireSession(s.downloadSkill))
	s.mux.HandleFunc("GET /skills/import", s.requirePageSession(s.importPage))
	s.mux.HandleFunc("POST /skills/import/scan", s.requireImportForm(s.scanImport))
	s.mux.HandleFunc("POST /skills/import", s.requireImportForm(s.importSelected))
	s.mux.HandleFunc("GET /organize", s.requirePageSession(s.organizePage))
	s.mux.HandleFunc("POST /organize/categories", s.requireCSRF(s.organizeCategoryAction))
	s.mux.HandleFunc("POST /organize/tags", s.requireCSRF(s.organizeTagAction))
	s.mux.HandleFunc("POST /skills/{id}/tags", s.requireCSRF(s.setSkillTags))
	s.mux.HandleFunc("POST /skills/{id}/move", s.requireCSRF(s.moveSkillCategory))
	s.mux.HandleFunc("GET /skills/{id}/shares", s.requirePageSession(s.shareList))
	s.mux.HandleFunc("POST /skills/{id}/shares", s.requireSkillForm(s.createShare))
	s.mux.HandleFunc("POST /skills/{id}/shares/revoke", s.requireSkillForm(s.revokeShare))
	s.mux.HandleFunc("GET /s/{token}", s.sharedInstallPage)
	s.mux.HandleFunc("GET /s/{token}/download", s.sharedDownload)
	s.mux.HandleFunc("GET /backup", s.requirePageSession(s.backupPage))
	s.mux.HandleFunc("POST /backup/export", s.requireCSRF(s.exportBackup))
	s.mux.HandleFunc("POST /backup/restore", s.requireBackupForm(s.restoreBackup))
	s.mux.HandleFunc("GET /", s.home)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if _, err := s.store.Repository(r.Context()); err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"status":"unavailable"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = io.WriteString(w, `{"status":"ok"}`)
}

func (s *Server) buildVersion(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		Version string `json:"version"`
	}{Version: s.version})
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authenticated(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>登录 · Skill Vault</title>
<link rel="stylesheet" href="/login/assets/login.css">
</head>
<body>
<section class="story" aria-label="Skill Vault 私人知识工作台">
  <div class="brand"><span class="brand-mark" aria-hidden="true">S</span><div>Skill Vault<small>PRIVATE KNOWLEDGE WORKSPACE</small></div></div>
  <div class="copy">
    <div class="kicker">YOUR PRIVATE, DISTILLED</div>
    <h1>把值得复用的能力，收进一座自己的图书馆。</h1>
    <p>分类、版本、分享与备份，都在一处清晰可见。你的 Skill 只保存在自己的部署里，始终由你掌控。</p>
    <div class="principles"><span class="principle">本地私有存储</span><span class="principle">完整历史快照</span><span class="principle">可撤销分享</span></div>
  </div>
  <footer class="story-foot"><span>单机部署</span><span>SQLite + 文件卷</span><span>加密备份</span></footer>
</section>
<main class="access">
  <section class="card" aria-labelledby="login-title">
    <div class="eyebrow">SECURE ACCESS</div>
    <h2 id="login-title">回到你的工作台</h2>
    <p>输入管理员访问密码，继续管理你的私人 Skill 仓库。</p>
    <form method="post" action="/login">
      <label class="field-label" for="password">访问密码</label>
      <div class="field">
        <svg class="field-icon" width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><rect x="5" y="10" width="14" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/></svg>
        <input id="password" name="password" type="password" autocomplete="current-password" placeholder="输入访问密码" required autofocus>
      </div>
      <button type="submit">登录工作台 <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M5 12h14M13 6l6 6-6 6"/></svg></button>
    </form>
    <div class="trust"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M12 3 20 6v6c0 5-3.4 8-8 9-4.6-1-8-4-8-9V6Z"/><path d="m8.5 12 2.2 2.2 4.8-5"/></svg><span>此密码仅通过部署环境提供，不会写入数据库、日志或备份。</span></div>
    <div class="foot">SKILL VAULT / PRIVATE EDITION</div>
  </section>
</main>
</body>
</html>`)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无法提交登录请求", http.StatusBadRequest)
		return
	}
	clientKey := s.clientKey(r)
	throttle, err := s.store.LoginThrottle(r.Context(), clientKey)
	if err != nil {
		http.Error(w, "暂时无法登录", http.StatusInternalServerError)
		return
	}
	now := s.sessions.now()
	if throttle.BlockedUntil.After(now) {
		http.Error(w, "登录尝试过于频繁，请稍后再试", http.StatusTooManyRequests)
		return
	}
	provided := sha256.Sum256([]byte(r.PostForm.Get("password")))
	expected := sha256.Sum256([]byte(s.config.AccessPassword))
	if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
		blockedUntil := time.Time{}
		if throttle.Failures+1 >= 5 {
			blockedUntil = now.Add(time.Minute)
		}
		if _, err := s.store.RecordLoginFailure(r.Context(), clientKey, blockedUntil); err != nil {
			http.Error(w, "暂时无法登录", http.StatusInternalServerError)
			return
		}
		http.Error(w, "访问密码不正确", http.StatusUnauthorized)
		return
	}
	raw, _, expires, err := s.sessions.create()
	if err != nil {
		http.Error(w, "无法创建会话", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, s.sessionCookie(raw, expires))
	http.Redirect(w, r, "/app", http.StatusSeeOther)
}

func (s *Server) clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	remote = remote.Unmap()
	if len(s.config.TrustedProxies) == 0 || s.trustedProxy(remote) {
		forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
		if forwarded != "" {
			parts := strings.Split(forwarded, ",")
			candidate, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1]))
			if err == nil {
				return candidate.Unmap().String()
			}
		}
	}
	return remote.String()
}

func (s *Server) trustedProxy(address netip.Addr) bool {
	for _, network := range s.config.TrustedProxies {
		if network.Contains(net.IP(address.AsSlice())) {
			return true
		}
	}
	return false
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(s.sessionCookieName()); err == nil {
		s.sessions.revoke(cookie.Value)
	}
	http.SetCookie(w, s.expiredSessionCookie())
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.authenticated(r); !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, ok := s.authenticated(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	session, _ := s.authenticated(r)
	skills, err := s.store.SearchSkills(r.Context(), store.SearchFilter{
		Query:    r.URL.Query().Get("q"),
		Category: r.URL.Query().Get("category"),
		Tag:      r.URL.Query().Get("tag"),
	})
	if err != nil {
		http.Error(w, "无法读取 Skill 列表", http.StatusInternalServerError)
		return
	}
	categories, err := s.store.Categories(r.Context(), false)
	if err != nil {
		http.Error(w, "无法读取分类", http.StatusInternalServerError)
		return
	}
	tags, err := s.store.Tags(r.Context(), false)
	if err != nil {
		http.Error(w, "无法读取标签", http.StatusInternalServerError)
		return
	}
	_, _ = io.WriteString(w, managementDocument(session.csrfToken, skills, categories, tags, r.URL.Query().Get("q"), r.URL.Query().Get("category"), r.URL.Query().Get("tag")))
}

func (s *Server) backupPage(w http.ResponseWriter, r *http.Request) {
	session := sessionFrom(r, s)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, backupDocument(session.csrfToken))
}

func (s *Server) exportBackup(w http.ResponseWriter, r *http.Request) {
	payload, err := s.store.ExportBackup(r.Context())
	if err != nil {
		http.Error(w, "无法生成完整备份", http.StatusInternalServerError)
		return
	}
	archive, err := backup.Build(payload, r.PostForm.Get("password"))
	if err != nil {
		http.Error(w, "无法生成完整备份", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="private-skill-hub-backup.zip"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) {
	password := r.PostForm.Get("password")
	archive, err := readUploadedFile(r, "backup", 512<<20)
	if err != nil {
		http.Error(w, "请上传有效的备份 ZIP", http.StatusBadRequest)
		return
	}
	if r.FormValue("confirm") != "restore" {
		http.Error(w, "请确认整库恢复", http.StatusBadRequest)
		return
	}
	payload, err := backup.Decode(archive, password, store.SchemaVersion())
	if err != nil {
		if errors.Is(err, backup.ErrWrongPassword) {
			http.Error(w, "备份密码不正确或备份已损坏", http.StatusUnprocessableEntity)
		} else if errors.Is(err, backup.ErrNewerBackup) {
			http.Error(w, "备份格式比当前程序更新，无法恢复", http.StatusConflict)
		} else {
			http.Error(w, "备份内容损坏或不兼容", http.StatusUnprocessableEntity)
		}
		return
	}
	if err := s.store.RestoreBackup(r.Context(), payload); err != nil {
		http.Error(w, "恢复备份失败，当前数据未改变", http.StatusUnprocessableEntity)
		return
	}
	http.Redirect(w, r, "/?restored=1", http.StatusSeeOther)
}

func readUploadedFile(r *http.Request, field string, limit int64) ([]byte, error) {
	file, _, err := r.FormFile(field)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("backup upload exceeds limit")
	}
	return data, nil
}

func (s *Server) requireBackupForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.authenticated(r)
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "authentication required"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupUploadBytes+1<<20)
		if err := r.ParseMultipartForm(maxBackupMultipartMemory); err != nil {
			http.Error(w, "无法读取备份内容", http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		provided := r.FormValue("_csrf")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(session.csrfToken)) != 1 {
			http.Error(w, "跨站请求校验失败", http.StatusForbidden)
			return
		}
		if r.FormValue("confirm") != "restore" {
			http.Error(w, "请确认整库恢复", http.StatusBadRequest)
			return
		}
		next(w, r)
	}
}

func backupDocument(csrfToken string) string {
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>备份与恢复 — 私人 Skill 仓库</title>
<p><a href="/">返回列表</a></p>
<h1>备份与恢复</h1>
<p>导出包含全部 Skill、历史版本、分类、标签和来源信息；不包含登录密码、会话、部署配置或分享链接。备份密码可选，但遗失后无法恢复加密备份。</p>
<form method="post" action="/backup/export">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<label>备份密码（可选） <input type="password" name="password" autocomplete="new-password"></label>
<button type="submit">下载完整备份</button>
</form>
<h2>恢复备份</h2>
<p>恢复会整库替换当前 Skill、版本、分类、标签和来源信息，并移除当前所有分享链接；登录状态与部署配置保持不变。请先确认当前内容已另行备份。</p>
<form method="post" action="/backup/restore" enctype="multipart/form-data">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<label>备份文件 <input type="file" name="backup" accept=".zip,application/zip" required></label>
<label>备份密码（若有） <input type="password" name="password" autocomplete="off"></label>
<label>确认 <input type="checkbox" name="confirm" value="restore" required></label>
<button type="submit">整库恢复</button>
</form>
</html>`
}

func (s *Server) repository(w http.ResponseWriter, r *http.Request) {
	repository, err := s.store.Repository(r.Context())
	if err != nil {
		http.Error(w, "无法读取资料库", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		ID          string `json:"id"`
		CreatedAt   string `json:"createdAt"`
		DisplayName string `json:"displayName"`
	}{ID: repository.ID, CreatedAt: repository.CreatedAt, DisplayName: repository.DisplayName})
}

func (s *Server) updateRepository(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var input struct {
		DisplayName string `json:"displayName"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		http.Error(w, "无法读取资料库设置", http.StatusBadRequest)
		return
	}
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	if len([]rune(input.DisplayName)) > 100 {
		http.Error(w, "资料库名称不能超过 100 个字符", http.StatusBadRequest)
		return
	}
	if err := s.store.SetDisplayName(r.Context(), input.DisplayName); err != nil {
		http.Error(w, "无法保存资料库设置", http.StatusInternalServerError)
		return
	}
	s.repository(w, r)
}

func (s *Server) newSkillPage(w http.ResponseWriter, r *http.Request) {
	session, _ := s.authenticated(r)
	categories, err := s.store.Categories(r.Context(), false)
	if err != nil {
		http.Error(w, "无法读取分类", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, newSkillDocument(session.csrfToken, categories))
}

func (s *Server) createSkill(w http.ResponseWriter, r *http.Request) {
	input := store.NewSkill{
		Name:     r.PostForm.Get("name"),
		Summary:  r.PostForm.Get("summary"),
		Category: r.PostForm.Get("category"),
		Markdown: r.PostForm.Get("description"),
	}
	input, err := store.ValidateNewSkill(input)
	if err != nil {
		http.Error(w, "请填写名称、简介、主分类和 SKILL.md", http.StatusBadRequest)
		return
	}
	skill, err := s.store.CreateSkill(r.Context(), input)
	if err != nil {
		if errors.Is(err, store.ErrInvalidSkill) {
			http.Error(w, "请填写名称、简介、主分类和 SKILL.md", http.StatusBadRequest)
			return
		}
		http.Error(w, "无法保存 Skill", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/skills/"+skill.ID, http.StatusSeeOther)
}

func (s *Server) editSkillPage(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	categories, err := s.store.Categories(r.Context(), false)
	if err != nil {
		http.Error(w, "无法读取分类", http.StatusInternalServerError)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, editSkillDocument(session.csrfToken, detail, categories))
}

func (s *Server) updateSkill(w http.ResponseWriter, r *http.Request) {
	expected, err := parseInt(r.PostForm.Get("version"))
	if err != nil || expected < 1 {
		http.Error(w, "缺少当前版本", http.StatusBadRequest)
		return
	}
	expectedRevision, err := parseInt(r.PostForm.Get("revision"))
	if err != nil || expectedRevision < 1 {
		http.Error(w, "缺少当前修订", http.StatusBadRequest)
		return
	}
	input := store.NewSkill{
		Name:     r.PostForm.Get("name"),
		Summary:  r.PostForm.Get("summary"),
		Category: r.PostForm.Get("category"),
		Markdown: r.PostForm.Get("description"),
	}
	if _, err := store.ValidateNewSkill(input); err != nil {
		http.Error(w, "请填写名称、简介、主分类和 SKILL.md", http.StatusBadRequest)
		return
	}
	_, err = s.store.UpdateSkill(r.Context(), r.PathValue("id"), expected, expectedRevision, input)
	if errors.Is(err, store.ErrVersionConflict) {
		http.Error(w, "版本已变化，请重新加载并比较后再保存", http.StatusConflict)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, store.ErrInvalidSkill) {
		http.Error(w, "请填写名称、简介、主分类和 SKILL.md", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "无法保存 Skill 修改", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/skills/"+r.PathValue("id"), http.StatusSeeOther)
}

func (s *Server) skillDetail(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	versions, err := s.store.ListSkillVersions(r.Context(), detail.ID)
	if err != nil {
		http.Error(w, "无法读取 Skill 版本", http.StatusInternalServerError)
		return
	}
	tags, err := s.store.TagsForSkill(r.Context(), detail.ID)
	if err != nil {
		http.Error(w, "无法读取 Skill 标签", http.StatusInternalServerError)
		return
	}
	detail.Tags = tags
	categories, err := s.store.Categories(r.Context(), false)
	if err != nil {
		http.Error(w, "无法读取分类", http.StatusInternalServerError)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, skillDetailDocument(session.csrfToken, detail, versions, categories))
}

func (s *Server) archiveSkill(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	expectedRevision, err := parseInt(r.PostForm.Get("revision"))
	if err != nil || expectedRevision < 1 {
		http.Error(w, "缺少当前修订", http.StatusBadRequest)
		return
	}
	if err := s.store.ArchiveSkill(r.Context(), detail.ID, expectedRevision); err != nil {
		if errors.Is(err, store.ErrVersionConflict) {
			http.Error(w, "条目已变化，请重新加载后再归档", http.StatusConflict)
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法归档 Skill", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/archive/"+detail.ID, http.StatusSeeOther)
}

func (s *Server) archiveList(w http.ResponseWriter, r *http.Request) {
	session, _ := s.authenticated(r)
	skills, err := s.store.ListArchivedSkills(r.Context())
	if err != nil {
		http.Error(w, "无法读取归档列表", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, archiveListDocument(session.csrfToken, skills))
}

func (s *Server) archivedSkill(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetArchivedSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	versions, err := s.store.ListSkillVersions(r.Context(), detail.ID)
	if err != nil {
		http.Error(w, "无法读取归档 Skill", http.StatusInternalServerError)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, archivedSkillDocument(session.csrfToken, detail, versions))
}

func (s *Server) deleteConfirmPage(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetArchivedSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, deleteConfirmDocument(session.csrfToken, detail))
}

func (s *Server) unarchiveSkill(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetArchivedSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	expectedRevision, err := parseInt(r.PostForm.Get("revision"))
	if err != nil || expectedRevision < 1 {
		http.Error(w, "缺少当前修订", http.StatusBadRequest)
		return
	}
	if err := s.store.UnarchiveSkill(r.Context(), detail.ID, expectedRevision); err != nil {
		if errors.Is(err, store.ErrVersionConflict) {
			http.Error(w, "条目已变化，请重新加载后再恢复", http.StatusConflict)
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法恢复归档 Skill", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/skills/"+detail.ID, http.StatusSeeOther)
}

func (s *Server) deleteActiveSkill(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteArchivedSkill(r.Context(), r.PathValue("id")); err != nil {
		if errors.Is(err, store.ErrSkillNotArchived) {
			http.Error(w, "必须先归档才能永久删除", http.StatusConflict)
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法删除 Skill", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) deleteArchivedSkill(w http.ResponseWriter, r *http.Request) {
	if r.PostForm.Get("confirm") != "DELETE" {
		http.Error(w, "请明确确认永久删除", http.StatusBadRequest)
		return
	}
	if err := s.store.DeleteArchivedSkill(r.Context(), r.PathValue("id")); err != nil {
		if errors.Is(err, store.ErrSkillNotArchived) {
			http.Error(w, "必须先归档才能永久删除", http.StatusConflict)
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法删除 Skill", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/archive", http.StatusSeeOther)
}

func (s *Server) skillVersion(w http.ResponseWriter, r *http.Request) {
	number, err := parseInt(r.PathValue("number"))
	if err != nil || number < 1 {
		http.NotFound(w, r)
		return
	}
	version, err := s.store.GetSkillVersion(r.Context(), r.PathValue("id"), number)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, skillVersionDocument(session.csrfToken, detail, version))
}

func (s *Server) restoreSkillPage(w http.ResponseWriter, r *http.Request) {
	number, err := parseInt(r.PathValue("number"))
	if err != nil || number < 1 {
		http.NotFound(w, r)
		return
	}
	version, err := s.store.GetSkillVersion(r.Context(), r.PathValue("id"), number)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, restoreSkillDocument(session.csrfToken, detail, version))
}

func (s *Server) restoreSkill(w http.ResponseWriter, r *http.Request) {
	sourceVersion, err := parseInt(r.PathValue("number"))
	if err != nil || sourceVersion < 1 {
		http.NotFound(w, r)
		return
	}
	expectedVersion, err := parseInt(r.PostForm.Get("version"))
	if err != nil || expectedVersion < 1 {
		http.Error(w, "缺少当前版本", http.StatusBadRequest)
		return
	}
	expectedRevision, err := parseInt(r.PostForm.Get("revision"))
	if err != nil || expectedRevision < 1 {
		http.Error(w, "缺少当前修订", http.StatusBadRequest)
		return
	}
	_, err = s.store.RestoreSkillVersion(r.Context(), r.PathValue("id"), sourceVersion, expectedVersion, expectedRevision)
	if errors.Is(err, store.ErrVersionConflict) {
		http.Error(w, "版本已变化，请重新加载并比较后再恢复", http.StatusConflict)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "无法恢复 Skill 版本", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/skills/"+r.PathValue("id"), http.StatusSeeOther)
}

func (s *Server) compareSkill(w http.ResponseWriter, r *http.Request) {
	if s.compareSkillVersion(w, r) {
		return
	}
}

func (s *Server) compareSkillVersion(w http.ResponseWriter, r *http.Request) bool {
	from, fromErr := parseInt(r.URL.Query().Get("from"))
	to, toErr := parseInt(r.URL.Query().Get("to"))
	if fromErr != nil || toErr != nil || from < 1 || to < 1 {
		http.Error(w, "请选择两个有效版本", http.StatusBadRequest)
		return true
	}
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	fromVersion, err := s.store.GetSkillVersion(r.Context(), detail.ID, from)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	toVersion, err := s.store.GetSkillVersion(r.Context(), detail.ID, to)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, compareDocument(session.csrfToken, detail, fromVersion, toVersion))
	return true
}

func (s *Server) downloadSkill(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	version := detail.Version
	files, err := s.store.SkillVersionFiles(r.Context(), detail.ID, version)
	if err != nil {
		http.Error(w, "无法读取 Skill 文件", http.StatusInternalServerError)
		return
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	directory := "skill-" + detail.ID
	for _, file := range files {
		header := &zip.FileHeader{Name: directory + "/" + file.Path, Method: zip.Deflate}
		header.SetMode(fileMode(file.Mode))
		entry, err := writer.CreateHeader(header)
		if err != nil {
			http.Error(w, "无法生成下载包", http.StatusInternalServerError)
			return
		}
		if _, err := entry.Write(file.Data); err != nil {
			http.Error(w, "无法生成下载包", http.StatusInternalServerError)
			return
		}
	}
	if err := writer.Close(); err != nil {
		http.Error(w, "无法生成下载包", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="skill.zip"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive.Bytes())
}

func (s *Server) shareList(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	links, err := s.store.ListShareLinks(r.Context(), detail.ID)
	if err != nil {
		http.Error(w, "无法读取分享链接", http.StatusInternalServerError)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, shareListDocument(session.csrfToken, detail, links, ""))
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	version, err := parseInt(r.PostForm.Get("version"))
	if err != nil || version < 1 {
		http.Error(w, "请选择要分享的版本", http.StatusBadRequest)
		return
	}
	if _, err := s.store.GetSkillVersion(r.Context(), detail.ID, version); err != nil {
		http.NotFound(w, r)
		return
	}
	lifetime, err := shareLifetime(r.PostForm.Get("expires_in"))
	if err != nil {
		http.Error(w, "分享有效期必须在 1 到 90 天之间", http.StatusBadRequest)
		return
	}
	token, err := randomToken()
	if err != nil {
		http.Error(w, "无法创建分享链接", http.StatusInternalServerError)
		return
	}
	now := s.sessions.now().UTC()
	expiresAt := now.Add(lifetime)
	id, err := randomShareID()
	if err != nil {
		http.Error(w, "无法创建分享链接", http.StatusInternalServerError)
		return
	}
	tokenHash := sha256HexString(token)
	if _, err := s.store.CreateShareLink(r.Context(), id, detail.ID, version, tokenHash, now.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano)); err != nil {
		http.Error(w, "无法创建分享链接", http.StatusInternalServerError)
		return
	}
	base := s.publicBaseURL()
	if base == "" {
		base = requestPublicBase(r)
	}
	capability := base + "/s/" + token
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, shareListDocument(sessionFrom(r, s).csrfToken, detail, mustShareLinks(s, r.Context(), detail.ID), capability))
}

func (s *Server) revokeShare(w http.ResponseWriter, r *http.Request) {
	detail, err := s.store.GetSkill(r.Context(), r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	id := r.PostForm.Get("share_id")
	if id == "" {
		http.Error(w, "无效的分享链接", http.StatusBadRequest)
		return
	}
	if err := s.store.RevokeShareLink(r.Context(), detail.ID, id, s.sessions.now().UTC().Format(time.RFC3339Nano)); err != nil && !errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "无法撤销分享链接", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/skills/"+detail.ID+"/shares", http.StatusSeeOther)
}

func (s *Server) sharedInstallPage(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.sharedSnapshot(w, r)
	if !ok {
		return
	}
	archive, err := buildShareArchive(snapshot)
	if err != nil {
		http.Error(w, "无法生成下载包", http.StatusInternalServerError)
		return
	}
	if prefersAgentManifest(r) {
		s.writeShareManifest(w, r, snapshot, archive)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Vary", "Accept")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	_, _ = io.WriteString(w, sharedInstallDocument(r, snapshot, archive, s.publicBaseURL()))
}

type shareManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	Name          string          `json:"name"`
	Summary       string          `json:"summary"`
	Version       int             `json:"version"`
	Files         []shareFileInfo `json:"files"`
	Package       sharePackage    `json:"package"`
}

type shareFileInfo struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type sharePackage struct {
	URL       string `json:"url"`
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

func prefersAgentManifest(r *http.Request) bool {
	jsonQuality, jsonMatched := preferredMediaQuality(r.Header.Get("Accept"), "application/json")
	htmlQuality, htmlMatched := preferredMediaQuality(r.Header.Get("Accept"), "text/html")
	if !jsonMatched || jsonQuality <= 0 {
		return false
	}
	return !htmlMatched || jsonQuality >= htmlQuality
}

func preferredMediaQuality(accept, wanted string) (float64, bool) {
	bestQuality := float64(-1)
	bestSpecificity := -1
	for _, entry := range strings.Split(accept, ",") {
		mediaType, parameters, _ := strings.Cut(strings.TrimSpace(entry), ";")
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))
		specificity := 0
		switch {
		case mediaType == wanted:
			specificity = 2
		case strings.HasSuffix(mediaType, "/*") && strings.HasPrefix(wanted, strings.TrimSuffix(mediaType, "*")):
			specificity = 1
		case mediaType == "*/*":
			specificity = 0
		default:
			continue
		}
		quality := 1.0
		for _, parameter := range strings.Split(parameters, ";") {
			name, value, found := strings.Cut(strings.TrimSpace(parameter), "=")
			if found && strings.EqualFold(strings.TrimSpace(name), "q") {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil || parsed < 0 || parsed > 1 {
					quality = 0
				} else {
					quality = parsed
				}
				break
			}
		}
		if specificity > bestSpecificity || (specificity == bestSpecificity && quality > bestQuality) {
			bestSpecificity = specificity
			bestQuality = quality
		}
	}
	return bestQuality, bestSpecificity >= 0
}

func (s *Server) writeShareManifest(w http.ResponseWriter, r *http.Request, snapshot store.SharedSnapshot, archive []byte) {
	files := make([]shareFileInfo, 0, len(snapshot.Files))
	for _, file := range snapshot.Files {
		sum := sha256.Sum256(file.Data)
		files = append(files, shareFileInfo{
			Path:   file.Path,
			Size:   int64(len(file.Data)),
			SHA256: hex.EncodeToString(sum[:]),
		})
	}
	archiveSum := sha256.Sum256(archive)
	base := s.publicBaseURL()
	if base == "" {
		base = requestPublicBase(r)
	}
	manifest := shareManifest{
		SchemaVersion: 1,
		Name:          snapshot.Name,
		Summary:       snapshot.Summary,
		Version:       snapshot.Link.Version,
		Files:         files,
		Package: sharePackage{
			URL:       strings.TrimRight(base, "/") + "/s/" + r.PathValue("token") + "/download",
			MediaType: "application/zip",
			Size:      int64(len(archive)),
			SHA256:    hex.EncodeToString(archiveSum[:]),
		},
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Vary", "Accept")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	_ = json.NewEncoder(w).Encode(manifest)
}

func shareListDocument(csrfToken string, detail store.SkillDetail, links []store.ShareLink, capability string) string {
	var items strings.Builder
	for _, link := range links {
		status := "有效至 " + link.ExpiresAt
		if link.RevokedAt != "" {
			status = "已撤销"
		}
		items.WriteString(`<li>v` + fmt.Sprint(link.Version) + ` — ` + escapeHTML(status) +
			` <form method="post" action="/skills/` + escapeHTML(detail.ID) + `/shares/revoke"><input type="hidden" name="_csrf" value="` + escapeHTML(csrfToken) +
			`"><input type="hidden" name="share_id" value="` + escapeHTML(link.ID) + `"><button type="submit">撤销</button></form></li>`)
	}
	created := ""
	if capability != "" {
		created = `<p role="status">新分享链接（只显示一次）：<a href="` + escapeHTML(capability) + `">` + escapeHTML(capability) + `</a></p>`
	}
	return `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>分享 · ` + escapeHTML(detail.Name) +
		`</title><h1>分享 ` + escapeHTML(detail.Name) + `</h1><p><a href="/skills/` + escapeHTML(detail.ID) + `">返回详情</a></p>` +
		`<form method="post" action="/skills/` + escapeHTML(detail.ID) + `/shares"><input type="hidden" name="_csrf" value="` + escapeHTML(csrfToken) +
		`"><label>固定版本 <input name="version" value="` + fmt.Sprint(detail.Version) + `"></label><label>有效期（天）<input name="expires_in" placeholder="7d"></label><button type="submit">创建只读链接</button></form>` +
		created + `<ul>` + items.String() + `</ul></html>`
}

func sharedInstallDocument(r *http.Request, snapshot store.SharedSnapshot, archive []byte, publicBase string) string {
	sum := sha256.Sum256(archive)
	var files strings.Builder
	for _, file := range snapshot.Files {
		files.WriteString(`<li>` + escapeHTML(file.Path) + `</li>`)
	}
	downloadURL := "/s/" + escapeHTML(r.PathValue("token")) + "/download"
	if publicBase != "" {
		downloadURL = strings.TrimRight(publicBase, "/") + downloadURL
	}
	return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="robots" content="noindex,nofollow,noarchive"><title>` +
		escapeHTML(snapshot.Name) + ` · 安装</title></head><body><h1>` + escapeHTML(snapshot.Name) + `</h1><p>` + escapeHTML(snapshot.Summary) +
		`</p><dl><dt>版本</dt><dd>v` + fmt.Sprint(snapshot.Link.Version) + `</dd><dt>ZIP SHA-256</dt><dd>` + hex.EncodeToString(sum[:]) +
		`</dd></dl><article>` + renderSafeMarkdown(snapshot.Markdown) + `</article><h2>文件清单</h2><ul>` + files.String() + `</ul><p>安装：下载 ZIP 并解压到支持本地 Skill 的工具目录。</p>` +
		`<a href="` + downloadURL + `" download>下载完整 ZIP</a><p>application/zip</p></body></html>`
}

func (s *Server) sharedDownload(w http.ResponseWriter, r *http.Request) {
	snapshot, ok := s.sharedSnapshot(w, r)
	if !ok {
		return
	}
	archive, err := buildShareArchive(snapshot)
	if err != nil {
		http.Error(w, "无法生成下载包", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="skill.zip"`)
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func (s *Server) sharedSnapshot(w http.ResponseWriter, r *http.Request) (store.SharedSnapshot, bool) {
	token := r.PathValue("token")
	if token == "" || len(token) > 256 {
		http.NotFound(w, r)
		return store.SharedSnapshot{}, false
	}
	snapshot, err := s.store.GetShareByTokenHash(r.Context(), sha256HexString(token))
	if err != nil {
		http.NotFound(w, r)
		return store.SharedSnapshot{}, false
	}
	expires, err := time.Parse(time.RFC3339Nano, snapshot.Link.ExpiresAt)
	if err != nil || !s.sessions.now().Before(expires) || snapshot.Link.RevokedAt != "" {
		http.NotFound(w, r)
		return store.SharedSnapshot{}, false
	}
	return snapshot, true
}

func (s *Server) publicBaseURL() string {
	if s.config.PublicBaseURL != nil {
		return strings.TrimRight(s.config.PublicBaseURL.String(), "/")
	}
	return ""
}

func sessionFrom(r *http.Request, s *Server) sessionState {
	session, _ := s.authenticated(r)
	return session
}

func requestPublicBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func mustShareLinks(s *Server, ctx context.Context, skillID string) []store.ShareLink {
	links, _ := s.store.ListShareLinks(ctx, skillID)
	return links
}

func shareLifetime(raw string) (time.Duration, error) {
	if raw == "" {
		return 7 * 24 * time.Hour, nil
	}
	if strings.HasSuffix(raw, "d") {
		var days int
		if _, err := fmt.Sscanf(raw, "%dd", &days); err != nil || days < 1 || days > 90 || fmt.Sprintf("%dd", days) != raw {
			return 0, errors.New("invalid share lifetime")
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration < time.Second || duration > 90*24*time.Hour {
		return 0, errors.New("invalid share lifetime")
	}
	return duration, nil
}

func randomShareID() (string, error) {
	id, err := randomToken()
	if err != nil {
		return "", err
	}
	return id, nil
}

func sha256HexString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", sum[:])
}

func buildShareArchive(snapshot store.SharedSnapshot) ([]byte, error) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	directory := "skill-" + snapshot.Link.SkillID
	for _, file := range snapshot.Files {
		header := &zip.FileHeader{Name: directory + "/" + file.Path, Method: zip.Deflate}
		header.SetMode(fileMode(file.Mode))
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(file.Data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func (s *Server) organizePage(w http.ResponseWriter, r *http.Request) {
	categories, err := s.store.Categories(r.Context(), true)
	if err != nil {
		http.Error(w, "无法读取分类", http.StatusInternalServerError)
		return
	}
	tags, err := s.store.Tags(r.Context(), true)
	if err != nil {
		http.Error(w, "无法读取标签", http.StatusInternalServerError)
		return
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, organizeDocument(session.csrfToken, categories, tags))
}

func (s *Server) createCategory(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无法读取分类", http.StatusBadRequest)
		return
	}
	if _, err := s.store.CreateCategory(r.Context(), r.PostForm.Get("name")); err != nil {
		http.Error(w, "无法保存分类", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/organize", http.StatusSeeOther)
}

func (s *Server) organizeCategoryAction(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无法读取分类", http.StatusBadRequest)
		return
	}
	action := r.PostForm.Get("action")
	if action == "" && r.PostForm.Get("name") != "" {
		action = "create"
	}
	switch action {
	case "create":
		if _, err := s.store.CreateCategory(r.Context(), r.PostForm.Get("name")); err != nil {
			http.Error(w, "无法保存分类", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/organize", http.StatusSeeOther)
	case "rename":
		err := s.store.RenameCategory(r.Context(), r.PostForm.Get("name"), r.PostForm.Get("new_name"))
		switch {
		case errors.Is(err, store.ErrEntityNotFound):
			http.NotFound(w, r)
		case err != nil:
			http.Error(w, "无法改名分类", http.StatusBadRequest)
		default:
			http.Redirect(w, r, "/organize", http.StatusSeeOther)
		}
	case "stop":
		err := s.store.StopCategory(r.Context(), r.PostForm.Get("name"))
		switch {
		case errors.Is(err, store.ErrCategoryInUse):
			http.Error(w, "仍被有效 Skill 使用的分类不能停用", http.StatusConflict)
		case errors.Is(err, store.ErrEntityNotFound):
			http.NotFound(w, r)
		case err != nil:
			http.Error(w, "无法停用分类", http.StatusInternalServerError)
		default:
			http.Redirect(w, r, "/organize", http.StatusSeeOther)
		}
	default:
		http.Error(w, "未知分类操作", http.StatusBadRequest)
	}
}

func (s *Server) organizeTagAction(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无法读取标签", http.StatusBadRequest)
		return
	}
	switch r.PostForm.Get("action") {
	case "create":
		if _, err := s.store.CreateTag(r.Context(), r.PostForm.Get("name")); err != nil {
			http.Error(w, "无法保存标签", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/organize", http.StatusSeeOther)
	case "stop":
		err := s.store.StopTag(r.Context(), r.PostForm.Get("name"))
		switch {
		case errors.Is(err, store.ErrCategoryInUse):
			http.Error(w, "仍被有效 Skill 使用的标签不能停用", http.StatusConflict)
		case errors.Is(err, store.ErrEntityNotFound):
			http.NotFound(w, r)
		case err != nil:
			http.Error(w, "无法停用标签", http.StatusInternalServerError)
		default:
			http.Redirect(w, r, "/organize", http.StatusSeeOther)
		}
	default:
		http.Error(w, "未知标签操作", http.StatusBadRequest)
	}
}

func (s *Server) setSkillTags(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无法读取标签", http.StatusBadRequest)
		return
	}
	raw := r.PostForm["tags"]
	var names []string
	for _, value := range raw {
		names = append(names, strings.Split(value, ",")...)
	}
	if err := s.store.SetSkillTags(r.Context(), r.PathValue("id"), names); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法保存标签", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/skills/"+r.PathValue("id"), http.StatusSeeOther)
}

func (s *Server) moveSkillCategory(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "无法读取分类", http.StatusBadRequest)
		return
	}
	if err := s.store.MoveSkillCategory(r.Context(), r.PathValue("id"), r.PostForm.Get("category")); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法调整分类", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/skills/"+r.PathValue("id"), http.StatusSeeOther)
}

func fileMode(value uint32) os.FileMode {
	mode := os.FileMode(value & 0o777)
	if mode == 0 {
		return 0o644
	}
	return mode
}

type stagedScan struct {
	Expires    time.Time
	Snapshot   importers.Snapshot
	SourceKind string
	GitHub     *githubimporter.Source
}

type scanStore struct {
	mu    sync.Mutex
	items map[string]stagedScan
}

func (s *scanStore) put(snapshot importers.Snapshot, kind string) string {
	id := snapshot.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, item := range s.items {
		if !now.Before(item.Expires) {
			delete(s.items, key)
		}
	}
	s.items[id] = stagedScan{Expires: now.Add(30 * time.Minute), Snapshot: snapshot, SourceKind: kind}
	return id
}

func (s *scanStore) get(id string) (stagedScan, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok || !time.Now().Before(item.Expires) {
		delete(s.items, id)
		return stagedScan{}, false
	}
	return item, true
}

func (s *scanStore) setGitHub(id string, source githubimporter.Source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok {
		return
	}
	item.GitHub = &source
	s.items[id] = item
}

func (s *Server) importPage(w http.ResponseWriter, r *http.Request) {
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, importPageDocument(session.csrfToken, s.config.ImportRoot != ""))
}

func (s *Server) requireImportForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.authenticated(r)
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
		if err := r.ParseMultipartForm(48 << 20); err != nil && len(r.PostForm) == 0 {
			http.Error(w, "无法读取导入请求", http.StatusBadRequest)
			return
		}
		provided := r.Header.Get("X-CSRF-Token")
		if provided == "" {
			provided = r.PostForm.Get("_csrf")
		}
		if subtle.ConstantTimeCompare([]byte(provided), []byte(session.csrfToken)) != 1 {
			http.Error(w, "跨站请求校验失败", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) scanImport(w http.ResponseWriter, r *http.Request) {
	limits := importers.Limits{MaxFileBytes: s.config.ImportLimits.MaxFileBytes, MaxTotalBytes: s.config.ImportLimits.MaxTotalBytes, MaxFiles: s.config.ImportLimits.MaxFiles}
	var snapshot importers.Snapshot
	var kind string
	var err error
	var githubSource *githubimporter.Source
	if rawURL := strings.TrimSpace(r.FormValue("github_url")); rawURL != "" {
		parsed, parseErr := githubimporter.ParsePublicURL(rawURL)
		if parseErr != nil {
			http.Error(w, "请输入公开 GitHub 仓库或目录地址", http.StatusBadRequest)
			return
		}
		client := githubimporter.NewClient(s.config.GitHubAPIBase)
		scanned, source, scanErr := client.Scan(r.Context(), parsed, limits)
		if scanErr != nil {
			status := http.StatusBadGateway
			if errors.Is(scanErr, importers.ErrTooLarge) || errors.Is(scanErr, importers.ErrUnsafePackage) || errors.Is(scanErr, githubimporter.ErrInvalidURL) {
				status = http.StatusBadRequest
			}
			http.Error(w, "无法从公开 GitHub 扫描: "+scanErr.Error(), status)
			return
		}
		snapshot = scanned
		githubSource = &source
		kind = "github"
	} else if header, _, formErr := r.FormFile("archive"); formErr == nil {
		defer header.Close()
		var file *os.File
		file, err = os.CreateTemp("", "skill-import-*.zip")
		if err != nil {
			http.Error(w, "无法保存上传的 ZIP", http.StatusInternalServerError)
			return
		}
		path := file.Name()
		defer os.Remove(path)
		if _, err = io.Copy(file, header); err == nil {
			err = file.Close()
		}
		if err == nil {
			snapshot, err = importers.ScanZIP(path, limits)
		}
		kind = "zip"
	} else if s.config.ImportRoot != "" {
		requested := strings.TrimSpace(r.FormValue("directory"))
		if requested == "" {
			requested = "."
		}
		if filepath.IsAbs(requested) || strings.HasPrefix(requested, "/") || strings.HasPrefix(requested, "\\") || strings.Contains(requested, "..") {
			http.Error(w, "导入目录名无效", http.StatusBadRequest)
			return
		}
		requested = strings.ReplaceAll(requested, "\\", "/")
		snapshot, err = importers.ScanDirectoryWithin(s.config.ImportRoot, requested, limits)
		kind = "directory"
	} else {
		http.Error(w, "请上传 ZIP 或配置本地导入目录", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "无法扫描导入包: "+err.Error(), http.StatusBadRequest)
		return
	}
	scanID := s.scans.put(snapshot, kind)
	if githubSource != nil {
		s.scans.setGitHub(scanID, *githubSource)
	}
	session, _ := s.authenticated(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, importScanDocument(scanID, session.csrfToken, snapshot.Candidates, kind))
}

func (s *Server) importSelected(w http.ResponseWriter, r *http.Request) {
	scan, ok := s.scans.get(r.FormValue("scan"))
	if !ok {
		http.Error(w, "导入候选已过期，请重新扫描", http.StatusBadRequest)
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
		http.Error(w, "请选择要导入的候选 Skill", http.StatusBadRequest)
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
	existingID := ""
	if mode != "new" && mode != "version" {
		matches, err := s.store.FindSkillsByName(r.Context(), name)
		if err != nil {
			http.Error(w, "无法检查同名 Skill", http.StatusInternalServerError)
			return
		}
		if len(matches) > 0 {
			session, _ := s.authenticated(r)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, duplicateImportDocument(session.csrfToken, scan.Snapshot.ID, root, name, summary, category, matches))
			return
		}
	}
	if mode == "version" {
		existingID = r.FormValue("existing")
		if existingID == "" {
			http.Error(w, "请选择要追加版本的现有 Skill", http.StatusBadRequest)
			return
		}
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
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "无法保存导入的 Skill", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/skills/"+skill.ID, http.StatusSeeOther)
}

func githubSourceRepositoryURL(source *githubimporter.Source) string {
	if source == nil {
		return ""
	}
	return source.RepositoryURL
}

func githubSourceDirectory(source *githubimporter.Source, root string) string {
	if source == nil {
		return ""
	}
	if source.Directory == "" {
		if root == "" {
			return "."
		}
		return root
	}
	if root == "" {
		return source.Directory
	}
	return strings.TrimRight(source.Directory, "/") + "/" + root
}

func githubSourceCommit(source *githubimporter.Source) string {
	if source == nil || source.Commit == "" {
		return ""
	}
	return source.Commit
}

func githubSourceURL(source *githubimporter.Source, root string) string {
	if source == nil {
		return ""
	}
	return source.RepositoryURL + "/tree/" + source.Commit + "/" + githubSourceDirectory(source, root)
}

func duplicateImportDocument(csrfToken, scanID, candidate, name, summary, category string, matches []store.Skill) string {
	var options strings.Builder
	for _, match := range matches {
		options.WriteString(`<option value="` + escapeHTML(match.ID) + `">` + escapeHTML(match.Name) + ` — ` + escapeHTML(match.Category) + `</option>`)
	}
	return `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>同名 Skill</title>
<h1>发现同名 Skill</h1>
<form method="post" action="/skills/import"><input type="hidden" name="_csrf" value="` + csrfToken + `"><input type="hidden" name="scan" value="` + escapeHTML(scanID) + `"><input type="hidden" name="candidate" value="` + escapeHTML(candidate) + `"><input type="hidden" name="name" value="` + escapeHTML(name) + `"><input type="hidden" name="summary" value="` + escapeHTML(summary) + `"><input type="hidden" name="category" value="` + escapeHTML(category) + `">
<button type="submit" name="mode" value="new">新增独立 Skill</button></form>
<form method="post" action="/skills/import"><input type="hidden" name="_csrf" value="` + csrfToken + `"><input type="hidden" name="scan" value="` + escapeHTML(scanID) + `"><input type="hidden" name="candidate" value="` + escapeHTML(candidate) + `"><input type="hidden" name="name" value="` + escapeHTML(name) + `"><input type="hidden" name="summary" value="` + escapeHTML(summary) + `"><input type="hidden" name="category" value="` + escapeHTML(category) + `"><select name="existing">` + options.String() + `</select><button type="submit" name="mode" value="version">追加为版本</button></form>
</html>`
}

func importPageDocument(csrfToken string, hasDirectoryRoot bool) string {
	directory := ""
	if hasDirectoryRoot {
		directory = `<label>服务器允许目录中的相对路径 <input name="directory" placeholder="."></label><button type="submit" name="source" value="directory">扫描目录</button>`
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>导入 Skill — 私人 Skill 仓库</title>
<p><a href="/">返回列表</a></p>
<h1>导入 Skill</h1>
<form method="post" action="/skills/import/scan" enctype="multipart/form-data">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<label>ZIP <input type="file" name="archive" accept=".zip,application/zip"></label>
<button type="submit" name="source" value="zip">扫描 ZIP</button>
</form>
<form method="post" action="/skills/import/scan">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
` + directory + `
</form>
<form method="post" action="/skills/import/scan">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<label>公开 GitHub 仓库或目录地址 <input type="url" name="github_url" placeholder="https://github.com/owner/repo/tree/main/skills"></label>
<button type="submit">扫描 GitHub</button>
</form>
</html>`
}

func importScanDocument(scanID, csrfToken string, candidates []importers.Candidate, kind string) string {
	var items strings.Builder
	for _, candidate := range candidates {
		items.WriteString(`<li><strong>` + escapeHTML(candidate.Name) + `</strong> <small>` + escapeHTML(candidate.Root) + `</small> ` +
			`<form method="post" action="/skills/import"><input type="hidden" name="_csrf" value="` + csrfToken + `"><input type="hidden" name="scan" value="` + escapeHTML(scanID) + `"><input type="hidden" name="candidate" value="` + escapeHTML(candidate.Root) + `"><button type="submit">确认导入</button></form></li>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<title>选择要导入的 Skill</title>
<p><a href="/skills/import">重新扫描</a></p>
<h1>选择要导入的 Skill</h1>
<p>来源：` + escapeHTML(kind) + `</p>
<ul>` + items.String() + `</ul>
</html>`
}

func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.authenticated(r); !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "authentication required"})
			return
		}
		next(w, r)
	}
}

func (s *Server) requirePageSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.authenticated(r); !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (s *Server) requireCSRF(next http.HandlerFunc) http.HandlerFunc {
	return s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.authenticated(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, err := readLimitedBody(r.Body, 16<<10)
		if err != nil {
			http.Error(w, "请求内容过大", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "无法读取请求", http.StatusBadRequest)
				return
			}
		}
		provided := r.Header.Get("X-CSRF-Token")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(session.csrfToken)) != 1 {
			http.Error(w, "跨站请求校验失败", http.StatusForbidden)
			return
		}
		next(w, r)
	})
}

func readLimitedBody(body io.Reader, limit int64) ([]byte, error) {
	limited := io.LimitReader(body, limit+1)
	content, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > limit {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	return content, nil
}

func (s *Server) requireSkillForm(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.authenticated(r)
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "authentication required"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "无法读取 Skill 内容", http.StatusBadRequest)
			return
		}
		provided := r.PostForm.Get("_csrf")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(session.csrfToken)) != 1 {
			http.Error(w, "跨站请求校验失败", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) requireRestoreForm(next http.HandlerFunc) http.HandlerFunc {
	return s.requireSkillForm(next)
}

func (s *Server) authenticated(r *http.Request) (sessionState, bool) {
	cookie, err := r.Cookie(s.sessionCookieName())
	if err != nil {
		return sessionState{}, false
	}
	return s.sessions.valid(cookie.Value)
}

func (s *Server) sessionCookieName() string {
	if s.config.LocalHTTP {
		return "skill-web-session"
	}
	return hostSessionCookieName
}

func (s *Server) sessionCookie(raw string, expires time.Time) *http.Cookie {
	return &http.Cookie{
		Name:     s.sessionCookieName(),
		Value:    raw,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int((s.config.SessionLifetime + time.Second - 1) / time.Second),
		HttpOnly: true,
		Secure:   !s.config.LocalHTTP,
		SameSite: http.SameSiteStrictMode,
	}
}

func (s *Server) expiredSessionCookie() *http.Cookie {
	cookie := s.sessionCookie("", time.Unix(1, 0))
	cookie.MaxAge = -1
	return cookie
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.config.LocalHTTP {
			trusted := s.trustsForwardedHeaders(r.RemoteAddr)
			healthProbe := r.URL.Path == "/healthz" && isLoopbackPeer(r.RemoteAddr)
			if !trusted && !healthProbe {
				http.Error(w, "仅接受受信任反向代理转发", http.StatusForbidden)
				return
			}
			if !healthProbe && strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")) != "https" {
				http.Error(w, "必须通过 HTTPS 入口访问", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		policy := "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
		if r.URL.Path == "/app" || strings.HasPrefix(r.URL.Path, "/app/") || r.URL.Path == "/login" || r.URL.Path == "/login/assets/login.css" {
			policy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
		}
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func isLoopbackPeer(remoteAddress string) bool {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		host = remoteAddress
	}
	remote, err := netip.ParseAddr(host)
	return err == nil && remote.Unmap().IsLoopback()
}

// trustsForwardedHeaders reports whether X-Forwarded-* headers from the peer
// may be honored. Without configured proxies every peer is trusted; the
// operator is then expected to expose the port only to the reverse proxy.
func (s *Server) trustsForwardedHeaders(remoteAddress string) bool {
	return len(s.config.TrustedProxies) == 0 || s.trustedPeer(remoteAddress)
}

func (s *Server) trustedPeer(remoteAddress string) bool {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		host = remoteAddress
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return s.trustedProxy(remote.Unmap())
}

type sessionStore struct {
	mu       sync.Mutex
	sessions map[[32]byte]sessionState
	lifetime time.Duration
	now      func() time.Time
}

type sessionState struct {
	expires   time.Time
	csrfToken string
}

func randomToken() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(value)
	return raw, nil
}

func (s *sessionStore) create() (string, string, time.Time, error) {
	raw, err := randomToken()
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("generate session: %w", err)
	}
	csrfToken, err := randomToken()
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("generate CSRF token: %w", err)
	}
	hash := sha256.Sum256([]byte(raw))
	expires := s.now().Add(s.lifetime)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpiredLocked()
	s.sessions[hash] = sessionState{expires: expires, csrfToken: csrfToken}
	return raw, csrfToken, expires, nil
}

func (s *sessionStore) valid(raw string) (sessionState, bool) {
	hash := sha256.Sum256([]byte(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	session, exists := s.sessions[hash]
	if !exists {
		return sessionState{}, false
	}
	if !s.now().Before(session.expires) {
		delete(s.sessions, hash)
		return sessionState{}, false
	}
	return session, true
}

func (s *sessionStore) revoke(raw string) {
	hash := sha256.Sum256([]byte(raw))
	s.mu.Lock()
	delete(s.sessions, hash)
	s.mu.Unlock()
}

func (s *sessionStore) removeExpiredLocked() {
	now := s.now()
	for hash, session := range s.sessions {
		if !now.Before(session.expires) {
			delete(s.sessions, hash)
		}
	}
}

func managementDocument(csrfToken string, skills []store.Skill, categories []store.Category, tags []store.Tag, query, selectedCategory, selectedTag string) string {
	var list strings.Builder
	for _, skill := range skills {
		tagLabel := ""
		if len(skill.Tags) > 0 {
			tagLabel = ` [` + escapeHTML(strings.Join(skill.Tags, ", ")) + `]`
		}
		list.WriteString(`<li><a href="/skills/` + skill.ID + `">` + escapeHTML(skill.Name) + `</a> — ` + escapeHTML(skill.Category) + tagLabel + `</li>`)
	}
	var categoryOptions strings.Builder
	categoryOptions.WriteString(`<option value="">全部分类</option>`)
	for _, category := range categories {
		if !category.Active {
			continue
		}
		selected := ""
		if category.Name == selectedCategory {
			selected = " selected"
		}
		categoryOptions.WriteString(`<option value="` + escapeHTML(category.Name) + `"` + selected + `>` + escapeHTML(category.Name) + `</option>`)
	}
	var tagOptions strings.Builder
	tagOptions.WriteString(`<option value="">全部标签</option>`)
	for _, tag := range tags {
		if !tag.Active {
			continue
		}
		selected := ""
		if tag.Name == selectedTag {
			selected = " selected"
		}
		tagOptions.WriteString(`<option value="` + escapeHTML(tag.Name) + `"` + selected + `>` + escapeHTML(tag.Name) + `</option>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>私人 Skill 仓库</title>
<h1>私人 Skill 仓库</h1>
<nav><a href="/skills/new">新增 Skill</a> <a href="/organize">管理分类和标签</a> <a href="/archive">归档</a> <a href="/backup">备份与恢复</a></nav>
<form method="get" action="/"><label>搜索 <input name="q" value="` + escapeHTML(query) + `"></label><select name="category">` + categoryOptions.String() + `</select><select name="tag">` + tagOptions.String() + `</select><button type="submit">筛选</button></form>
<ul>` + list.String() + `</ul>
</html>`
}

func organizeDocument(csrfToken string, categories []store.Category, tags []store.Tag) string {
	var categoryItems, tagItems strings.Builder
	for _, category := range categories {
		categoryItems.WriteString(`<li>` + escapeHTML(category.Name) + `<form method="post" action="/organize/categories"><input type="hidden" name="_csrf" value="` + csrfToken + `"><input type="hidden" name="action" value="stop"><input type="hidden" name="name" value="` + escapeHTML(category.Name) + `"><button type="submit">停用</button></form></li>`)
	}
	for _, tag := range tags {
		if !tag.Active {
			continue
		}
		tagItems.WriteString(`<li>` + escapeHTML(tag.Name) + `<form method="post" action="/organize/tags"><input type="hidden" name="_csrf" value="` + csrfToken + `"><input type="hidden" name="action" value="stop"><input type="hidden" name="name" value="` + escapeHTML(tag.Name) + `"><button type="submit">停用</button></form></li>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>分类和标签 — 私人 Skill 仓库</title>
<p><a href="/">返回列表</a></p>
<h1>分类和标签</h1>
<h2>主分类</h2>
<ul>` + categoryItems.String() + `</ul>
<form method="post" action="/organize/categories"><input type="hidden" name="_csrf" value="` + csrfToken + `"><label>新分类 <input name="name" required maxlength="80"></label><button type="submit">新增分类</button></form>
<h2>标签</h2>
<ul>` + tagItems.String() + `</ul>
<form method="post" action="/organize/tags"><input type="hidden" name="_csrf" value="` + csrfToken + `"><label>新标签 <input name="name" required maxlength="80"></label><button type="submit" name="action" value="create">新增标签</button></form>
</html>`
}

func newSkillDocument(csrfToken string, categories []store.Category) string {
	var options strings.Builder
	for _, category := range categories {
		if !category.Active {
			continue
		}
		options.WriteString(`<option value="` + escapeHTML(category.Name) + `">` + escapeHTML(category.Name) + `</option>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>新增 Skill — 私人 Skill 仓库</title>
<h1>新增 Skill</h1>
<form method="post" action="/skills">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<label>名称 <input name="name" required maxlength="120"></label>
<label>简介 <textarea name="summary" required maxlength="500"></textarea></label>
<label>主分类 <select name="category" required><option value="">请选择主分类</option>` + options.String() + `</select></label>
<label>SKILL.md <textarea name="description" required></textarea></label>
<button type="submit">保存第一版</button>
</form>
</html>`
}

func skillDetailDocument(csrfToken string, detail store.SkillDetail, versions []store.SkillVersion, categories []store.Category) string {
	source := detail.Source
	if source == "web" {
		source = "网页创建"
	} else if strings.HasPrefix(source, "restored:") {
		source = "恢复自 v" + strings.TrimPrefix(source, "restored:")
	}
	provenance := ""
	if detail.SourceRepositoryURL != "" {
		provenance = `<dl><dt>来源仓库</dt><dd>` + escapeHTML(detail.SourceRepositoryURL) +
			`</dd><dt>目录</dt><dd>` + escapeHTML(detail.SourceDirectory) +
			`</dd><dt>固定提交</dt><dd>` + escapeHTML(detail.SourceCommit) +
			`</dd><dt>来源地址</dt><dd>` + escapeHTML(detail.SourceURL) +
			`</dd><dt>导入时间</dt><dd>` + escapeHTML(detail.SourceImportedAt) + `</dd></dl>`
	}
	var categoryOptions strings.Builder
	for _, category := range categories {
		if !category.Active {
			continue
		}
		selected := ""
		if category.Name == detail.Category {
			selected = " selected"
		}
		categoryOptions.WriteString(`<option value="` + escapeHTML(category.Name) + `"` + selected + `>` + escapeHTML(category.Name) + `</option>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>` + escapeHTML(detail.Name) + ` — 私人 Skill 仓库</title>
<p><a href="/">返回列表</a></p>
<h1>` + escapeHTML(detail.Name) + `</h1>
<p>` + escapeHTML(detail.Summary) + `</p>
<dl><dt>主分类</dt><dd>` + escapeHTML(detail.Category) + `</dd><dt>标签</dt><dd>` + escapeHTML(strings.Join(detail.Tags, ", ")) + `</dd><dt>当前版本</dt><dd>v` + fmt.Sprint(detail.Version) + `</dd><dt>创建方式</dt><dd>` + escapeHTML(source) + `</dd></dl>
` + provenance + `
<a href="/skills/` + escapeHTML(detail.ID) + `/download">下载 ZIP</a>
<a href="/skills/` + escapeHTML(detail.ID) + `/edit">编辑当前版本</a>
<a href="/skills/` + escapeHTML(detail.ID) + `/versions/` + fmt.Sprint(detail.Version) + `">查看当前版本</a>
<form method="post" action="/skills/` + escapeHTML(detail.ID) + `/tags"><input type="hidden" name="_csrf" value="` + csrfToken + `"><label>标签（逗号分隔）<input name="tags" value="` + escapeHTML(strings.Join(detail.Tags, ", ")) + `"></label><button type="submit">保存标签</button></form>
<form method="post" action="/skills/` + escapeHTML(detail.ID) + `/move"><input type="hidden" name="_csrf" value="` + csrfToken + `"><label>调整主分类 <select name="category">` + categoryOptions.String() + `</select></label><button type="submit">保存归类</button></form>
<form method="post" action="/skills/` + escapeHTML(detail.ID) + `/archive">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<input type="hidden" name="revision" value="` + fmt.Sprint(detail.Revision) + `">
<button type="submit">归档</button>
</form>
<nav aria-label="版本历史">` + versionHistoryLinks(detail.ID, versions) + `</nav>
` + versionCompareForm(detail.ID, versions) + `
<article>` + renderSafeMarkdown(detail.SkillMarkdown) + `</article>
</html>`
}

func archiveListDocument(csrfToken string, skills []store.Skill) string {
	var list strings.Builder
	for _, skill := range skills {
		list.WriteString(`<li><a href="/archive/` + escapeHTML(skill.ID) + `">` + escapeHTML(skill.Name) + `</a></li>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>归档 — 私人 Skill 仓库</title>
<p><a href="/">返回列表</a></p>
<h1>归档</h1>
<ul>` + list.String() + `</ul>
</html>`
}

func archivedSkillDocument(csrfToken string, detail store.SkillDetail, versions []store.SkillVersion) string {
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>` + escapeHTML(detail.Name) + ` — 已归档</title>
<p><a href="/archive">返回归档列表</a></p>
<h1>` + escapeHTML(detail.Name) + `</h1>
<p>此 Skill 已归档；内容仍保留，但不能正常使用。</p>
<dl><dt>主分类</dt><dd>` + escapeHTML(detail.Category) + `</dd><dt>当前版本</dt><dd>v` + fmt.Sprint(detail.Version) + `</dd></dl>
<form method="post" action="/archive/` + escapeHTML(detail.ID) + `/unarchive">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<input type="hidden" name="revision" value="` + fmt.Sprint(detail.Revision) + `">
<button type="submit">取消归档</button>
</form>
<p><a href="/archive/` + escapeHTML(detail.ID) + `/delete">永久删除</a></p>
<nav aria-label="版本历史">` + versionHistoryLinks(detail.ID, versions) + `</nav>
<article>` + renderSafeMarkdown(detail.SkillMarkdown) + `</article>
</html>`
}

func deleteConfirmDocument(csrfToken string, detail store.SkillDetail) string {
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>确认永久删除</title>
<p><a href="/archive/` + escapeHTML(detail.ID) + `">返回归档详情</a></p>
<h1>确认永久删除</h1>
<p>永久删除 “` + escapeHTML(detail.Name) + `” 会清除全部版本和文件，无法通过取消归档或版本恢复找回。</p>
<form method="post" action="/archive/` + escapeHTML(detail.ID) + `/delete">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<input type="hidden" name="confirm" value="DELETE">
<button type="submit">确认永久删除</button>
</form>
</html>`
}

func versionCompareForm(skillID string, versions []store.SkillVersion) string {
	if len(versions) < 2 {
		return ""
	}
	var options strings.Builder
	for _, version := range versions {
		options.WriteString(`<option value="` + fmt.Sprint(version.Number) + `">v` + fmt.Sprint(version.Number) + `</option>`)
	}
	return `<form method="get" action="/skills/` + escapeHTML(skillID) + `/compare"><label>比较版本 <select name="from">` + options.String() + `</select></label><label>到 <select name="to">` + options.String() + `</select></label><button type="submit">比较</button></form>`
}

func versionHistoryLinks(skillID string, versions []store.SkillVersion) string {
	var links strings.Builder
	for _, version := range versions {
		links.WriteString(`<a href="/skills/` + escapeHTML(skillID) + `/versions/` + fmt.Sprint(version.Number) + `">v` + fmt.Sprint(version.Number) + `</a> `)
	}
	return links.String()
}

func editSkillDocument(csrfToken string, detail store.SkillDetail, categories []store.Category) string {
	var options strings.Builder
	for _, category := range categories {
		if !category.Active {
			continue
		}
		selected := ""
		if category.Name == detail.Category {
			selected = " selected"
		}
		options.WriteString(`<option value="` + escapeHTML(category.Name) + `"` + selected + `>` + escapeHTML(category.Name) + `</option>`)
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>编辑 ` + escapeHTML(detail.Name) + ` — 私人 Skill 仓库</title>
<p><a href="/skills/` + escapeHTML(detail.ID) + `">返回详情</a></p>
<h1>编辑 ` + escapeHTML(detail.Name) + `</h1>
<p>基于 v` + fmt.Sprint(detail.Version) + ` 编辑；保存内容会生成新版本。</p>
<p><a href="/skills/` + escapeHTML(detail.ID) + `">取消</a></p>
<form method="post" action="/skills/` + escapeHTML(detail.ID) + `/edit">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<input type="hidden" name="version" value="` + fmt.Sprint(detail.Version) + `">
<input type="hidden" name="revision" value="` + fmt.Sprint(detail.Revision) + `">
<label>名称 <input name="name" value="` + escapeHTML(detail.Name) + `" required maxlength="120"></label>
<label>简介 <textarea name="summary" required maxlength="500">` + escapeHTML(detail.Summary) + `</textarea></label>
<label>主分类 <select name="category" required><option value="">请选择主分类</option>` + options.String() + `</select></label>
<label>SKILL.md <textarea name="description" required>` + escapeHTML(detail.SkillMarkdown) + `</textarea></label>
<button type="submit">保存新版本</button>
</form>
</html>`
}

func skillVersionDocument(csrfToken string, detail store.SkillDetail, version store.SkillVersion) string {
	source := version.Source
	if version.RestoredFrom > 0 {
		source = fmt.Sprintf("恢复自 v%d", version.RestoredFrom)
	} else if source == "web" {
		source = "网页创建"
	}
	provenance := ""
	if version.SourceRepositoryURL != "" {
		provenance = `<dl><dt>来源仓库</dt><dd>` + escapeHTML(version.SourceRepositoryURL) +
			`</dd><dt>目录</dt><dd>` + escapeHTML(version.SourceDirectory) +
			`</dd><dt>固定提交</dt><dd>` + escapeHTML(version.SourceCommit) +
			`</dd><dt>来源地址</dt><dd>` + escapeHTML(version.SourceURL) +
			`</dd><dt>导入时间</dt><dd>` + escapeHTML(version.SourceImportedAt) + `</dd></dl>`
	}
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>` + escapeHTML(detail.Name) + ` v` + fmt.Sprint(version.Number) + ` — 私人 Skill 仓库</title>
<p><a href="/skills/` + escapeHTML(detail.ID) + `">返回详情</a></p>
<h1>` + escapeHTML(detail.Name) + ` — 版本 v` + fmt.Sprint(version.Number) + `</h1>
<dl><dt>创建时间</dt><dd>` + escapeHTML(version.CreatedAt) + `</dd><dt>来源</dt><dd>` + escapeHTML(source) + `</dd></dl>
` + provenance + `
<p><a href="/skills/` + escapeHTML(detail.ID) + `/versions/` + fmt.Sprint(version.Number) + `/restore">恢复此版本</a></p>
<article>` + renderSafeMarkdown(version.Markdown) + `</article>
</html>`
}

func restoreSkillDocument(csrfToken string, detail store.SkillDetail, version store.SkillVersion) string {
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>确认恢复 ` + escapeHTML(detail.Name) + ` — 私人 Skill 仓库</title>
<p><a href="/skills/` + escapeHTML(detail.ID) + `/versions/` + fmt.Sprint(version.Number) + `">返回版本 v` + fmt.Sprint(version.Number) + `</a></p>
<h1>确认恢复 v` + fmt.Sprint(version.Number) + `</h1>
<p>恢复会以 v` + fmt.Sprint(version.Number) + ` 的内容创建一个新版本，当前和中间版本都会保留。</p>
<form method="post" action="/skills/` + escapeHTML(detail.ID) + `/versions/` + fmt.Sprint(version.Number) + `/restore">
<input type="hidden" name="_csrf" value="` + csrfToken + `">
<input type="hidden" name="version" value="` + fmt.Sprint(detail.Version) + `">
<input type="hidden" name="revision" value="` + fmt.Sprint(detail.Revision) + `">
<button type="submit">确认恢复</button>
</form>
</html>`
}

func compareDocument(csrfToken string, detail store.SkillDetail, from, to store.SkillVersion) string {
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>` + escapeHTML(detail.Name) + ` 版本比较</title>
<p><a href="/skills/` + escapeHTML(detail.ID) + `">返回详情</a></p>
<h1>` + escapeHTML(detail.Name) + ` — v` + fmt.Sprint(from.Number) + ` → v` + fmt.Sprint(to.Number) + `</h1>
<p><a href="/skills/` + escapeHTML(detail.ID) + `/compare?from=` + fmt.Sprint(to.Number) + `&amp;to=` + fmt.Sprint(from.Number) + `">反向比较</a></p>
<pre>` + readableLineDiff(from.Markdown, to.Markdown) + `</pre>
</html>`
}

func readableLineDiff(from, to string) string {
	fromLines := strings.Split(from, "\n")
	toLines := strings.Split(to, "\n")
	operations := lineDiffOperations(fromLines, toLines)
	var out strings.Builder
	for _, operation := range operations {
		out.WriteString(operation)
		out.WriteByte('\n')
	}
	return out.String()
}

func lineDiffOperations(from, to []string) []string {
	if len(from) == 0 || len(to) == 0 {
		operations := make([]string, 0, len(from)+len(to))
		for _, line := range from {
			operations = append(operations, "-"+escapeHTML(line))
		}
		for _, line := range to {
			operations = append(operations, "+"+escapeHTML(line))
		}
		return operations
	}
	if len(from)*len(to) > 4_000_000 {
		return linearLineDiff(from, to)
	}
	table := make([][]int, len(from)+1)
	for i := range table {
		table[i] = make([]int, len(to)+1)
	}
	for i := len(from) - 1; i >= 0; i-- {
		for j := len(to) - 1; j >= 0; j-- {
			if from[i] == to[j] {
				table[i][j] = table[i+1][j+1] + 1
			} else if table[i+1][j] >= table[i][j+1] {
				table[i][j] = table[i+1][j]
			} else {
				table[i][j] = table[i][j+1]
			}
		}
	}
	operations := make([]string, 0, len(from)+len(to))
	for i, j := 0, 0; i < len(from) || j < len(to); {
		if i < len(from) && j < len(to) && from[i] == to[j] {
			operations = append(operations, " "+escapeHTML(from[i]))
			i++
			j++
			continue
		}
		if i < len(from) && (j >= len(to) || table[i+1][j] >= table[i][j+1]) {
			operations = append(operations, "-"+escapeHTML(from[i]))
			i++
			continue
		}
		operations = append(operations, "+"+escapeHTML(to[j]))
		j++
	}
	return operations
}

func linearLineDiff(from, to []string) []string {
	operations := make([]string, 0, len(from)+len(to))
	i, j := 0, 0
	for i < len(from) || j < len(to) {
		if i < len(from) && j < len(to) && from[i] == to[j] {
			operations = append(operations, " "+escapeHTML(from[i]))
			i++
			j++
			continue
		}
		// Avoid a quadratic table for huge inputs: remove old lines until the next
		// matching new line, otherwise insert the new line.
		matched := false
		for lookahead := i; lookahead < len(from); lookahead++ {
			if j < len(to) && from[lookahead] == to[j] {
				for i <= lookahead {
					operations = append(operations, "-"+escapeHTML(from[i]))
					i++
				}
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		if j < len(to) {
			operations = append(operations, "+"+escapeHTML(to[j]))
			j++
		} else {
			operations = append(operations, "-"+escapeHTML(from[i]))
			i++
		}
	}
	return operations
}

func parseInt(value string) (int, error) {
	var number int
	_, err := fmt.Sscan(value, &number)
	if err != nil || fmt.Sprint(number) != strings.TrimSpace(value) {
		return 0, fmt.Errorf("invalid integer")
	}
	return number, nil
}

func escapeHTML(value string) string {
	replacer := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return replacer.Replace(value)
}

func renderSafeMarkdown(markdown string) string {
	lines := strings.Split(markdown, "\n")
	var out strings.Builder
	inCode := false
	for _, line := range lines {
		if strings.HasPrefix(line, "```") {
			if inCode {
				out.WriteString("</code></pre>\n")
				inCode = false
			} else {
				out.WriteString("<pre><code>")
				inCode = true
			}
			continue
		}
		if inCode {
			out.WriteString(escapeHTML(line))
			out.WriteByte('\n')
			continue
		}
		if strings.HasPrefix(line, "# ") {
			out.WriteString("<h2>" + inlineSafeMarkdown(strings.TrimPrefix(line, "# ")) + "</h2>\n")
		} else if strings.HasPrefix(line, "## ") {
			out.WriteString("<h3>" + inlineSafeMarkdown(strings.TrimPrefix(line, "## ")) + "</h3>\n")
		} else if line != "" {
			out.WriteString("<p>" + inlineSafeMarkdown(line) + "</p>\n")
		}
	}
	if inCode {
		out.WriteString("</code></pre>\n")
	}
	return out.String()
}

func inlineSafeMarkdown(line string) string {
	escaped := escapeHTML(line)
	var out strings.Builder
	for {
		open := strings.Index(escaped, "**")
		if open < 0 {
			out.WriteString(escaped)
			break
		}
		close := strings.Index(escaped[open+2:], "**")
		if close < 0 {
			out.WriteString(escaped)
			break
		}
		close += open + 2
		out.WriteString(escaped[:open])
		if close == open+2 {
			out.WriteString("****")
		} else {
			out.WriteString("<strong>")
			out.WriteString(escaped[open+2 : close])
			out.WriteString("</strong>")
		}
		escaped = escaped[close+2:]
	}
	return out.String()
}
