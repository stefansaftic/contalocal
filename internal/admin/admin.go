// Package admin serves the built-in web console at /_admin/.
//
// The console is static HTML/JS/CSS embedded in the binary. It talks to the
// emulated API from the browser with the same bearer token a client would use,
// so it needs no extra server-side state and stays in lockstep with the API.
package admin

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/stefansaftic/contalocal/internal/server"
)

//go:embed ui
var uiFS embed.FS

type Service struct{}

func New() *Service { return &Service{} }

func (*Service) Name() string { return "admin" }

func (s *Service) Register(r *server.Router, _ server.Deps) {
	sub, err := fs.Sub(uiFS, "ui")
	if err != nil {
		panic("admin: embedded ui missing: " + err.Error())
	}
	// The console is the human-facing root: typing the host is enough.
	r.HandleOpen("GET", "/{$}", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/_admin/", http.StatusFound)
	})
	r.HandleOpen("GET", "/_admin", func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, "/_admin/", http.StatusFound)
	})
	// Serve embedded assets. Unknown paths fall back to index.html so the
	// hash router owns navigation.
	r.HandleOpen("GET", "/_admin/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(path.Clean(req.URL.Path), "/_admin")
		name = strings.TrimPrefix(name, "/")
		if name == "" {
			name = "index.html"
		}
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			name = "index.html"
			if data, err = fs.ReadFile(sub, name); err != nil {
				http.NotFound(w, req)
				return
			}
		}
		w.Header().Set("Content-Type", contentType(name))
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasSuffix(name, ".html") {
			// The console is a local tool; keep it out of frames.
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy",
				"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		}
		http.ServeContent(w, req, name, time.Time{}, strings.NewReader(string(data)))
	})
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	default:
		return "application/octet-stream"
	}
}
