package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/priyashpatil/arcflow/internal/auth"
)

func (e *env) raw(t *testing.T, path, authorization string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// Refusals tell the caller only what kind of failure it was, log the
// detail with route, address, and subject, and need the Bearer scheme.
func TestAuthFailuresAreGenericAndLogged(t *testing.T) {
	e := setup(t)
	const path = "/api/v1alpha1/topology"
	viewer := e.is.token(t, "arcflow", "af-viewer")

	resp, b := e.raw(t, path, "Basic "+viewer)
	if resp.StatusCode != 401 || !strings.Contains(b, "missing bearer token") || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("another scheme: %d %s", resp.StatusCode, b)
	}
	if resp, b := e.raw(t, path, "bearer "+viewer); resp.StatusCode != 200 {
		t.Errorf("lowercase scheme: %d %s", resp.StatusCode, b)
	}
	resp, b = e.raw(t, path, "Bearer "+e.is.token(t, "other", "af-admin"))
	if resp.StatusCode != 401 || !strings.Contains(b, `"detail":"invalid token"`) || strings.Contains(b, "audience") {
		t.Errorf("bad audience: %d %s", resp.StatusCode, b)
	}
	e.want(t, 403, "GET", path, e.is.token(t, "arcflow", "nobody"), "", "")
	logs := e.logs.String()
	for _, want := range []string{
		`msg="request refused" status=401 route="GET /api/v1alpha1/topology" ip=127.0.0.1 subject="" reason="invalid token: audience not accepted"`,
		`msg="request refused" status=403 route="GET /api/v1alpha1/topology" ip=127.0.0.1 subject=user-1`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s:\n%s", want, logs)
		}
	}

	resp, _ = e.raw(t, "/api/openapi.json", "")
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("openapi without a token: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = e.raw(t, "/api/v1alpha1/config", "")
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("API headers: %v", resp.Header)
	}
	if resp, _ = e.raw(t, "/healthz", ""); resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("health headers: %v", resp.Header)
	}
}

// An operation that names no role is refused, not served to anyone.
func TestOperationWithoutRoleIsRefused(t *testing.T) {
	is := newIssuer(t)
	v, err := auth.New(auth.Config{Issuer: is.srv.URL, Audiences: []string{"arcflow"}, RoleClaim: "groups"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s := newServer(mux, nil, nil, nil, v, Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	huma.Register(s.api, huma.Operation{OperationID: "unmarked", Method: http.MethodGet, Path: "/unmarked"},
		func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for token, want := range map[string]int{"": 401, is.token(t, "arcflow", "admin"): 403} {
		req, _ := http.NewRequest("GET", srv.URL+"/unmarked", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("status %d, want %d", resp.StatusCode, want)
		}
	}
}

func TestStreamSlots(t *testing.T) {
	var st streams
	var releases []func()
	for range maxStreamsPerSubject {
		r, err := st.take("a")
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	if _, err := st.take("a"); err == nil {
		t.Fatal("a subject opened more than its share")
	}
	for i := 0; st.total < maxStreams; i++ {
		if _, err := st.take(fmt.Sprint(i / maxStreamsPerSubject)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.take("b"); err == nil {
		t.Fatal("a stream opened past the overall limit")
	}
	releases[0]()
	if _, err := st.take("a"); err != nil {
		t.Errorf("a released slot was not reused: %v", err)
	}
}

// A subject at its stream limit gets 429 before a stream starts, and a
// closed stream frees its slot.
func TestEventStreamLimit(t *testing.T) {
	e := setup(t)
	viewer := e.is.token(t, "arcflow", "af-viewer")
	open := func() *http.Response {
		req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1alpha1/topology/events", nil)
		req.Header.Set("Authorization", "Bearer "+viewer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	var streams []*http.Response
	defer func() {
		for _, s := range streams {
			s.Body.Close()
		}
	}()
	for range maxStreamsPerSubject {
		s := open()
		streams = append(streams, s)
		if s.StatusCode != 200 {
			t.Fatalf("stream %d: status %d", len(streams), s.StatusCode)
		}
	}
	extra := open()
	extra.Body.Close()
	if extra.StatusCode != 429 {
		t.Fatalf("stream past the limit: status %d", extra.StatusCode)
	}
	streams[0].Body.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		s := open()
		if s.StatusCode == 200 {
			streams = append(streams, s)
			break
		}
		s.Body.Close()
		if time.Now().After(deadline) {
			t.Fatalf("a closed stream's slot was not freed: status %d", s.StatusCode)
		}
	}
}

// Past views cannot reach before the retention period, so the window
// arithmetic cannot overflow.
func TestReplayBounds(t *testing.T) {
	e := setup(t)
	viewer := e.is.token(t, "arcflow", "af-viewer")
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	e.want(t, 400, "GET", "/api/v1alpha1/topology?"+url.Values{"at": {old}}.Encode(), viewer, "", "")
	e.want(t, 400, "GET", "/api/v1alpha1/topology/frames?"+url.Values{"from": {old}, "to": {time.Now().UTC().Format(time.RFC3339)}}.Encode(), viewer, "", "")
	e.want(t, 400, "GET", "/api/v1alpha1/topology/frames?"+url.Values{"from": {"0001-01-01T00:00:00Z"}, "to": {"9999-12-31T00:00:00Z"}}.Encode(), viewer, "", "")
}

// match is a substring, not a LIKE pattern, and free-text filters are
// bounded.
func TestNodeFilters(t *testing.T) {
	e := setup(t)
	viewer := e.is.token(t, "arcflow", "af-viewer")
	count := func(match string) int {
		var page struct{ Items []any }
		_ = json.Unmarshal(e.want(t, 200, "GET", "/api/v1alpha1/nodes?match="+url.QueryEscape(match), viewer, "", ""), &page)
		return len(page.Items)
	}
	if n := count("shop"); n == 0 {
		t.Fatal("match shop found nothing")
	}
	for _, m := range []string{"%", "_", `\`} {
		if n := count(m); n != 0 {
			t.Errorf("match %q found %d nodes", m, n)
		}
	}
	e.want(t, 422, "GET", "/api/v1alpha1/nodes?key="+strings.Repeat("a", 2049), viewer, "", "")
	e.want(t, 422, "GET", "/api/v1alpha1/nodes?cursor="+strings.Repeat("a", 4097), viewer, "", "")
	admin := e.is.token(t, "arcflow", "af-admin")
	e.want(t, 422, "GET", "/api/v1alpha1/audit?action="+strings.Repeat("a", 101), admin, "", "")
}

// A datasource check shows a Prometheus API error, never another body, and
// a datasource URL cannot carry a query or fragment.
func TestDatasourceTestDoesNotReflectBodies(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")
	body := `<html>internal-page-s3cr3t</html>`
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }))
	defer ds.Close()
	check := func(u string) string {
		form, _ := json.Marshal(map[string]any{"name": "t", "kind": "prometheus", "url": u})
		return string(e.want(t, 200, "POST", "/api/v1alpha1/datasources/test", admin, "application/json", string(form)))
	}
	if b := check(ds.URL); strings.Contains(b, "s3cr3t") || !strings.Contains(b, "not a Prometheus API response") {
		t.Errorf("HTML body: %s", b)
	}
	body = `{"status":"error","errorType":"bad_data","error":"parse error at char 3"}`
	if b := check(ds.URL); !strings.Contains(b, "parse error at char 3") {
		t.Errorf("Prometheus error: %s", b)
	}
	for _, u := range []string{ds.URL + "/?x=1", ds.URL + "/#x"} {
		if b := check(u); !strings.Contains(b, "query or fragment") {
			t.Errorf("url %s: %s", u, b)
		}
		e.want(t, 422, "POST", "/api/v1alpha1/datasources", admin, "application/json",
			`{"name":"q","kind":"prometheus","url":"`+u+`"}`)
	}
}
