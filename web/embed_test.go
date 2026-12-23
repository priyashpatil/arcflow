package web

import (
	"net/http/httptest"
	"strings"
	"testing"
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
