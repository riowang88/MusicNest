// Package webui embeds the MusicNest web frontend (native ES modules, no build
// step) so the binary can serve it offline on the LAN.
//
// Layout of the embedded tree (rooted at static/):
//
//	index.html            SPA shell; "__V__" is replaced with Version
//	sw.js                 service worker; "__V__" is replaced with Version
//	manifest.webmanifest  PWA manifest; "__V__" is replaced with Version
//	assets/...            CSS, JS modules, icons; served under /assets/<Version>/
package webui

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"path"
	"sort"
)

//go:embed all:static
var embedded embed.FS

// VersionPlaceholder is replaced with Version in the templated root files.
const VersionPlaceholder = "__V__"

// Templated lists the root files whose VersionPlaceholder is substituted.
var Templated = []string{"index.html", "sw.js", "manifest.webmanifest"}

var (
	files   fs.FS
	version string
)

func init() {
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	files = sub
	version = hashTree(sub)
}

// FS returns the embedded frontend rooted at static/.
func FS() fs.FS { return files }

// Version is a short content hash of every embedded file. Asset URLs carry it
// (/assets/<Version>/...) so they can be cached forever and still update when
// the binary does.
func Version() string { return version }

func hashTree(fsys fs.FS) string {
	var names []string
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, p)
		}
		return nil
	})
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			continue
		}
		h.Write([]byte(path.Clean(name)))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}
