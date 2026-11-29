package web

import (
	"bytes"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	webui "github.com/liuran001/MusicBot-Go/web"
)

const (
	cacheImmutable  = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"
)

// staticHandler serves the embedded frontend:
//
//   - /assets/<version>/<file>  long-cached (the version is a content hash)
//   - /sw.js, /manifest.webmanifest  templated with the version, no-cache
//   - any other GET/HEAD path without a file extension → index.html (SPA
//     fallback), no-cache
//   - /api/... is never answered with the SPA shell
type staticHandler struct {
	fsys     fs.FS
	version  string
	rendered map[string][]byte // templated root files, version substituted
	modTime  time.Time
}

// DefaultStatic returns the handler for the frontend embedded in the binary.
func DefaultStatic() http.Handler {
	return NewStaticHandler(webui.FS(), webui.Version())
}

// NewStaticHandler serves fsys (laid out as described in package webui) with
// asset URLs versioned by version.
func NewStaticHandler(fsys fs.FS, version string) http.Handler {
	h := &staticHandler{
		fsys:     fsys,
		version:  version,
		rendered: make(map[string][]byte),
		modTime:  time.Now(),
	}
	for _, name := range webui.Templated {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			continue
		}
		h.rendered[name] = bytes.ReplaceAll(data, []byte(webui.VersionPlaceholder), []byte(version))
	}
	return h
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "/api" || strings.HasPrefix(p, "/api/") {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}

	switch {
	case strings.HasPrefix(p, "/assets/"):
		h.serveAsset(w, r, strings.TrimPrefix(p, "/assets/"))
		return
	case p == "/sw.js":
		// The service worker must always revalidate so new versions install.
		h.serveRendered(w, r, "sw.js", "text/javascript; charset=utf-8")
		return
	case p == "/manifest.webmanifest":
		h.serveRendered(w, r, "manifest.webmanifest", "application/manifest+json")
		return
	}

	// SPA fallback: extension-less paths are client-side routes. Paths that
	// look like files (favicon.ico, robots.txt, stale bundles) get a real 404
	// instead of HTML that the browser would try to parse as something else.
	if strings.Contains(path.Base(p), ".") {
		http.NotFound(w, r)
		return
	}
	h.serveRendered(w, r, "index.html", "text/html; charset=utf-8")
}

func (h *staticHandler) serveRendered(w http.ResponseWriter, r *http.Request, name, contentType string) {
	data, ok := h.rendered[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheRevalidate)
	http.ServeContent(w, r, name, h.modTime, bytes.NewReader(data))
}

// serveAsset serves "<version>/<file>" from assets/. A version other than the
// current one is a 404: serving today's bytes under yesterday's immutable URL
// would poison caches.
func (h *staticHandler) serveAsset(w http.ResponseWriter, r *http.Request, rest string) {
	ver, file, ok := strings.Cut(rest, "/")
	if !ok || ver != h.version || file == "" {
		http.NotFound(w, r)
		return
	}
	name := path.Clean("assets/" + file)
	if !strings.HasPrefix(name, "assets/") || !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(h.fsys, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctype := mime.TypeByExtension(path.Ext(name))
	switch path.Ext(name) {
	case ".js", ".mjs":
		ctype = "text/javascript; charset=utf-8"
	case ".css":
		ctype = "text/css; charset=utf-8"
	case ".svg":
		ctype = "image/svg+xml"
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", cacheImmutable)
	http.ServeContent(w, r, name, h.modTime, bytes.NewReader(data))
}

// staticOr returns custom when set, else the embedded frontend. It lets the
// router mount the frontend by default while Options.Static still overrides it.
func staticOr(custom http.Handler) http.Handler {
	if custom != nil {
		return custom
	}
	return DefaultStatic()
}
