// Package web embeds the built web app (web/dist) into the server binary.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// Handler serves the web app. Client routes get index.html, so the client
// router handles them; a missing file, under /assets/ or with an extension,
// is a 404. Scripts may load only from this server and fetch only from it
// and the identity provider at issuer; images only from it and imgSources.
func Handler(issuer string, imgSources []string) http.Handler {
	root, _ := fs.Sub(dist, "dist")
	return handler(root, issuer, imgSources)
}

func handler(root fs.FS, issuer string, imgSources []string) http.Handler {
	files := http.FileServerFS(root)
	idp := ""
	if u, err := url.Parse(issuer); err == nil && u.Host != "" {
		idp = " " + u.Scheme + "://" + u.Host
	}
	csp := "default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:" + strings.TrimRight(" "+strings.Join(imgSources, " "), " ") + "; font-src 'self' data:; connect-src 'self'" + idp + "; " +
		"frame-ancestors 'none'; base-uri 'none'; form-action 'self'" + idp
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if fi, err := fs.Stat(root, name); name != "" && err == nil && !fi.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}
		if name == "favicon.ico" {
			if _, err := fs.Stat(root, "favicon.svg"); err == nil {
				http.Redirect(w, r, "/favicon.svg", http.StatusMovedPermanently)
				return
			}
		}
		if strings.HasPrefix(name, "assets/") || path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		index, err := fs.ReadFile(root, "index.html")
		if err != nil {
			http.Error(w, "the web app is not built into this binary; the API is under /api/v1alpha1", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}
