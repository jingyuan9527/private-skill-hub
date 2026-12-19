package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
)

func main() {
	password := os.Getenv("SKILLS_ACCESS_PASSWORD")
	if password == "" {
		fmt.Fprintln(os.Stderr, "skill-web: SKILLS_ACCESS_PASSWORD must be configured")
		os.Exit(1)
	}

	address := os.Getenv("SKILLS_LISTEN_ADDR")
	if address == "" {
		address = "127.0.0.1:8080"
	}

	sessionToken := make([]byte, 32)
	if _, err := rand.Read(sessionToken); err != nil {
		fmt.Fprintf(os.Stderr, "skill-web: create session secret: %v\n", err)
		os.Exit(1)
	}
	sessionValue := fmt.Sprintf("%x", sessionToken)
	sessionCookie := &http.Cookie{
		Name:     "__Host-skill-web-session",
		Value:    sessionValue,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}
	// Local HTTP development uses the same host-only scope without the Secure prefix.
	if os.Getenv("SKILLS_LOCAL_HTTP") == "1" {
		sessionCookie.Name = "skill-web-session"
		sessionCookie.Secure = false
	}

	authenticated := func(r *http.Request) bool {
		cookie, err := r.Cookie(sessionCookie.Name)
		if err != nil {
			return false
		}
		return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(sessionValue)) == 1
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<title>登录私人 Skill 仓库</title>
<form method="post" action="/login">
<label>访问密码 <input type="password" name="password" autocomplete="current-password" required></label>
<button type="submit">登录</button>
</form>
</html>`)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "无法提交登录请求", http.StatusBadRequest)
			return
		}
		providedHash := sha256.Sum256([]byte(r.PostForm.Get("password")))
		passwordHash := sha256.Sum256([]byte(password))
		if subtle.ConstantTimeCompare(providedHash[:], passwordHash[:]) != 1 {
			http.Error(w, "访问密码不正确", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, sessionCookie)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<title>私人 Skill 仓库</title>
<h1>私人 Skill 仓库</h1>
</html>`)
	})
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		expired := *sessionCookie
		expired.MaxAge = -1
		http.SetCookie(w, &expired)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if !authenticated(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html>
<html lang="zh-CN">
<meta charset="utf-8">
<title>私人 Skill 仓库</title>
<h1>私人 Skill 仓库</h1>
</html>`)
	})

	if err := http.ListenAndServe(address, mux); err != nil {
		fmt.Fprintf(os.Stderr, "skill-web: %v\n", err)
		os.Exit(1)
	}
}
