package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/poll"
	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/internal/provision"
	"github.com/priyashpatil/arcflow/internal/topology"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// DatasourceForm is a datasource as written. Secret fields are write-only.
type DatasourceForm struct {
	Name                string            `json:"name" minLength:"1" maxLength:"100"`
	Kind                string            `json:"kind" enum:"prometheus,victoriametrics"`
	URL                 string            `json:"url" maxLength:"2048" pattern:"^https?://[^\\s]+$"`
	AuthType            string            `json:"auth_type,omitempty" enum:"none,basic,bearer" default:"none"`
	BasicUsername       *string           `json:"basic_username,omitempty" nullable:"true" maxLength:"200"`
	Password            *string           `json:"password,omitempty" nullable:"true" writeOnly:"true" doc:"basic auth; write-only"`
	BearerToken         *string           `json:"bearer_token,omitempty" nullable:"true" writeOnly:"true" doc:"write-only"`
	Headers             map[string]string `json:"headers,omitempty" doc:"Non-secret headers, such as X-Scope-OrgID"`
	Selector            string            `json:"selector,omitempty" maxLength:"1000" doc:"Label matchers every query for ArcFlow's metrics adds, such as job=\"arcflow-exporter\"; empty matches all"`
	AlertSelector       *string           `json:"alert_selector,omitempty" nullable:"true" maxLength:"1000" doc:"Label matchers the ALERTS queries add, such as team=\"net\"; unset or empty shows every alert but severity=\"none\""`
	AlertsURL           *string           `json:"alerts_url,omitempty" nullable:"true" maxLength:"2048" pattern:"^(https?://[^\\s]+)?$" doc:"Base URL of a Prometheus-compatible alerts API (GET <alerts_url>/api/v1/alerts), such as vmalert's; unset or empty uses url"`
	TLSCAPEM            *string           `json:"tls_ca_pem,omitempty" nullable:"true"`
	TLSClientCertPEM    *string           `json:"tls_client_cert_pem,omitempty" nullable:"true"`
	TLSClientKey        *string           `json:"tls_client_key,omitempty" nullable:"true" writeOnly:"true" doc:"PEM; write-only"`
	TLSSkipVerify       bool              `json:"tls_skip_verify,omitempty"`
	PollIntervalSeconds int               `json:"poll_interval_seconds,omitempty" minimum:"5" maximum:"3600" default:"30"`
	Enabled             *bool             `json:"enabled,omitempty" default:"true"`
}

// DatasourcePatch is a JSON Merge Patch over a datasource; null clears a
// field or deletes a secret.
type DatasourcePatch struct {
	Name                *string            `json:"name,omitempty" minLength:"1" maxLength:"100"`
	Kind                *string            `json:"kind,omitempty" enum:"prometheus,victoriametrics"`
	URL                 *string            `json:"url,omitempty" maxLength:"2048" pattern:"^https?://[^\\s]+$"`
	AuthType            *string            `json:"auth_type,omitempty" enum:"none,basic,bearer"`
	BasicUsername       *string            `json:"basic_username,omitempty" nullable:"true" maxLength:"200"`
	Password            *string            `json:"password,omitempty" nullable:"true" writeOnly:"true"`
	BearerToken         *string            `json:"bearer_token,omitempty" nullable:"true" writeOnly:"true"`
	Headers             *map[string]string `json:"headers,omitempty"`
	Selector            *string            `json:"selector,omitempty" maxLength:"1000"`
	AlertSelector       *string            `json:"alert_selector,omitempty" nullable:"true" maxLength:"1000"`
	AlertsURL           *string            `json:"alerts_url,omitempty" nullable:"true" maxLength:"2048" pattern:"^(https?://[^\\s]+)?$"`
	TLSCAPEM            *string            `json:"tls_ca_pem,omitempty" nullable:"true"`
	TLSClientCertPEM    *string            `json:"tls_client_cert_pem,omitempty" nullable:"true"`
	TLSClientKey        *string            `json:"tls_client_key,omitempty" nullable:"true" writeOnly:"true"`
	TLSSkipVerify       *bool              `json:"tls_skip_verify,omitempty"`
	PollIntervalSeconds *int               `json:"poll_interval_seconds,omitempty" minimum:"5" maximum:"3600"`
	Enabled             *bool              `json:"enabled,omitempty"`
}

// SecretState says whether a write-only secret is set.
type SecretState struct {
	Set       bool      `json:"set"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Datasource is a datasource as read: secrets show only their state.
type Datasource struct {
	ID                  uuid.UUID         `json:"id"`
	Name                string            `json:"name"`
	Kind                string            `json:"kind" enum:"prometheus,victoriametrics"`
	URL                 string            `json:"url"`
	AuthType            string            `json:"auth_type" enum:"none,basic,bearer"`
	BasicUsername       *string           `json:"basic_username"`
	Password            *SecretState      `json:"password,omitempty"`
	BearerToken         *SecretState      `json:"bearer_token,omitempty"`
	Headers             map[string]string `json:"headers"`
	Selector            string            `json:"selector"`
	AlertSelector       *string           `json:"alert_selector"`
	AlertsURL           *string           `json:"alerts_url"`
	TLSCAPEM            *string           `json:"tls_ca_pem"`
	TLSClientCertPEM    *string           `json:"tls_client_cert_pem"`
	TLSClientKey        *SecretState      `json:"tls_client_key,omitempty"`
	TLSSkipVerify       bool              `json:"tls_skip_verify"`
	PollIntervalSeconds int               `json:"poll_interval_seconds"`
	Enabled             bool              `json:"enabled"`
	Provisioned         bool              `json:"provisioned" doc:"Set from ARCFLOW_DATASOURCES_FILE; the API cannot change or delete it"`
	CreatedBy           *string           `json:"created_by"`
	CreatedAt           time.Time         `json:"created_at"`
	UpdatedAt           time.Time         `json:"updated_at"`
	Status              *poll.Status      `json:"status,omitempty" doc:"Live poll status; detail only"`
}

// TestResult is what a datasource check found.
type TestResult struct {
	OK        bool           `json:"ok"`
	Error     *string        `json:"error"`
	Exporters map[string]int `json:"exporters" doc:"ArcFlow exporters by contract version"`
	Targets   int            `json:"targets" doc:"Scrape targets (up series)"`
}

type idInput struct {
	ID string `path:"id" format:"uuid"`
}

type datasourcePatchInput struct {
	ID      string `path:"id" format:"uuid"`
	RawBody []byte
	Body    DatasourcePatch `contentType:"application/merge-patch+json"`
}

// secretChange is what a write does to one secret: nothing, set, or clear.
type secretChange struct {
	value *string
	clear bool
}

func (s *Server) datasource(ctx context.Context, q *db.Queries, ds db.Datasource) (Datasource, error) {
	d := Datasource{ID: ds.ID, Name: ds.Name, Kind: ds.Kind, URL: ds.Url, AuthType: ds.AuthType, BasicUsername: ds.BasicUsername,
		Headers: map[string]string{}, Selector: ds.Selector, AlertSelector: ds.AlertSelector, AlertsURL: ds.AlertsUrl, TLSCAPEM: ds.TlsCaPem, TLSClientCertPEM: ds.TlsClientCertPem, TLSSkipVerify: ds.TlsSkipVerify,
		PollIntervalSeconds: int(ds.PollIntervalSeconds), Enabled: ds.Enabled, Provisioned: ds.Provisioned, CreatedBy: ds.CreatedBy, CreatedAt: ds.CreatedAt, UpdatedAt: ds.UpdatedAt}
	_ = json.Unmarshal(ds.Headers, &d.Headers)
	state := func(id uuid.NullUUID) (*SecretState, error) {
		if !id.Valid {
			return nil, nil
		}
		sec, err := q.GetSecret(ctx, id.UUID)
		if err != nil {
			return nil, err
		}
		return &SecretState{Set: true, UpdatedAt: sec.UpdatedAt}, nil
	}
	st, err := state(ds.AuthSecretID)
	if err != nil {
		return d, err
	}
	switch ds.AuthType {
	case "basic":
		d.Password = st
	case "bearer":
		d.BearerToken = st
	}
	d.TLSClientKey, err = state(ds.TlsClientKeySecretID)
	return d, err
}

// form turns a stored datasource back into its form, without secrets.
func form(ds db.Datasource) DatasourceForm {
	f := DatasourceForm{Name: ds.Name, Kind: ds.Kind, URL: ds.Url, AuthType: ds.AuthType, BasicUsername: ds.BasicUsername, Selector: ds.Selector,
		AlertSelector: ds.AlertSelector, AlertsURL: ds.AlertsUrl, TLSCAPEM: ds.TlsCaPem, TLSClientCertPEM: ds.TlsClientCertPem, TLSSkipVerify: ds.TlsSkipVerify,
		PollIntervalSeconds: int(ds.PollIntervalSeconds), Enabled: &ds.Enabled}
	_ = json.Unmarshal(ds.Headers, &f.Headers)
	return f
}

// clientConfig is the client a form describes, with the secrets it carries.
func clientConfig(f DatasourceForm) promql.Config {
	c := promql.Config{URL: f.URL, Headers: f.Headers, TLSSkipVerify: f.TLSSkipVerify, Selector: f.Selector}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	c.AlertSelector, c.AlertsURL = str(f.AlertSelector), str(f.AlertsURL)
	switch f.AuthType {
	case "basic":
		c.Username, c.Password = str(f.BasicUsername), str(f.Password)
	case "bearer":
		c.BearerToken = str(f.BearerToken)
	}
	c.TLSCAPEM = str(f.TLSCAPEM)
	if f.TLSClientKey != nil {
		c.TLSClientCertPEM, c.TLSClientKeyPEM = str(f.TLSClientCertPEM), *f.TLSClientKey
	}
	return c
}

// save writes a datasource and its secrets in one transaction. existing is
// nil on create.
func (s *Server) save(ctx context.Context, existing *db.Datasource, f DatasourceForm, authSec, keySec secretChange, details map[string]any) (db.Datasource, error) {
	if f.AuthType == "" {
		f.AuthType = "none"
	}
	if f.PollIntervalSeconds == 0 {
		f.PollIntervalSeconds = 30
	}
	if f.Name == "" || f.Kind == "" || f.URL == "" {
		return db.Datasource{}, huma.Error422UnprocessableEntity("name, kind, and url are required")
	}
	if u, err := url.Parse(f.URL); err != nil || u.User != nil {
		return db.Datasource{}, huma.Error422UnprocessableEntity("url must not carry credentials; use auth_type basic")
	}
	if f.AuthType == "basic" && (f.BasicUsername == nil || *f.BasicUsername == "") {
		return db.Datasource{}, huma.Error422UnprocessableEntity("basic auth needs basic_username")
	}
	if err := provision.CheckHeaders(f.Headers); err != nil {
		return db.Datasource{}, huma.Error422UnprocessableEntity(err.Error())
	}
	if err := provision.CheckSelector(f.Selector); err != nil {
		return db.Datasource{}, huma.Error422UnprocessableEntity(err.Error())
	}
	if f.AlertSelector != nil && *f.AlertSelector == "" {
		f.AlertSelector = nil
	}
	if f.AlertSelector != nil {
		if err := provision.CheckSelector(*f.AlertSelector); err != nil {
			return db.Datasource{}, huma.Error422UnprocessableEntity("alert_" + err.Error())
		}
	}
	if f.AlertsURL != nil && *f.AlertsURL == "" {
		f.AlertsURL = nil
	}
	if _, err := promql.New(clientConfig(f)); err != nil {
		return db.Datasource{}, huma.Error422UnprocessableEntity(err.Error())
	}
	headers, _ := json.Marshal(f.Headers)
	if f.Headers == nil {
		headers = []byte("{}")
	}
	enabled := f.Enabled == nil || *f.Enabled

	var saved db.Datasource
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		var orphans []uuid.UUID
		var authID, keyID uuid.NullUUID
		if existing != nil {
			authID, keyID = existing.AuthSecretID, existing.TlsClientKeySecretID
		}
		// put seals value into the secret slot, replacing its row in place
		// when it holds the same kind of secret.
		put := func(slot *uuid.NullUUID, value string, reuse bool) error {
			if slot.Valid && reuse {
				p, err := s.secrets.Seal(ctx, slot.UUID, []byte(value))
				if err != nil {
					return err
				}
				return q.UpdateSecret(ctx, db.UpdateSecretParams{Ciphertext: p.Ciphertext, Nonce: p.Nonce, WrappedKey: p.WrappedKey,
					KeyProvider: p.KeyProvider, KeyName: p.KeyName, KeyVersion: p.KeyVersion, ID: slot.UUID})
			}
			if slot.Valid {
				orphans = append(orphans, slot.UUID)
			}
			id, _ := uuid.NewV7()
			p, err := s.secrets.Seal(ctx, id, []byte(value))
			if err != nil {
				return err
			}
			*slot = uuid.NullUUID{UUID: id, Valid: true}
			return q.InsertSecret(ctx, p)
		}
		sameAuth := existing != nil && existing.AuthType == f.AuthType
		// Stored credentials never follow the datasource to another server.
		moved := existing != nil && (origin(existing.Url) != origin(f.URL) ||
			origin(alertsBase(existing.Url, existing.AlertsUrl)) != origin(alertsBase(f.URL, f.AlertsURL)))
		authField := map[string]string{"basic": "password", "bearer": "bearer_token"}[f.AuthType]
		switch {
		case f.AuthType == "none":
			if authID.Valid {
				orphans = append(orphans, authID.UUID)
				authID = uuid.NullUUID{}
				details["auth_secret"] = "deleted"
			}
		case authSec.value != nil:
			if err := put(&authID, *authSec.value, sameAuth); err != nil {
				return err
			}
			details["auth_secret"] = "set"
		case authSec.clear:
			return huma.Error422UnprocessableEntity(authField + " cannot be removed; set auth_type to none")
		case moved:
			return huma.Error422UnprocessableEntity("a new server address needs " + authField + " sent again")
		case !sameAuth || !authID.Valid:
			return huma.Error422UnprocessableEntity(f.AuthType + " auth needs " + authField)
		}
		switch {
		case keySec.value != nil:
			if err := put(&keyID, *keySec.value, true); err != nil {
				return err
			}
			details["tls_client_key"] = "set"
		case keySec.clear && keyID.Valid:
			orphans = append(orphans, keyID.UUID)
			keyID = uuid.NullUUID{}
			details["tls_client_key"] = "deleted"
		case moved && keyID.Valid:
			return huma.Error422UnprocessableEntity("a new server address needs tls_client_key sent again")
		}
		var err error
		if existing == nil {
			id, _ := uuid.NewV7()
			saved, err = q.InsertDatasource(ctx, db.InsertDatasourceParams{ID: id, Name: f.Name, Kind: f.Kind, Url: f.URL, AuthType: f.AuthType,
				BasicUsername: f.BasicUsername, AuthSecretID: authID, Headers: headers, TlsCaPem: f.TLSCAPEM, TlsClientCertPem: f.TLSClientCertPEM,
				TlsClientKeySecretID: keyID, TlsSkipVerify: f.TLSSkipVerify, PollIntervalSeconds: int32(f.PollIntervalSeconds), Enabled: enabled,
				CreatedBy: &principal(ctx).Subject, Selector: f.Selector, AlertSelector: f.AlertSelector, AlertsUrl: f.AlertsURL})
		} else {
			saved, err = q.UpdateDatasource(ctx, db.UpdateDatasourceParams{ID: existing.ID, Name: f.Name, Kind: f.Kind, Url: f.URL, AuthType: f.AuthType,
				BasicUsername: f.BasicUsername, AuthSecretID: authID, Headers: headers, TlsCaPem: f.TLSCAPEM, TlsClientCertPem: f.TLSClientCertPEM,
				TlsClientKeySecretID: keyID, TlsSkipVerify: f.TLSSkipVerify, PollIntervalSeconds: int32(f.PollIntervalSeconds), Enabled: enabled, Selector: f.Selector,
				AlertSelector: f.AlertSelector, AlertsUrl: f.AlertsURL})
		}
		if err != nil {
			return err
		}
		for _, id := range orphans {
			if err := q.DeleteSecret(ctx, id); err != nil {
				return err
			}
		}
		action := "datasource.update"
		if existing == nil {
			action = "datasource.create"
		}
		details["name"] = f.Name
		return s.audit(ctx, q, action, "datasource", saved.ID.String(), details)
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return saved, huma.Error409Conflict("a datasource with this name exists")
	}
	var se huma.StatusError
	if errors.As(err, &se) {
		return saved, se
	}
	if err != nil {
		return saved, internal(err)
	}
	if err := s.polls.Sync(ctx); err != nil {
		s.log.Error("restart pollers", "err", err)
	}
	return saved, nil
}

// managed refuses a change to a datasource the datasources file owns.
func managed() error {
	return huma.Error409Conflict("the datasources file manages this datasource; change it there and restart ArcFlow")
}

// origin is a URL's scheme and host, the server its credentials go to.
func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// alertsBase is where a datasource's alerts API is, which also gets its
// credentials.
func alertsBase(dsURL string, alertsURL *string) string {
	if alertsURL != nil {
		return *alertsURL
	}
	return dsURL
}

func (s *Server) test(ctx context.Context, cfg promql.Config) TestResult {
	r := TestResult{Exporters: map[string]int{}}
	fail := func(err error) TestResult {
		msg := err.Error()
		r.Error = &msg
		return r
	}
	if err := provision.CheckSelector(cfg.Selector); err != nil {
		return fail(err)
	}
	c, err := promql.New(cfg)
	if err != nil {
		return fail(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	now := time.Now()
	info, err := c.Query(ctx, "count by ("+contract.LabelContract+") ("+topology.Series(contract.ExporterInfo, c.Selector())+")", now)
	if err != nil {
		return fail(err)
	}
	for _, s := range info {
		r.Exporters[s.Labels[contract.LabelContract]] = int(s.Value)
	}
	up, err := c.Query(ctx, "count(up)", now)
	if err != nil {
		return fail(err)
	}
	if len(up) > 0 {
		r.Targets = int(up[0].Value)
	}
	r.OK = true
	return r
}

func (s *Server) registerDatasources() {
	type dsOut struct{ Body Datasource }

	huma.Register(s.api, op(http.MethodGet, "/datasources", "listDatasources", auth.Admin, "List datasources", 400),
		func(ctx context.Context, in *PageQuery) (*struct{ Body Page[Datasource] }, error) {
			var c struct {
				Name string `json:"n"`
			}
			if err := decodeCursor(in.Cursor, &c); err != nil {
				return nil, err
			}
			lim := in.limit()
			rows, err := s.q.ListDatasources(ctx, db.ListDatasourcesParams{AfterName: c.Name, Lim: lim + 1})
			if err != nil {
				return nil, internal(err)
			}
			out := &struct{ Body Page[Datasource] }{Body: Page[Datasource]{Items: []Datasource{}}}
			if len(rows) > int(lim) {
				rows = rows[:lim]
				c.Name = rows[len(rows)-1].Name
				out.Body.NextCursor = encodeCursor(c)
			}
			for _, ds := range rows {
				d, err := s.datasource(ctx, s.q, ds)
				if err != nil {
					return nil, internal(err)
				}
				out.Body.Items = append(out.Body.Items, d)
			}
			return out, nil
		})

	huma.Register(s.api, op(http.MethodGet, "/datasources/{id}", "getDatasource", auth.Admin, "Datasource detail with poll status", 404),
		func(ctx context.Context, in *idInput) (*dsOut, error) {
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			ds, err := s.q.GetDatasource(ctx, id)
			if err != nil {
				return nil, notFound(err, "datasource")
			}
			d, err := s.datasource(ctx, s.q, ds)
			if err != nil {
				return nil, internal(err)
			}
			if st, ok := s.polls.Status(id); ok {
				d.Status = &st
			}
			return &dsOut{d}, nil
		})

	create := op(http.MethodPost, "/datasources", "createDatasource", auth.Admin, "Add a datasource", 409, 422)
	create.DefaultStatus = http.StatusCreated
	huma.Register(s.api, create, func(ctx context.Context, in *struct{ Body DatasourceForm }) (*dsOut, error) {
		f := in.Body
		authSec := secretChange{value: map[string]*string{"basic": f.Password, "bearer": f.BearerToken}[f.AuthType]}
		saved, err := s.save(ctx, nil, f, authSec, secretChange{value: f.TLSClientKey}, map[string]any{})
		if err != nil {
			return nil, err
		}
		d, err := s.datasource(ctx, s.q, saved)
		if err != nil {
			return nil, internal(err)
		}
		return &dsOut{d}, nil
	})

	huma.Register(s.api, op(http.MethodPatch, "/datasources/{id}", "patchDatasource", auth.Admin,
		"Change a datasource (JSON Merge Patch)", 404, 409, 422),
		func(ctx context.Context, in *datasourcePatchInput) (*dsOut, error) {
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			existing, err := s.q.GetDatasource(ctx, id)
			if err != nil {
				return nil, notFound(err, "datasource")
			}
			if existing.Provisioned {
				return nil, managed()
			}
			var patch map[string]json.RawMessage
			if err := json.Unmarshal(in.RawBody, &patch); err != nil {
				return nil, huma.Error400BadRequest("body must be a JSON object")
			}
			// Merge the patch over the stored form: null removes a field.
			base, _ := json.Marshal(form(existing))
			var merged map[string]json.RawMessage
			_ = json.Unmarshal(base, &merged)
			for k, v := range patch {
				if string(v) == "null" {
					delete(merged, k)
				} else {
					merged[k] = v
				}
			}
			mb, _ := json.Marshal(merged)
			var f DatasourceForm
			if err := json.Unmarshal(mb, &f); err != nil {
				return nil, huma.Error422UnprocessableEntity(err.Error())
			}
			change := func(field string) secretChange {
				v, ok := patch[field]
				if !ok {
					return secretChange{}
				}
				if string(v) == "null" {
					return secretChange{clear: true}
				}
				var s string
				_ = json.Unmarshal(v, &s)
				return secretChange{value: &s}
			}
			authSec := change(map[string]string{"basic": "password", "bearer": "bearer_token"}[f.AuthType])
			fields := slices.Sorted(maps.Keys(patch))
			saved, err := s.save(ctx, &existing, f, authSec, change("tls_client_key"), map[string]any{"fields": fields})
			if err != nil {
				return nil, err
			}
			d, err := s.datasource(ctx, s.q, saved)
			if err != nil {
				return nil, internal(err)
			}
			return &dsOut{d}, nil
		})

	del := op(http.MethodDelete, "/datasources/{id}", "deleteDatasource", auth.Admin, "Remove a datasource and its secrets", 404, 409)
	del.DefaultStatus = http.StatusNoContent
	huma.Register(s.api, del, func(ctx context.Context, in *idInput) (*struct{}, error) {
		id, err := parseID(in.ID)
		if err != nil {
			return nil, err
		}
		err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			q := db.New(tx)
			ds, err := q.GetDatasource(ctx, id)
			if err != nil {
				return err
			}
			if ds.Provisioned {
				return managed()
			}
			if err := q.DeleteDatasource(ctx, id); err != nil {
				return err
			}
			for _, sid := range []uuid.NullUUID{ds.AuthSecretID, ds.TlsClientKeySecretID} {
				if sid.Valid {
					if err := q.DeleteSecret(ctx, sid.UUID); err != nil {
						return err
					}
				}
			}
			return s.audit(ctx, q, "datasource.delete", "datasource", id.String(), map[string]any{"name": ds.Name})
		})
		var se huma.StatusError
		if errors.As(err, &se) {
			return nil, se
		}
		if err != nil {
			return nil, notFound(err, "datasource")
		}
		if err := s.polls.Sync(ctx); err != nil {
			s.log.Error("restart pollers", "err", err)
		}
		return nil, nil
	})

	huma.Register(s.api, op(http.MethodPost, "/datasources/test", "testDatasourceForm", auth.Admin, "Check an unsaved datasource"),
		func(ctx context.Context, in *struct{ Body DatasourceForm }) (*struct{ Body TestResult }, error) {
			r := s.test(ctx, clientConfig(in.Body))
			s.log.Info("datasource test", "subject", principal(ctx).Subject, "datasource", in.Body.Name, "ok", r.OK)
			return &struct{ Body TestResult }{r}, nil
		})

	huma.Register(s.api, op(http.MethodPost, "/datasources/{id}/test", "testDatasource", auth.Admin, "Check a saved datasource", 404),
		func(ctx context.Context, in *idInput) (*struct{ Body TestResult }, error) {
			id, err := parseID(in.ID)
			if err != nil {
				return nil, err
			}
			ds, err := s.q.GetDatasource(ctx, id)
			if err != nil {
				return nil, notFound(err, "datasource")
			}
			cfg, err := s.polls.ClientConfig(ctx, ds)
			if err != nil {
				s.log.Error("datasource settings", "datasource", ds.Name, "err", err)
				msg := "the datasource's stored settings could not be loaded; see the server log"
				return &struct{ Body TestResult }{TestResult{Error: &msg, Exporters: map[string]int{}}}, nil
			}
			r := s.test(ctx, cfg)
			s.log.Info("datasource test", "subject", principal(ctx).Subject, "datasource", ds.Name, "ok", r.OK)
			return &struct{ Body TestResult }{r}, nil
		})
}
