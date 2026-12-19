package web

import (
	"embed"
	"mime"
	"path"
	"strings"
)

//go:embed appdist
var embeddedFrontend embed.FS

func frontendIndex() ([]byte, error) {
	return embeddedFrontend.ReadFile("appdist/index.html")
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
