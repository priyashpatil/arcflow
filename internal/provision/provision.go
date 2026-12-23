// Package provision sets datasources from the YAML file that
// ARCFLOW_DATASOURCES_FILE names. Load reads and checks the file; Apply makes
// the datasources it owns match it, in one transaction. Datasources added
// through the API are left alone, unless the file names one, which it then
// takes over.
package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.yaml.in/yaml/v3"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/internal/secrets"
)

type file struct {
	Datasources *[]source `yaml:"datasources"` // nil when the key is missing or null
}

type source struct {
	Name          string            `yaml:"name"`
	Kind          string            `yaml:"kind"`
	URL           string            `yaml:"url"`
	Auth          authFiles         `yaml:"auth"`
	TLS           tlsFiles          `yaml:"tls"`
	Headers       map[string]string `yaml:"headers"`
	Selector      string            `yaml:"selector"`
	AlertSelector string            `yaml:"alert_selector"`
	AlertsURL     string            `yaml:"alerts_url"`
	PollInterval  time.Duration     `yaml:"poll_interval"`
	Enabled       *bool             `yaml:"enabled"`
}

type authFiles struct {
	Type         string `yaml:"type"`
	Username     string `yaml:"username"`
	PasswordFile string `yaml:"password_file"`
	TokenFile    string `yaml:"token_file"`
}

type tlsFiles struct {
	CAFile     string `yaml:"ca_file"`
	CertFile   string `yaml:"cert_file"`
	KeyFile    string `yaml:"key_file"`
	SkipVerify bool   `yaml:"skip_verify"`
}

// Datasource is one checked entry of the file, with the files it names read.
type Datasource struct {
	Name     string
	Kind     string
	URL      string
	AuthType string
	Username *string
	Secret   string // password or bearer token; empty without auth
	Headers  map[string]string
	Selector string
	// AlertSelector and AlertsURL are nil when unset.
	AlertSelector *string
	AlertsURL     *string
	CAPEM         *string
	CertPEM       *string
	Key           string // TLS client key; empty without a client certificate
	SkipVerify    bool
	PollSeconds   int32
	Enabled       bool
}

// Load reads the file at path and checks every entry. Paths in it are
// relative to the file's folder.
func Load(path string) ([]Datasource, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var f file
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// A file that lost its list, such as a template that rendered nothing,
	// would otherwise delete every datasource it set.
	if f.Datasources == nil {
		return nil, fmt.Errorf("%s has no datasources list; write `datasources: []` to remove every datasource it set", path)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: want one YAML document", path)
	}
	dir := filepath.Dir(path)
	seen := map[string]bool{}
	out := make([]Datasource, 0, len(*f.Datasources))
	for i, s := range *f.Datasources {
		d, err := check(s, dir)
		if err != nil {
			return nil, fmt.Errorf("%s: datasource %d (%q): %w", path, i+1, s.Name, err)
		}
		if seen[d.Name] {
			return nil, fmt.Errorf("%s: datasource name %q is used twice", path, d.Name)
		}
		seen[d.Name] = true
		out = append(out, d)
	}
	return out, nil
}

func check(s source, dir string) (Datasource, error) {
	d := Datasource{Name: s.Name, Kind: s.Kind, URL: s.URL, AuthType: s.Auth.Type, Headers: s.Headers, Selector: s.Selector,
		SkipVerify: s.TLS.SkipVerify, Enabled: s.Enabled == nil || *s.Enabled}
	if d.Name == "" || len(d.Name) > 100 || strings.TrimSpace(d.Name) != d.Name {
		return d, errors.New("name must be 1 to 100 characters, without spaces around it")
	}
	if d.Kind != "prometheus" && d.Kind != "victoriametrics" {
		return d, fmt.Errorf("kind %q: want prometheus or victoriametrics", d.Kind)
	}
	if err := checkURL("url", d.URL); err != nil {
		return d, err
	}
	if s.AlertsURL != "" {
		if err := checkURL("alerts_url", s.AlertsURL); err != nil {
			return d, err
		}
		d.AlertsURL = &s.AlertsURL
	}
	if err := CheckHeaders(d.Headers); err != nil {
		return d, err
	}
	if err := CheckSelector(d.Selector); err != nil {
		return d, err
	}
	if s.AlertSelector != "" {
		if err := CheckSelector(s.AlertSelector); err != nil {
			return d, fmt.Errorf("alert_%w", err)
		}
		d.AlertSelector = &s.AlertSelector
	}
	var err error
	read := func(field, p string, trim bool) (string, error) {
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("%s: %w", field, err)
		}
		v := string(b)
		if trim {
			v = strings.TrimSpace(v)
		}
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%s: %s is empty", field, p)
		}
		return v, nil
	}
	a := s.Auth
	switch d.AuthType {
	case "", "none":
		d.AuthType = "none"
		if a.Username != "" || a.PasswordFile != "" || a.TokenFile != "" {
			return d, errors.New("auth fields need auth type basic or bearer")
		}
	case "basic":
		if a.Username == "" || a.PasswordFile == "" || a.TokenFile != "" {
			return d, errors.New("basic auth needs username and password_file, and no token_file")
		}
		d.Username = &a.Username
		if d.Secret, err = read("password_file", a.PasswordFile, true); err != nil {
			return d, err
		}
	case "bearer":
		if a.TokenFile == "" || a.Username != "" || a.PasswordFile != "" {
			return d, errors.New("bearer auth needs token_file, and no username or password_file")
		}
		if d.Secret, err = read("token_file", a.TokenFile, true); err != nil {
			return d, err
		}
	default:
		return d, fmt.Errorf("auth type %q: want none, basic, or bearer", d.AuthType)
	}
	if s.TLS.CAFile != "" {
		pem, err := read("ca_file", s.TLS.CAFile, false)
		if err != nil {
			return d, err
		}
		d.CAPEM = &pem
	}
	if (s.TLS.CertFile == "") != (s.TLS.KeyFile == "") {
		return d, errors.New("tls needs cert_file and key_file together")
	}
	if s.TLS.CertFile != "" {
		pem, err := read("cert_file", s.TLS.CertFile, false)
		if err != nil {
			return d, err
		}
		d.CertPEM = &pem
		if d.Key, err = read("key_file", s.TLS.KeyFile, false); err != nil {
			return d, err
		}
	}
	poll := s.PollInterval
	if poll == 0 {
		poll = 30 * time.Second
	}
	if poll < 5*time.Second || poll > time.Hour || poll%time.Second != 0 {
		return d, fmt.Errorf("poll_interval %s: want whole seconds from 5s to 1h", poll)
	}
	d.PollSeconds = int32(poll / time.Second)
	// Only the URL and TLS settings can fail to build a client.
	cfg := promql.Config{URL: d.URL, AlertsURL: s.AlertsURL, TLSClientKeyPEM: d.Key, TLSSkipVerify: d.SkipVerify}
	if d.CAPEM != nil {
		cfg.TLSCAPEM = *d.CAPEM
	}
	if d.CertPEM != nil {
		cfg.TLSClientCertPEM = *d.CertPEM
	}
	if _, err := promql.New(cfg); err != nil {
		return d, err
	}
	return d, nil
}

// checkURL checks a URL from the file, without echoing it: it may hold a
// password.
func checkURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(raw) > 2048 ||
		strings.ContainsFunc(raw, unicode.IsSpace) || strings.ContainsAny(raw, "?#") {
		return errors.New(field + ": want an http:// or https:// URL without spaces, a query, or a fragment")
	}
	if u.User != nil {
		return errors.New(field + " must not carry credentials; use auth")
	}
	return nil
}

// CheckHeaders checks a datasource's extra headers, which are stored
// unencrypted. The API checks them the same way.
func CheckHeaders(h map[string]string) error {
	for k, v := range h {
		if k == "" || strings.ContainsFunc(k, func(r rune) bool { return r <= ' ' || r == ':' || r > '~' }) ||
			strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("header %q: want a name without spaces or colons and a one-line value", k)
		}
		if strings.EqualFold(k, "Authorization") {
			return errors.New("an Authorization header would be stored unencrypted; use bearer auth (auth_type in the API, auth with a token_file in the datasources file)")
		}
	}
	return nil
}

// selectorRE is one or more PromQL label matchers, comma-separated, with
// double-quoted values.
var selectorRE = func() *regexp.Regexp {
	m := `\s*[a-zA-Z_][a-zA-Z0-9_]*\s*(?:=~|!~|!=|=)\s*"(?:[^"\\\x00-\x1f]|\\["\\])*"\s*`
	return regexp.MustCompile(`^` + m + `(?:,` + m + `)*$`)
}()

// MaxSelector is the longest series selector.
const MaxSelector = 1000

// CheckSelector checks a datasource's series selector: empty, or label
// matchers such as job="arcflow-exporter". The API checks it the same way.
func CheckSelector(sel string) error {
	if sel != "" && (len(sel) > MaxSelector || !selectorRE.MatchString(sel)) {
		return fmt.Errorf(`selector %q: want label matchers such as job="arcflow-exporter", comma-separated, with double-quoted values, at most %d characters`, sel, MaxSelector)
	}
	return nil
}

// Result counts what Apply did.
type Result struct {
	Created, Updated, Deleted, Unchanged int
}

// Apply makes the datasources the file owns match want: it adds new ones,
// updates changed ones, takes over a datasource of the same name added
// through the API, and deletes the ones no longer listed, with their
// secrets. A secret is sealed again only when its value changed. The poll
// manager picks the result up on its next Sync.
func Apply(ctx context.Context, pool *pgxpool.Pool, sec *secrets.Store, want []Datasource) (Result, error) {
	var r Result
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		audit := func(action string, id uuid.UUID, name string) error {
			eid, _ := uuid.NewV7()
			target, tid := "datasource", id.String()
			details, _ := json.Marshal(map[string]string{"name": name})
			return q.InsertAuditEvent(ctx, db.InsertAuditEventParams{ID: eid, ActorType: "system", ActorName: "datasources file",
				Action: action, TargetType: &target, TargetID: &tid, Details: details})
		}
		rows, err := q.AllDatasources(ctx)
		if err != nil {
			return err
		}
		have := map[string]db.Datasource{}
		for _, row := range rows {
			have[row.Name] = row
		}
		listed := map[string]bool{}
		for _, d := range want {
			listed[d.Name] = true
			var old *db.Datasource
			if row, ok := have[d.Name]; ok {
				old = &row
			}
			action, id, err := put(ctx, q, sec, old, d)
			if err != nil {
				return fmt.Errorf("datasource %q: %w", d.Name, err)
			}
			switch action {
			case "":
				r.Unchanged++
				continue
			case "datasource.create":
				r.Created++
			default:
				r.Updated++
			}
			if err := audit(action, id, d.Name); err != nil {
				return err
			}
		}
		for _, row := range rows {
			if !row.Provisioned || listed[row.Name] {
				continue
			}
			if err := q.DeleteDatasource(ctx, row.ID); err != nil {
				return err
			}
			for _, sid := range []uuid.NullUUID{row.AuthSecretID, row.TlsClientKeySecretID} {
				if sid.Valid {
					if err := q.DeleteSecret(ctx, sid.UUID); err != nil {
						return err
					}
				}
			}
			r.Deleted++
			if err := audit("datasource.delete", row.ID, row.Name); err != nil {
				return err
			}
		}
		return nil
	})
	return r, err
}

// put writes one datasource and its secrets, and says what it did: an
// audit action, or "" when nothing changed.
func put(ctx context.Context, q *db.Queries, sec *secrets.Store, old *db.Datasource, d Datasource) (string, uuid.UUID, error) {
	var authID, keyID uuid.NullUUID
	if old != nil {
		authID, keyID = old.AuthSecretID, old.TlsClientKeySecretID
	}
	var orphans []uuid.UUID
	// secret makes the slot hold value, keeping the row when the value is
	// the same and resealing it in place when it differs.
	secret := func(slot *uuid.NullUUID, value string) (bool, error) {
		switch {
		case value == "" && !slot.Valid:
			return false, nil
		case value == "":
			orphans = append(orphans, slot.UUID)
			*slot = uuid.NullUUID{}
			return true, nil
		case slot.Valid:
			row, err := q.GetSecret(ctx, slot.UUID)
			if err != nil {
				return false, err
			}
			// A secret that no longer opens, such as one sealed with a lost
			// key, is replaced.
			if pt, err := sec.Open(ctx, row); err == nil && string(pt) == value {
				return false, nil
			}
			p, err := sec.Seal(ctx, slot.UUID, []byte(value))
			if err != nil {
				return false, err
			}
			return true, q.UpdateSecret(ctx, db.UpdateSecretParams{Ciphertext: p.Ciphertext, Nonce: p.Nonce, WrappedKey: p.WrappedKey,
				KeyProvider: p.KeyProvider, KeyName: p.KeyName, KeyVersion: p.KeyVersion, ID: slot.UUID})
		default:
			id, _ := uuid.NewV7()
			p, err := sec.Seal(ctx, id, []byte(value))
			if err != nil {
				return false, err
			}
			*slot = uuid.NullUUID{UUID: id, Valid: true}
			return true, q.InsertSecret(ctx, p)
		}
	}
	authChanged, err := secret(&authID, d.Secret)
	if err != nil {
		return "", uuid.Nil, err
	}
	keyChanged, err := secret(&keyID, d.Key)
	if err != nil {
		return "", uuid.Nil, err
	}
	headers := d.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	hb, _ := json.Marshal(headers)

	action := "datasource.update"
	var saved db.Datasource
	switch {
	case old == nil:
		action = "datasource.create"
		id, _ := uuid.NewV7()
		saved, err = q.InsertDatasource(ctx, db.InsertDatasourceParams{ID: id, Name: d.Name, Kind: d.Kind, Url: d.URL, AuthType: d.AuthType,
			BasicUsername: d.Username, AuthSecretID: authID, Headers: hb, TlsCaPem: d.CAPEM, TlsClientCertPem: d.CertPEM,
			TlsClientKeySecretID: keyID, TlsSkipVerify: d.SkipVerify, PollIntervalSeconds: d.PollSeconds, Enabled: d.Enabled,
			Provisioned: true, Selector: d.Selector, AlertSelector: d.AlertSelector, AlertsUrl: d.AlertsURL})
	case !authChanged && !keyChanged && same(*old, d, headers):
		return "", old.ID, nil
	default:
		saved, err = q.UpdateDatasource(ctx, db.UpdateDatasourceParams{ID: old.ID, Name: d.Name, Kind: d.Kind, Url: d.URL, AuthType: d.AuthType,
			BasicUsername: d.Username, AuthSecretID: authID, Headers: hb, TlsCaPem: d.CAPEM, TlsClientCertPem: d.CertPEM,
			TlsClientKeySecretID: keyID, TlsSkipVerify: d.SkipVerify, PollIntervalSeconds: d.PollSeconds, Enabled: d.Enabled,
			Provisioned: true, Selector: d.Selector, AlertSelector: d.AlertSelector, AlertsUrl: d.AlertsURL})
	}
	if err != nil {
		return "", uuid.Nil, err
	}
	for _, id := range orphans {
		if err := q.DeleteSecret(ctx, id); err != nil {
			return "", uuid.Nil, err
		}
	}
	return action, saved.ID, nil
}

// same reports whether the stored row already matches d, secrets aside.
func same(row db.Datasource, d Datasource, headers map[string]string) bool {
	var stored map[string]string
	_ = json.Unmarshal(row.Headers, &stored)
	if stored == nil {
		stored = map[string]string{}
	}
	eq := func(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	return row.Provisioned && row.Kind == d.Kind && row.Url == d.URL && row.AuthType == d.AuthType &&
		eq(row.BasicUsername, d.Username) && maps.Equal(stored, headers) && eq(row.TlsCaPem, d.CAPEM) &&
		eq(row.TlsClientCertPem, d.CertPEM) && row.TlsSkipVerify == d.SkipVerify &&
		row.PollIntervalSeconds == d.PollSeconds && row.Enabled == d.Enabled && row.Selector == d.Selector &&
		eq(row.AlertSelector, d.AlertSelector) && eq(row.AlertsUrl, d.AlertsURL)
}
