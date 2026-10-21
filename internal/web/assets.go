package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
)

//go:embed static
var staticFS embed.FS

// asset is one embedded static file, served under a content-hashed URL so
// browsers can cache it forever.
type asset struct {
	data        []byte
	gz          []byte
	contentType string
	etag        string
}

type assets struct {
	byURL map[string]*asset
	urls  map[string]string // file name -> hashed URL
}

// contentTypes fills gaps in the platform's MIME table.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
}

// cssURL matches url("…") references in stylesheets.
var cssURL = regexp.MustCompile(`url\("([^"]+)"\)`)

func loadAssets() (*assets, error) {
	a := &assets{byURL: map[string]*asset{}, urls: map[string]string{}}
	files := map[string][]byte{}
	err := fs.WalkDir(staticFS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := staticFS.ReadFile(p)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(p, "static/")] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Stylesheets reference fonts by name relative to the static root; they
	// are added after everything else, with those references rewritten to
	// the hashed URLs.
	var css []string
	for name, data := range files {
		if path.Ext(name) == ".css" {
			css = append(css, name)
			continue
		}
		a.add(name, data)
	}
	for _, name := range css {
		var missing error
		data := cssURL.ReplaceAllFunc(files[name], func(m []byte) []byte {
			ref := string(cssURL.FindSubmatch(m)[1])
			target := path.Clean(path.Join(path.Dir(name), ref))
			u, ok := a.urls[target]
			if !ok {
				u, ok = a.urls[ref]
			}
			if !ok {
				missing = fmt.Errorf("web: %s references unknown asset %q", name, ref)
				return m
			}
			return []byte(`url("` + u + `")`)
		})
		if missing != nil {
			return nil, missing
		}
		a.add(name, data)
	}
	return a, nil
}

func (a *assets) add(name string, data []byte) {
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:5])
	ext := path.Ext(name)
	url := "/static/" + strings.TrimSuffix(name, ext) + "." + hash + ext
	ct := contentTypes[ext]
	if ct == "" {
		ct = mime.TypeByExtension(ext)
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	as := &asset{data: data, contentType: ct, etag: `"` + hash + `"`}
	if strings.HasPrefix(ct, "text/") || strings.Contains(ct, "javascript") || strings.Contains(ct, "svg") {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		_, _ = zw.Write(data)
		_ = zw.Close()
		if buf.Len() < len(data) {
			as.gz = buf.Bytes()
		}
	}
	a.byURL[url] = as
	a.urls[name] = url
}

// URL returns the hashed URL of a static file; it panics on unknown names so
// typos fail tests instead of shipping broken pages.
func (a *assets) URL(name string) string {
	u, ok := a.urls[name]
	if !ok {
		panic(fmt.Sprintf("web: unknown static asset %q", name))
	}
	return u
}

func (a *assets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	as, ok := a.byURL[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", as.contentType)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("ETag", as.etag)
	h.Add("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == as.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := as.data
	if as.gz != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = as.gz
	}
	_, _ = w.Write(body)
}
