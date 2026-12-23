// Package api serves the REST API, v1alpha1, on huma. huma generates the
// OpenAPI document from these handlers' types; see docs/spec/api.md.
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/poll"
	"github.com/priyashpatil/arcflow/internal/secrets"
	"github.com/priyashpatil/arcflow/internal/view"
)

// Prefix is the versioned API path.
const Prefix = "/api/v1alpha1"

// Config is what the API needs beyond its dependencies.
type Config struct {
	Version          string
	OIDCIssuer       string
	OIDCClientID     string
	OIDCScopes       []string
	IconBase         string
	IconOrigins      []string // where an icon override may point: origins, or "https:" for any
	DefaultDirection string
	TrustedProxies   []netip.Prefix // whose X-Forwarded-For names the client
}

// Server holds the API's dependencies.
type Server struct {
	pool    *pgxpool.Pool
	q       *db.Queries
	polls   *poll.Manager
	secrets *secrets.Store
	auth    *auth.Verifier
	cfg     Config
	log     *slog.Logger
	api     huma.API
	// queries holds a slot per running replay or sparkline, which query the
	// metrics databases on a request's behalf.
	queries chan struct{}
}

// maxQueries is how many replays and sparklines run at once.
const maxQueries = 4

// querySlot takes a query slot, or answers 429 when all are taken.
func (s *Server) querySlot() (release func(), err error) {
	select {
	case s.queries <- struct{}{}:
		return func() { <-s.queries }, nil
	default:
		return nil, huma.Error429TooManyRequests("too many past views loading; try again shortly")
	}
}

// New registers every route on mux and returns the handler to serve, which
// also guards the OpenAPI document.
func New(mux *http.ServeMux, pool *pgxpool.Pool, polls *poll.Manager, sec *secrets.Store, v *auth.Verifier, cfg Config, log *slog.Logger) http.Handler {
	s := newServer(mux, pool, polls, sec, v, cfg, log)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/openapi") {
			if _, err := s.verify(r.Context(), r.Header.Get("Authorization"), auth.Viewer); err != nil {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(err.GetStatus())
				_ = json.NewEncoder(w).Encode(err)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func newServer(mux *http.ServeMux, pool *pgxpool.Pool, polls *poll.Manager, sec *secrets.Store, v *auth.Verifier, cfg Config, log *slog.Logger) *Server {
	huma.NewError = newError
	hc := huma.DefaultConfig("ArcFlow API", cfg.Version)
	hc.OpenAPIPath = "/api/openapi"
	hc.DocsPath = ""
	hc.SchemasPath = ""
	hc.CreateHooks = nil // no $schema links in responses
	hc.Formats = map[string]huma.Format{
		"application/json": huma.DefaultJSONFormat,
		"json":             huma.DefaultJSONFormat,
		"text/plain":       textFormat,
	}
	hc.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearer": {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	s := &Server{pool: pool, q: db.New(pool), polls: polls, secrets: sec, auth: v, cfg: cfg, log: log,
		queries: make(chan struct{}, maxQueries)}
	s.api = humago.New(mux, hc)
	s.api.UseMiddleware(s.authenticate)

	s.registerTopology()
	s.registerNodes()
	s.registerDatasources()
	s.registerOther()
	return s
}

// OpenAPI returns the OpenAPI document as JSON, built without serving.
func OpenAPI(version string) []byte {
	s := newServer(http.NewServeMux(), nil, nil, nil, nil, Config{Version: version}, nil)
	b, _ := json.MarshalIndent(s.api.OpenAPI(), "", "  ")
	return append(b, '\n')
}

// textFormat renders a topology as its outline; anything else as JSON.
var textFormat = huma.Format{
	Marshal: func(w io.Writer, v any) error {
		if t, ok := v.(*view.Topology); ok {
			_, err := io.WriteString(w, t.Text())
			return err
		}
		return json.NewEncoder(w).Encode(v)
	},
	Unmarshal: func(data []byte, v any) error { return errors.New("text bodies are not accepted") },
}

// problemTypes gives each status a stable problem type.
var problemTypes = map[int]string{
	400: "bad-request", 401: "unauthorized", 403: "forbidden", 404: "not-found", 405: "method-not-allowed",
	406: "not-acceptable", 409: "conflict", 413: "too-large", 415: "unsupported-media-type",
	422: "validation", 500: "internal", 502: "datasource", 503: "unavailable", 504: "timeout",
}

func newError(status int, msg string, errs ...error) huma.StatusError {
	details := make([]*huma.ErrorDetail, 0, len(errs))
	for _, e := range errs {
		if d, ok := e.(huma.ErrorDetailer); ok {
			details = append(details, d.ErrorDetail())
		} else if e != nil {
			details = append(details, &huma.ErrorDetail{Message: e.Error()})
		}
	}
	t := problemTypes[status]
	if t == "" {
		t = "error"
	}
	return &huma.ErrorModel{Type: "urn:arcflow:problem:" + t, Title: http.StatusText(status), Status: status, Detail: msg, Errors: details}
}

type principalKey struct{}

func principal(ctx context.Context) *auth.Principal {
	p, _ := ctx.Value(principalKey{}).(*auth.Principal)
	return p
}

func (s *Server) verify(ctx context.Context, header, need string) (*auth.Principal, huma.StatusError) {
	raw, _ := strings.CutPrefix(header, "Bearer ")
	p, err := s.auth.Verify(ctx, strings.TrimSpace(raw))
	if errors.Is(err, auth.ErrUnavailable) {
		return nil, huma.Error503ServiceUnavailable(err.Error())
	}
	if errors.Is(err, auth.ErrNoRole) {
		return nil, huma.Error403Forbidden("your account has no ArcFlow role")
	}
	if err != nil {
		return nil, huma.Error401Unauthorized(err.Error())
	}
	if !auth.Allows(p.Role, need) {
		return nil, huma.Error403Forbidden("this needs the " + need + " role")
	}
	return p, nil
}

// authenticate enforces each operation's role, from its metadata.
func (s *Server) authenticate(ctx huma.Context, next func(huma.Context)) {
	need, _ := ctx.Operation().Metadata["role"].(string)
	if need == "" {
		next(ctx)
		return
	}
	p, err := s.verify(ctx.Context(), ctx.Header("Authorization"), need)
	if err != nil {
		if err.GetStatus() == http.StatusUnauthorized {
			ctx.SetHeader("WWW-Authenticate", `Bearer realm="arcflow"`)
		}
		_ = huma.WriteErr(s.api, ctx, err.GetStatus(), err.Error())
		return
	}
	ctx = huma.WithValue(ctx, principalKey{}, p)
	ctx = huma.WithValue(ctx, remoteKey{}, s.remoteIP(ctx.RemoteAddr(), ctx.Header("X-Forwarded-For")))
	next(ctx)
}

type remoteKey struct{}

// remoteIP is the client's address: the peer's, or, when the peer is a
// trusted proxy, the rightmost X-Forwarded-For hop that is not one.
func (s *Server) remoteIP(remoteAddr, forwarded string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return ""
	}
	trusted := func(v string) bool {
		a, err := netip.ParseAddr(strings.TrimSpace(v))
		return err == nil && slices.ContainsFunc(s.cfg.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
	}
	if !trusted(host) || forwarded == "" {
		return host
	}
	hops := strings.Split(forwarded, ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if !trusted(hop) {
			if _, err := netip.ParseAddr(hop); err != nil {
				return host
			}
			return hop
		}
	}
	return host
}

// op builds an operation under the versioned prefix that needs role.
func op(method, path, id, role, summary string, errs ...int) huma.Operation {
	o := huma.Operation{
		OperationID: id, Method: method, Path: Prefix + path, Summary: summary,
		Metadata: map[string]any{"role": role}, Errors: errs,
	}
	if role != "" {
		o.Security = []map[string][]string{{"bearer": {}}}
		o.Errors = append(o.Errors, http.StatusUnauthorized, http.StatusForbidden)
	}
	return o
}

// Page limits.
const (
	defaultLimit = 100
	maxLimit     = 500
)

// PageQuery is the keyset pagination input every list takes.
type PageQuery struct {
	Cursor string `query:"cursor" doc:"next_cursor from the previous page"`
	Limit  int    `query:"limit" minimum:"1" maximum:"500" default:"100"`
}

func (p PageQuery) limit() int32 {
	if p.Limit <= 0 {
		return defaultLimit
	}
	return int32(min(p.Limit, maxLimit))
}

// Page is one page of a list.
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

func encodeCursor(v any) *string {
	b, _ := json.Marshal(v)
	s := base64.RawURLEncoding.EncodeToString(b)
	return &s
}

func decodeCursor(s string, v any) error {
	if s == "" {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return huma.Error400BadRequest("invalid cursor")
	}
	return nil
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, huma.Error404NotFound("no such resource")
	}
	return id, nil
}

// audit records one change by the request's principal.
func (s *Server) audit(ctx context.Context, q *db.Queries, action, targetType, targetID string, details any) error {
	p := principal(ctx)
	id, _ := uuid.NewV7()
	d, _ := json.Marshal(details)
	ev := db.InsertAuditEventParams{ID: id, ActorType: "subject", ActorID: &p.Subject, ActorName: p.Name,
		Action: action, TargetType: &targetType, TargetID: &targetID, Details: d}
	remote, _ := ctx.Value(remoteKey{}).(string)
	if ip, err := netip.ParseAddr(remote); err == nil {
		ev.Ip = &ip
	}
	return q.InsertAuditEvent(ctx, ev)
}

// internal logs an unexpected error and answers without its detail.
func internal(err error) error {
	slog.Error("internal error", "err", err)
	return huma.Error500InternalServerError("internal error")
}
