package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// A folder, such as /assets/, is never listed.
func TestNoDirectoryListing(t *testing.T) {
	for _, path := range []string{"/assets/", "/assets"} {
		w := httptest.NewRecorder()
		Handler("", nil).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if strings.Contains(w.Body.String(), "<pre>") || w.Code >= 300 && w.Code < 400 {
			t.Errorf("%s: %d %.200s", path, w.Code, w.Body.String())
		}
	}
}

// Client routes get the app; a missing file is a 404, not the app.
func TestMissingFilesAreNotFound(t *testing.T) {
	root := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html>app")},
		"favicon.svg":      {Data: []byte("<svg/>")},
		"robots.txt":       {Data: []byte("User-agent: *\nDisallow: /\n")},
		"assets/index.js":  {Data: []byte("1")},
		"assets/index.css": {Data: []byte("a{}")},
	}
	h := handler(root, "", nil)
	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/", 200, "app"},
		{"/nodes", 200, "app"},
		{"/datasources/new", 200, "app"},
		{"/assets/index.js", 200, "1"},
		{"/robots.txt", 200, "Disallow: /"},
		{"/favicon.svg", 200, "<svg/>"},
		{"/favicon.ico", 301, ""},
		{"/assets/missing.js", 404, ""},
		{"/assets/missing", 404, ""},
		{"/apple-touch-icon.png", 404, ""},
		{"/nodes/x.json", 404, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) || tc.code == 404 && strings.Contains(w.Body.String(), "app") {
			t.Errorf("%s: %d %.100q, want %d with %q", tc.path, w.Code, w.Body.String(), tc.code, tc.body)
		}
	}
}
