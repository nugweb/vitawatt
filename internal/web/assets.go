// Package web serves the dashboard: static assets, page templates, and the
// shared layout. Everything it needs is embedded in the binary and nothing is
// loaded from another host.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed assets
var assetFiles embed.FS

// Assets serves embedded static files and hands out versioned URLs so
// browsers can cache them forever and still pick up changes.
type Assets struct {
	fsys     fs.FS
	versions map[string]string
}

// NewAssets hashes every embedded file.
func NewAssets() (*Assets, error) {
	sub, err := fs.Sub(assetFiles, "assets")
	if err != nil {
		return nil, err
	}
	a := &Assets{fsys: sub, versions: map[string]string{}}
	err = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		a.versions[p] = hex.EncodeToString(sum[:])[:10]
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hash assets: %w", err)
	}
	return a, nil
}

// URL returns the versioned URL of an asset, for example "css/app.css".
// An unknown name is a programming error and yields a URL that 404s loudly.
func (a *Assets) URL(name string) string {
	name = path.Clean(strings.TrimPrefix(name, "/"))
	v, ok := a.versions[name]
	if !ok {
		return "/static/" + name + "?missing"
	}
	return "/static/" + name + "?v=" + v
}

// Has reports whether an asset exists.
func (a *Assets) Has(name string) bool {
	_, ok := a.versions[path.Clean(name)]
	return ok
}

// Names lists every asset path.
func (a *Assets) Names() []string {
	out := make([]string, 0, len(a.versions))
	for n := range a.versions {
		out = append(out, n)
	}
	return out
}

// Handler serves assets under /static/. Directory listings are refused.
func (a *Assets) Handler() http.Handler {
	files := http.StripPrefix("/static/", http.FileServer(http.FS(noDirListing{a.fsys})))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		files.ServeHTTP(w, r)
	})
}

// noDirListing makes the file server answer 404 for directories.
type noDirListing struct{ fs.FS }

func (n noDirListing) Open(name string) (fs.File, error) {
	f, err := n.FS.Open(name)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if st.IsDir() {
		_ = f.Close()
		return nil, fs.ErrNotExist
	}
	return f, nil
}
