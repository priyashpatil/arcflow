package provision

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/secrets"
	"github.com/priyashpatil/arcflow/internal/secrets/keys"
)

// write saves files into a temporary folder and returns its path.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadRefusesABadFile(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"empty":          {"", "no datasources list"},
		"null list":      {"datasources:", "no datasources list"},
		"no list":        {"{}", "no datasources list"},
		"two documents":  {"datasources: []\n---\ndatasources: []", "one YAML document"},
		"url password":   {"datasources: [{name: m, kind: prometheus, url: 'htp://u:hunter2@x'}]", "want an http"},
		"auth header":    {"datasources: [{name: m, kind: prometheus, url: 'http://x', headers: {Authorization: 'Bearer t'}}]", "token_file"},
		"unknown kind":   {"datasources: [{name: m, kind: loki, url: 'http://x'}]", "kind"},
		"url query":      {"datasources: [{name: m, kind: prometheus, url: 'http://x/?a=b'}]", "query"},
		"url fragment":   {"datasources: [{name: m, kind: prometheus, url: 'http://x/#a'}]", "fragment"},
		"inline secret":  {"datasources: [{name: m, kind: prometheus, url: 'http://x', auth: {type: bearer, token: s3cr3t}}]", "field token not found"},
		"missing secret": {"datasources: [{name: m, kind: prometheus, url: 'http://x', auth: {type: bearer, token_file: nope}}]", "token_file"},
		"credentials":    {"datasources: [{name: m, kind: prometheus, url: 'http://u:p@x'}]", "credentials"},
		"duplicate":      {"datasources: [{name: m, kind: prometheus, url: 'http://x'}, {name: m, kind: prometheus, url: 'http://y'}]", "used twice"},
		"short poll":     {"datasources: [{name: m, kind: prometheus, url: 'http://x', poll_interval: 1s}]", "poll_interval"},
		"half tls":       {"datasources: [{name: m, kind: prometheus, url: 'https://x', tls: {cert_file: c.pem}}]", "together"},
		"bare selector":  {"datasources: [{name: m, kind: prometheus, url: 'http://x', selector: job}]", "selector"},
		"braced":         {`datasources: [{name: m, kind: prometheus, url: 'http://x', selector: '{job="a"}'}]`, "selector"},
		"injection":      {`datasources: [{name: m, kind: prometheus, url: 'http://x', selector: 'job="a"} or vector(1) or up{a="b"'}]`, "selector"},
		"alert selector": {`datasources: [{name: m, kind: prometheus, url: 'http://x', alert_selector: 'team="a"} or vector(1'}]`, "alert_selector"},
		"alerts url":     {"datasources: [{name: m, kind: prometheus, url: 'http://x', alerts_url: 'http://x/?a=b'}]", "alerts_url"},
		"alerts creds":   {"datasources: [{name: m, kind: prometheus, url: 'http://x', alerts_url: 'http://u:hunter2@x'}]", "alerts_url must not carry credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := write(t, map[string]string{"ds.yaml": tc.yaml})
			_, err := Load(filepath.Join(dir, "ds.yaml"))
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestLoadReadsSecretFilesBesideIt(t *testing.T) {
	dir := write(t, map[string]string{
		"ds.yaml": `datasources:
  - name: metrics
    kind: victoriametrics
    url: http://vm:8428
    auth: {type: basic, username: arcflow, password_file: password}
    headers: {X-Scope-OrgID: prod}
    selector: 'job="arcflow-exporter",env=~"prod.*"'
    alert_selector: 'team="net"'
    alerts_url: http://vmalert:8880
    poll_interval: 1m
    enabled: false
`,
		"password": "s3cr3t\n",
	})
	got, err := Load(filepath.Join(dir, "ds.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d := got[0]
	if d.Secret != "s3cr3t" || *d.Username != "arcflow" || d.PollSeconds != 60 || d.Enabled || d.Headers["X-Scope-OrgID"] != "prod" ||
		d.Selector != `job="arcflow-exporter",env=~"prod.*"` || *d.AlertSelector != `team="net"` || *d.AlertsURL != "http://vmalert:8880" {
		t.Errorf("loaded %+v", d)
	}
}

func setup(t *testing.T) (*pgxpool.Pool, *db.Queries, *secrets.Store) {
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
	k, _ := keys.NewLocal("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", "")
	return pool, db.New(pool), secrets.New(k)
}

func TestApplyMatchesTheFile(t *testing.T) {
	pool, q, sec := setup(t)
	ctx := context.Background()
	apply := func(want Result, ds ...Datasource) {
		t.Helper()
		got, err := Apply(ctx, pool, sec, ds)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("apply: %+v, want %+v", got, want)
		}
	}
	byName := func() map[string]db.Datasource {
		t.Helper()
		rows, err := q.AllDatasources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]db.Datasource{}
		for _, r := range rows {
			m[r.Name] = r
		}
		return m
	}
	opened := func(r db.Datasource) string {
		t.Helper()
		s, err := q.GetSecret(ctx, r.AuthSecretID.UUID)
		if err != nil {
			t.Fatal(err)
		}
		pt, err := sec.Open(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return string(pt)
	}

	// A datasource added through the API.
	if _, err := q.InsertDatasource(ctx, db.InsertDatasourceParams{ID: [16]byte{1}, Name: "ui", Kind: "prometheus",
		Url: "http://ui:9090", AuthType: "none", Headers: []byte("{}"), PollIntervalSeconds: 30, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	vm := Datasource{Name: "vm", Kind: "victoriametrics", URL: "http://vm:8428", AuthType: "bearer", Secret: "t1",
		Headers: map[string]string{"X-Scope-OrgID": "prod"}, PollSeconds: 30, Enabled: true}
	prom := Datasource{Name: "prom", Kind: "prometheus", URL: "http://prom:9090", AuthType: "none", PollSeconds: 30, Enabled: true}

	apply(Result{Created: 2}, vm, prom)
	before := byName()
	if !before["vm"].Provisioned || before["ui"].Provisioned || opened(before["vm"]) != "t1" {
		t.Fatalf("after create: %+v", before)
	}
	secretRow, _ := q.GetSecret(ctx, before["vm"].AuthSecretID.UUID)

	apply(Result{Unchanged: 2}, vm, prom)
	if !byName()["vm"].UpdatedAt.Equal(before["vm"].UpdatedAt) {
		t.Error("an unchanged datasource was written, which restarts its poller")
	}

	vm.URL = "http://vm:8428/select/0"
	apply(Result{Updated: 1, Unchanged: 1}, vm, prom)
	if again, _ := q.GetSecret(ctx, before["vm"].AuthSecretID.UUID); !bytes.Equal(again.Ciphertext, secretRow.Ciphertext) {
		t.Error("an unchanged token was sealed again")
	}

	vm.Secret = "t2"
	apply(Result{Updated: 1, Unchanged: 1}, vm, prom)
	after := byName()
	if after["vm"].AuthSecretID != before["vm"].AuthSecretID || opened(after["vm"]) != "t2" {
		t.Error("a changed token was not resealed in place")
	}

	vm.Selector = `job="arcflow-exporter"`
	apply(Result{Updated: 1, Unchanged: 1}, vm, prom)
	if byName()["vm"].Selector != vm.Selector {
		t.Error("a changed selector was not written")
	}

	alertSel, alertsURL := `team="net"`, "http://vmalert:8880"
	vm.AlertSelector, vm.AlertsURL = &alertSel, &alertsURL
	apply(Result{Updated: 1, Unchanged: 1}, vm, prom)
	if r := byName()["vm"]; *r.AlertSelector != alertSel || *r.AlertsUrl != alertsURL {
		t.Error("a changed alert selector or alerts URL was not written")
	}
	apply(Result{Unchanged: 2}, vm, prom)

	// Dropping prom from the file deletes it; the API's datasource stays.
	apply(Result{Deleted: 1, Unchanged: 1}, vm)
	if m := byName(); len(m) != 2 || m["ui"].Provisioned {
		t.Fatalf("after removal: %+v", m)
	}

	// Naming the API's datasource takes it over; no auth deletes the token.
	vm.AuthType, vm.Secret = "none", ""
	ui := Datasource{Name: "ui", Kind: "prometheus", URL: "http://ui:9090", AuthType: "none", PollSeconds: 30, Enabled: true}
	apply(Result{Updated: 2}, vm, ui)
	if !byName()["ui"].Provisioned {
		t.Error("the file did not take over the datasource it names")
	}
	if s, _ := q.AllSecrets(ctx); len(s) != 0 {
		t.Errorf("secrets left: %d", len(s))
	}

	apply(Result{Deleted: 2})
	if m := byName(); len(m) != 0 {
		t.Errorf("left: %+v", m)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE actor_type = 'system' AND action LIKE 'datasource.%'`).Scan(&n)
	if n != 11 {
		t.Errorf("audit events: %d, want 11", n)
	}
}
