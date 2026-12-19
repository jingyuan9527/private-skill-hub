package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"private-skill-hub/internal/config"
	"private-skill-hub/internal/store"
)

const hostSessionCookieName = "__Host-skill-web-session"

type Server struct {
	config   config.Config
	store    *store.Store
	version  string
	sessions *sessionStore
	mux      *http.ServeMux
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
	server.routes()
	return server
}

func (s *Server) Handler() http.Handler {
	return s.securityHeaders(s.mux)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.HandleFunc("GET /version", s.buildVersion)
	s.mux.HandleFunc("GET /login", s.loginPage)
	s.mux.HandleFunc("POST /login", s.login)
	s.mux.HandleFunc("POST /logout", s.requireCSRF(s.logout))
	s.mux.HandleFunc("GET /api/repository", s.requireSession(s.repository))
	s.mux.HandleFunc("PATCH /api/repository", s.requireCSRF(s.updateRepository))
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
<meta charset="utf-8">
<title>登录私人 Skill 仓库</title>
<form method="post" action="/login">
<label>访问密码 <input type="password" name="password" autocomplete="current-password" required></label>
<button type="submit">登录</button>
</form>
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
	raw, csrfToken, expires, err := s.sessions.create()
	if err != nil {
		http.Error(w, "无法创建会话", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, s.sessionCookie(raw, expires))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, managementDocument(csrfToken))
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
	if s.trustedProxy(remote) {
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
	_, _ = io.WriteString(w, managementDocument(session.csrfToken))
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

func (s *Server) requireCSRF(next http.HandlerFunc) http.HandlerFunc {
	return s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.authenticated(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		provided := r.Header.Get("X-CSRF-Token")
		if provided == "" && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "无法读取请求", http.StatusBadRequest)
				return
			}
			provided = r.PostForm.Get("_csrf")
		}
		if subtle.ConstantTimeCompare([]byte(provided), []byte(session.csrfToken)) != 1 {
			http.Error(w, "跨站请求校验失败", http.StatusForbidden)
			return
		}
		next(w, r)
	})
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
			trusted := s.trustedPeer(r.RemoteAddr)
			if !trusted && !(r.URL.Path == "/healthz" && isLoopbackPeer(r.RemoteAddr)) {
				http.Error(w, "仅接受受信任反向代理转发", http.StatusForbidden)
				return
			}
			forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
			if trusted && forwarded != "https" {
				http.Error(w, "必须通过 HTTPS 入口访问", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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

func managementDocument(csrfToken string) string {
	return `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<meta name="csrf-token" content="` + csrfToken + `">
<title>私人 Skill 仓库</title>
<h1>私人 Skill 仓库</h1>
</html>`
}
