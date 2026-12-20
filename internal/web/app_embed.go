package web

import (
	"embed"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed appdist
var embeddedFrontend embed.FS

//go:embed logindist/login.css
var loginStylesheet []byte

func frontendIndex() ([]byte, error) {
	return embeddedFrontend.ReadFile("appdist/index.html")
}

func (s *Server) loginStylesheet(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(loginStylesheet)
}

func frontendAsset(name string) ([]byte, string, bool) {
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" || strings.Contains(name, "..") {
		return nil, "", false
	}
	data, err := embeddedFrontend.ReadFile("appdist/" + name)
	if err != nil {
		return nil, "", false
	}
	media := mime.TypeByExtension(path.Ext(name))
	if media == "" {
		media = "application/octet-stream"
	}
	return data, media, true
}
