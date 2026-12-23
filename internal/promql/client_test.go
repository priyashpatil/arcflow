package promql

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A datasource that redirects, here to another port on the same host, gets
// an error, and the redirect target never sees the credentials.
func TestRefusesRedirects(t *testing.T) {
	var reached atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
	}))
	defer target.Close()
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer ds.Close()

	c, err := New(Config{URL: ds.URL, BearerToken: "s3cr3t", Headers: map[string]string{"X-Scope-OrgID": "prod"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Query(context.Background(), "up", time.Now())
	if err == nil || !strings.Contains(err.Error(), "redirected") || reached.Load() {
		t.Fatalf("err = %v, target reached = %v", err, reached.Load())
	}
}

func TestRefusesLargeResponses(t *testing.T) {
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[],"pad":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", maxResponse)))
		_, _ = w.Write([]byte(`"}}`))
	}))
	defer ds.Close()
	c, _ := New(Config{URL: ds.URL})
	if _, err := c.Query(context.Background(), "up", time.Now()); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v", err)
	}
}
