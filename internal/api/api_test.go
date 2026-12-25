package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/poll"
	"github.com/priyashpatil/arcflow/internal/secrets"
	"github.com/priyashpatil/arcflow/internal/secrets/keys"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/internal/topology/store"
)

// issuer is a stand-in identity provider: discovery, JWKS, and a minter.
type issuer struct {
	srv    *httptest.Server
	signer jose.Signer
}

func newIssuer(t *testing.T) *issuer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	is := &issuer{}
	mux := http.NewServeMux()
	is.srv = httptest.NewServer(mux)
	t.Cleanup(is.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": is.srv.URL, "jwks_uri": is.srv.URL + "/jwks",
			"authorization_endpoint": is.srv.URL + "/auth", "token_endpoint": is.srv.URL + "/token",
			"id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	is.signer, err = jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "k1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return is
}

func (is *issuer) token(t *testing.T, aud string, roles ...string) string {
	claims := map[string]any{"iss": is.srv.URL, "sub": "user-1", "aud": aud, "name": "Ada",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "groups": roles}
	tok, err := jwt.Signed(is.signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type env struct {
	srv   *httptest.Server
	is    *issuer
	q     *db.Queries
	polls *poll.Manager
	logs  *logBuffer
}

// logBuffer collects the server's log lines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func setup(t *testing.T) *env {
	url := os.Getenv("ARCFLOW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ARCFLOW_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := store.New(pool, store.Windows{ArchiveAfter: 24 * time.Hour, Retention: 24 * time.Hour}, nil)
	_, err = st.Apply(ctx, topology.Structure{
		Hosts: []topology.Host{{Network: "lab", Name: "web-1", Instance: "10.0.0.11:9810", Addrs: []string{"10.0.0.11"}, Attrs: map[string]string{}}},
		Workloads: []topology.Workload{
			{Network: "lab", Host: "web-1", Key: "compose/shop/web", Kind: "compose", Group: "shop", Name: "web", Image: "nginx"},
			{Network: "lab", Host: "web-1", Key: "compose/shop/db", Kind: "compose", Group: "shop", Name: "db", Endpoints: []string{"lab/10.0.0.11/tcp/5432"}},
		},
		Conns: []topology.Conn{{Network: "lab", Host: "web-1", Workload: "compose/shop/web", Proto: "tcp", Direction: "outbound", Peer: "10.0.0.11", Port: 5432}},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	is := newIssuer(t)
	v, err := auth.New(auth.Config{Issuer: is.srv.URL, Audiences: []string{"arcflow"}, RoleClaim: "groups",
		RoleMap: map[string]string{"af-viewer": auth.Viewer, "af-editor": auth.Editor, "af-admin": auth.Admin}})
	if err != nil {
		t.Fatal(err)
	}
	k, _ := keys.NewLocal("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", "")
	sec := secrets.New(k)
	q := db.New(pool)
	logs := &logBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	polls := poll.New(q, st, sec, poll.Config{StructureEvery: time.Minute, ArchiveAfter: 24 * time.Hour}, log)
	if err := polls.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h := New(mux, pool, polls, sec, v, Config{Version: "test", OIDCIssuer: is.srv.URL, OIDCClientID: "web",
		IconBase: "https://cdn/svg", IconOrigins: []string{"https://cdn"}, DefaultDirection: "right", Retention: 24 * time.Hour,
		TimeZone: "Asia/Kolkata"}, log)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &env{srv: srv, is: is, q: q, polls: polls, logs: logs}
}

func (e *env) do(t *testing.T, method, path, token, contentType, body string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) want(t *testing.T, status int, method, path, token, contentType, body string) []byte {
	t.Helper()
	resp, b := e.do(t, method, path, token, contentType, body)
	if resp.StatusCode != status {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, status, b)
	}
	return b
}

const mergePatch = "application/merge-patch+json"

func TestAuthAndRoles(t *testing.T) {
	e := setup(t)
	viewer := e.is.token(t, "arcflow", "af-viewer")

	b := e.want(t, 401, "GET", "/api/v1alpha1/topology", "", "", "")
	if !strings.Contains(string(b), "urn:arcflow:problem:unauthorized") {
		t.Errorf("problem type missing: %s", b)
	}
	e.want(t, 401, "GET", "/api/v1alpha1/topology", e.is.token(t, "other", "af-admin"), "", "")
	e.want(t, 403, "GET", "/api/v1alpha1/topology", e.is.token(t, "arcflow", "nobody"), "", "")
	e.want(t, 401, "GET", "/api/v1alpha1/topology", "opaque-token", "", "")
	e.want(t, 403, "GET", "/api/v1alpha1/datasources", viewer, "", "")
	e.want(t, 401, "GET", "/api/openapi.json", "", "", "")
	if b := e.want(t, 200, "GET", "/api/openapi.json", viewer, "", ""); !strings.Contains(string(b), `"getTopology"`) {
		t.Error("openapi lacks getTopology")
	}
	if b := e.want(t, 200, "GET", "/api/v1alpha1/config", "", "", ""); !strings.Contains(string(b), `"client_id":"web"`) ||
		!strings.Contains(string(b), `"time_zone":"Asia/Kolkata"`) {
		t.Errorf("config: %s", b)
	}
	e.want(t, 200, "GET", "/healthz", "", "", "")
	e.want(t, 200, "GET", "/readyz", "", "", "")
	if b := e.want(t, 200, "GET", "/api/v1alpha1/whoami", viewer, "", ""); !strings.Contains(string(b), `"role":"viewer"`) || !strings.Contains(string(b), `"name":"Ada"`) {
		t.Errorf("whoami: %s", b)
	}
}

func TestTopologyOverridesAndEvents(t *testing.T) {
	e := setup(t)
	viewer := e.is.token(t, "arcflow", "af-viewer")
	editor := e.is.token(t, "arcflow", "af-editor")
	admin := e.is.token(t, "arcflow", "af-admin")

	var top struct {
		Nodes []struct {
			ID, Key, Name string
			NodeID        string `json:"node_id"`
		}
		Revision int64
	}
	b := e.want(t, 200, "GET", "/api/v1alpha1/topology?depth=3", viewer, "", "")
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	nodeID := map[string]string{}
	for _, n := range top.Nodes {
		nodeID[n.Key] = n.NodeID
	}
	web, group := nodeID["workload:lab/compose/shop/web"], nodeID["group:lab/shop"]
	if web == "" || group == "" {
		t.Fatalf("missing nodes: %s", b)
	}
	resp, text := e.do(t, "GET", "/api/v1alpha1/topology?depth=3&format=text", viewer, "", "")
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || !strings.Contains(string(text), "-> db  tcp/5432") {
		t.Errorf("text format: %s %s", resp.Header.Get("Content-Type"), text)
	}
	e.want(t, 404, "GET", "/api/v1alpha1/topology?parent=00000000-0000-0000-0000-000000000001", viewer, "", "")
	e.want(t, 404, "GET", "/api/v1alpha1/topology/events?parent=00000000-0000-0000-0000-000000000001", viewer, "", "")

	// Subscribe, then rename: the stream sends a snapshot, then a patch.
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1alpha1/topology/events?depth=3", nil)
	req.Header.Set("Authorization", "Bearer "+viewer)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	events := make(chan string, 10)
	go func() {
		sc := bufio.NewScanner(stream.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		ev := ""
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				ev = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				events <- ev + " " + v
			}
		}
	}()
	next := func() string {
		select {
		case ev := <-events:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
			return ""
		}
	}
	if ev := next(); !strings.HasPrefix(ev, "snapshot ") {
		t.Fatalf("first event %.80s", ev)
	}

	e.want(t, 403, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", viewer, mergePatch, `{"display_name":"Storefront"}`)
	e.want(t, 422, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", editor, mergePatch, `{"layout_direction":"down"}`)
	e.want(t, 422, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", editor, mergePatch, `{"type":"host"}`)
	e.want(t, 422, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", editor, mergePatch, `{"Display_Name":"x"}`)
	b = e.want(t, 200, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", editor, mergePatch, `{"display_name":"Storefront","icon":"nginx"}`)
	if string(b) == "" || !strings.Contains(string(b), `"display_name":"Storefront"`) {
		t.Errorf("merged fields: %s", b)
	}
	if ev := next(); !strings.HasPrefix(ev, "patch ") || !strings.Contains(ev, "Storefront") || !strings.Contains(ev, `"previous_revision"`) {
		t.Errorf("patch event: %.300s", ev)
	}
	e.want(t, 200, "PATCH", "/api/v1alpha1/nodes/"+group+"/overrides", editor, mergePatch, `{"layout_direction":"down"}`)
	e.want(t, 422, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", editor, mergePatch, `{"role":"backend"}`)
	e.want(t, 200, "PATCH", "/api/v1alpha1/nodes/"+group+"/overrides", editor, mergePatch, `{"role":"data"}`)
	e.want(t, 200, "GET", "/api/v1alpha1/topology?lens=architecture&parent="+group, editor, "", "")
	b = e.want(t, 200, "PATCH", "/api/v1alpha1/nodes/"+web+"/overrides", editor, mergePatch, `{"display_name":null}`)
	if strings.Contains(string(b), "display_name") || !strings.Contains(string(b), `"icon":"nginx"`) {
		t.Errorf("null did not remove only display_name: %s", b)
	}

	b = e.want(t, 200, "GET", "/api/v1alpha1/nodes/"+web, viewer, "", "")
	if !strings.Contains(string(b), `"overrides":{"icon":"nginx"}`) || !strings.Contains(string(b), `"hosts":[{`) {
		t.Errorf("node detail: %s", b)
	}
	// Each of the node's links names both ends.
	var nd struct {
		Edges []struct {
			From, To struct {
				NodeID string `json:"node_id"`
				Name   string
			}
		}
		Hosts []struct {
			NodeID string `json:"node_id"`
		}
		Path []string
	}
	_ = json.Unmarshal(b, &nd)
	if len(nd.Edges) == 0 {
		t.Errorf("node detail has no links: %s", b)
	}
	// Its path leads from the network to it: through its group in the
	// service lens, through its host in the host lens.
	lab := nodeID["network:lab"]
	if want := []string{lab, group, web}; !slices.Equal(nd.Path, want) {
		t.Errorf("service path %v, want %v", nd.Path, want)
	}
	_ = json.Unmarshal(e.want(t, 200, "GET", "/api/v1alpha1/nodes/"+web+"?lens=host&to=2026-01-01T00:00:00Z", viewer, "", ""), &nd)
	if want := []string{lab, nd.Hosts[0].NodeID, web}; !slices.Equal(nd.Path, want) {
		t.Errorf("host path %v, want %v", nd.Path, want)
	}
	for _, l := range nd.Edges {
		if l.From.Name == "" || l.To.Name == "" || (l.From.NodeID != web && l.To.NodeID != web) {
			t.Errorf("node detail link: %+v", l)
		}
	}
	// An edge detail with more links of the same map link lists each and
	// sums them; unknown ones are ignored.
	var edges struct {
		Edges []struct {
			EdgeIDs []string `json:"edge_ids"`
		}
	}
	_ = json.Unmarshal(e.want(t, 200, "GET", "/api/v1alpha1/topology?depth=3", viewer, "", ""), &edges)
	if len(edges.Edges) == 0 || len(edges.Edges[0].EdgeIDs) == 0 {
		t.Fatal("no edges")
	}
	eid := edges.Edges[0].EdgeIDs[0]
	b = e.want(t, 200, "GET", "/api/v1alpha1/edges/"+eid+"?with="+eid+",00000000-0000-0000-0000-000000000001", viewer, "", "")
	var ed struct {
		ID    string
		Links []struct {
			ID   string
			From struct{ Name string }
		}
		TotalRateBps *float64 `json:"total_rate_bps"`
		HostPairs    []struct {
			EdgeID string `json:"edge_id"`
		} `json:"host_pairs"`
	}
	if err := json.Unmarshal(b, &ed); err != nil || len(ed.Links) != 1 || ed.Links[0].ID != eid || ed.TotalRateBps == nil ||
		len(ed.HostPairs) == 0 || ed.HostPairs[0].EdgeID != eid {
		t.Errorf("edge detail: %s", b)
	}

	b = e.want(t, 200, "GET", "/api/v1alpha1/nodes?type=workload&limit=1", viewer, "", "")
	var page struct {
		Items      []map[string]any
		NextCursor *string `json:"next_cursor"`
	}
	_ = json.Unmarshal(b, &page)
	if len(page.Items) != 1 || page.NextCursor == nil {
		t.Fatalf("page 1: %s", b)
	}
	b = e.want(t, 200, "GET", "/api/v1alpha1/nodes?type=workload&limit=1&cursor="+*page.NextCursor, viewer, "", "")
	_ = json.Unmarshal(b, &page)
	if len(page.Items) != 1 || page.NextCursor != nil {
		t.Errorf("page 2: %s", b)
	}

	b = e.want(t, 200, "GET", "/api/v1alpha1/audit?action=node.override", admin, "", "")
	if strings.Count(string(b), `"action":"node.override"`) != 4 || !strings.Contains(string(b), `"actor_name":"Ada"`) {
		t.Errorf("audit: %s", b)
	}
}

func TestDatasourceSecrets(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")

	e.want(t, 422, "POST", "/api/v1alpha1/datasources", admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1","auth_type":"bearer"}`)
	b := e.want(t, 201, "POST", "/api/v1alpha1/datasources", admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1","auth_type":"bearer","bearer_token":"s3cr3t","enabled":false}`)
	if strings.Contains(string(b), "s3cr3t") || !strings.Contains(string(b), `"bearer_token":{"set":true`) {
		t.Fatalf("create: %s", b)
	}
	var ds struct{ ID string }
	_ = json.Unmarshal(b, &ds)
	e.want(t, 409, "POST", "/api/v1alpha1/datasources", admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1"}`)
	// The stored token never follows the datasource to another server.
	e.want(t, 422, "PATCH", "/api/v1alpha1/datasources/"+ds.ID, admin, mergePatch, `{"url":"http://127.0.0.2:1"}`)
	e.want(t, 200, "PATCH", "/api/v1alpha1/datasources/"+ds.ID, admin, mergePatch, `{"url":"http://127.0.0.1:1/vm"}`)
	e.want(t, 422, "PATCH", "/api/v1alpha1/datasources/"+ds.ID, admin, mergePatch, `{"bearer_token":null}`)

	secrets, _ := e.q.AllSecrets(context.Background())
	if len(secrets) != 1 || bytes.Contains(secrets[0].Ciphertext, []byte("s3cr3t")) {
		t.Fatalf("stored secrets: %d", len(secrets))
	}
	b = e.want(t, 200, "PATCH", "/api/v1alpha1/datasources/"+ds.ID, admin, mergePatch, `{"auth_type":"none","headers":{"X-Scope-OrgID":"a"}}`)
	if strings.Contains(string(b), "bearer_token") || !strings.Contains(string(b), `"X-Scope-OrgID":"a"`) {
		t.Errorf("patch: %s", b)
	}
	if secrets, _ = e.q.AllSecrets(context.Background()); len(secrets) != 0 {
		t.Errorf("secret left after auth_type none: %d", len(secrets))
	}
	b = e.want(t, 200, "POST", "/api/v1alpha1/datasources/"+ds.ID+"/test", admin, "", "")
	if !strings.Contains(string(b), `"ok":false`) {
		t.Errorf("test of an unreachable datasource: %s", b)
	}
	e.want(t, 204, "DELETE", "/api/v1alpha1/datasources/"+ds.ID, admin, "", "")
	e.want(t, 404, "GET", "/api/v1alpha1/datasources/"+ds.ID, admin, "", "")
	b = e.want(t, 200, "GET", "/api/v1alpha1/audit?target_type=datasource", admin, "", "")
	if strings.Count(string(b), `"action":"datasource.`) != 4 || strings.Contains(string(b), "s3cr3t") {
		t.Errorf("audit: %s", b)
	}
}

// A series selector must be label matchers, and headers follow the same
// rules as in the datasources file.
func TestDatasourceSelectorAndHeaders(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")
	const path = "/api/v1alpha1/datasources"
	for _, sel := range []string{`job`, `job=arcflow`, `job="a"} or vector(1) or up{x="y"`, `{job="a"}`, `job="a",`} {
		body, _ := json.Marshal(map[string]any{"name": "vm", "kind": "victoriametrics", "url": "http://127.0.0.1:1", "selector": sel})
		e.want(t, 422, "POST", path, admin, "application/json", string(body))
	}
	b := e.want(t, 422, "POST", path, admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1","headers":{"authorization":"Bearer s3cr3t"}}`)
	if !strings.Contains(string(b), "Authorization header") {
		t.Errorf("authorization header: %s", b)
	}
	b = e.want(t, 201, "POST", path, admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1","selector":"job=\"arcflow-exporter\", env!~\"dev|test\"","enabled":false}`)
	var ds struct{ ID, Selector string }
	_ = json.Unmarshal(b, &ds)
	if ds.Selector != `job="arcflow-exporter", env!~"dev|test"` {
		t.Fatalf("create: %s", b)
	}
	e.want(t, 422, "PATCH", path+"/"+ds.ID, admin, mergePatch, `{"selector":"job!"}`)
	e.want(t, 422, "PATCH", path+"/"+ds.ID, admin, mergePatch, `{"headers":{"Authorization":"Basic x"}}`)
	b = e.want(t, 200, "PATCH", path+"/"+ds.ID, admin, mergePatch, `{"selector":null}`)
	if !strings.Contains(string(b), `"selector":""`) {
		t.Errorf("clear selector: %s", b)
	}
}

// An icon URL must come from an allowed origin, which the page's policy
// also lets images load from.
func TestIconOrigins(t *testing.T) {
	e := setup(t)
	editor := e.is.token(t, "arcflow", "af-editor")
	var page struct{ Items []struct{ ID string } }
	_ = json.Unmarshal(e.want(t, 200, "GET", "/api/v1alpha1/nodes?type=host&limit=1", editor, "", ""), &page)
	path := "/api/v1alpha1/nodes/" + page.Items[0].ID + "/overrides"
	e.want(t, 422, "PATCH", path, editor, mergePatch, `{"icon":"https://tracker.example/pixel.svg"}`)
	e.want(t, 200, "PATCH", path, editor, mergePatch, `{"icon":"https://cdn/svg/redis.svg"}`)
	e.want(t, 200, "PATCH", path, editor, mergePatch, `{"icon":"redis"}`)
}

// A datasource from the datasources file can be read and tested, not
// changed or deleted.
func TestProvisionedDatasourceIsReadOnly(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")
	ds, err := e.q.InsertDatasource(context.Background(), db.InsertDatasourceParams{ID: [16]byte{1}, Name: "file", Kind: "prometheus",
		Url: "http://127.0.0.1:1", AuthType: "none", Headers: []byte("{}"), PollIntervalSeconds: 30, Provisioned: true})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1alpha1/datasources/" + ds.ID.String()
	if b := e.want(t, 200, "GET", path, admin, "", ""); !strings.Contains(string(b), `"provisioned":true`) {
		t.Errorf("get: %s", b)
	}
	b := e.want(t, 409, "PATCH", path, admin, mergePatch, `{"url":"http://127.0.0.1:2"}`)
	if !strings.Contains(string(b), "datasources file") {
		t.Errorf("patch: %s", b)
	}
	e.want(t, 409, "DELETE", path, admin, "", "")
	e.want(t, 409, "POST", "/api/v1alpha1/datasources", admin, "application/json",
		`{"name":"file","kind":"prometheus","url":"http://127.0.0.1:3"}`)
	e.want(t, 200, "POST", path+"/test", admin, "", "")
}
