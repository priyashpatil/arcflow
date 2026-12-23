package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/db"
)

// ClientConfig is what the web app needs before sign-in. Nothing secret.
type ClientConfig struct {
	OIDC     OIDCConfig `json:"oidc"`
	IconBase string     `json:"icon_base"`
	Version  string     `json:"version"`
	TimeZone *string    `json:"time_zone" doc:"IANA time zone the web app shows times in; null for each viewer's own"`
}

// OIDCConfig is the public sign-in setup.
type OIDCConfig struct {
	Issuer   string   `json:"issuer"`
	ClientID string   `json:"client_id"`
	Scopes   []string `json:"scopes"`
}

// WhoAmI is the caller as the token names it.
type WhoAmI struct {
	Subject string    `json:"subject"`
	Name    *string   `json:"name" doc:"From a profile claim; null when the token has none"`
	Role    string    `json:"role" enum:"viewer,editor,admin"`
	Expiry  time.Time `json:"expires_at"`
}

// AuditEvent is one recorded change.
type AuditEvent struct {
	ID         uuid.UUID      `json:"id"`
	At         time.Time      `json:"at"`
	ActorType  string         `json:"actor_type" enum:"subject,system"`
	ActorID    *string        `json:"actor_id"`
	ActorName  string         `json:"actor_name"`
	Action     string         `json:"action"`
	TargetType *string        `json:"target_type"`
	TargetID   *string        `json:"target_id"`
	Details    map[string]any `json:"details"`
	IP         *string        `json:"ip"`
}

type auditInput struct {
	PageQuery
	ActorID    string `query:"actor_id" maxLength:"255"`
	Action     string `query:"action" maxLength:"100"`
	TargetType string `query:"target_type" maxLength:"100"`
	TargetID   string `query:"target_id" maxLength:"255"`
}

// Health is a probe's answer.
type Health struct {
	Status string `json:"status" enum:"ok,starting"`
}

func (s *Server) registerOther() {
	cfg := op(http.MethodGet, "/config", "getConfig", public, "Sign-in and display settings for the web app")
	huma.Register(s.api, cfg, func(ctx context.Context, _ *struct{}) (*struct{ Body ClientConfig }, error) {
		c := ClientConfig{
			OIDC:     OIDCConfig{Issuer: s.cfg.OIDCIssuer, ClientID: s.cfg.OIDCClientID, Scopes: s.cfg.OIDCScopes},
			IconBase: s.cfg.IconBase, Version: s.cfg.Version,
		}
		if s.cfg.TimeZone != "" {
			c.TimeZone = &s.cfg.TimeZone
		}
		return &struct{ Body ClientConfig }{c}, nil
	})

	huma.Register(s.api, op(http.MethodGet, "/whoami", "whoAmI", auth.Viewer, "The caller"),
		func(ctx context.Context, _ *struct{}) (*struct{ Body WhoAmI }, error) {
			p := principal(ctx)
			w := WhoAmI{Subject: p.Subject, Role: p.Role, Expiry: p.Expiry}
			if p.Name != p.Subject {
				w.Name = &p.Name
			}
			return &struct{ Body WhoAmI }{w}, nil
		})

	huma.Register(s.api, op(http.MethodGet, "/audit", "listAuditEvents", auth.Admin, "The audit log, newest first", 400),
		func(ctx context.Context, in *auditInput) (*struct{ Body Page[AuditEvent] }, error) {
			c := struct {
				At time.Time `json:"t"`
				ID uuid.UUID `json:"i"`
			}{At: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), ID: uuid.Max}
			if err := decodeCursor(in.Cursor, &c); err != nil {
				return nil, err
			}
			lim := in.limit()
			rows, err := s.q.ListAuditEvents(ctx, db.ListAuditEventsParams{BeforeAt: c.At, BeforeID: c.ID, ActorID: in.ActorID,
				Action: in.Action, TargetType: in.TargetType, TargetID: in.TargetID, Lim: lim + 1})
			if err != nil {
				return nil, internal(err)
			}
			out := &struct{ Body Page[AuditEvent] }{Body: Page[AuditEvent]{Items: []AuditEvent{}}}
			if len(rows) > int(lim) {
				rows = rows[:lim]
				c.At, c.ID = rows[len(rows)-1].At, rows[len(rows)-1].ID
				out.Body.NextCursor = encodeCursor(c)
			}
			for _, r := range rows {
				ev := AuditEvent{ID: r.ID, At: r.At, ActorType: r.ActorType, ActorID: r.ActorID, ActorName: r.ActorName,
					Action: r.Action, TargetType: r.TargetType, TargetID: r.TargetID, Details: map[string]any{}}
				if r.Ip != nil {
					ip := r.Ip.String()
					ev.IP = &ip
				}
				_ = json.Unmarshal(r.Details, &ev.Details)
				out.Body.Items = append(out.Body.Items, ev)
			}
			return out, nil
		})

	health := func(path, id, summary string, ready func(context.Context) bool) {
		huma.Register(s.api, huma.Operation{OperationID: id, Method: http.MethodGet, Path: path, Summary: summary, Errors: []int{503},
			Metadata: map[string]any{"role": public}},
			func(ctx context.Context, _ *struct{}) (*struct{ Body Health }, error) {
				if !ready(ctx) {
					return nil, huma.Error503ServiceUnavailable("starting")
				}
				return &struct{ Body Health }{Health{Status: "ok"}}, nil
			})
	}
	health("/healthz", "healthz", "Liveness", func(context.Context) bool { return true })
	health("/readyz", "readyz", "Readiness: database reachable and topology loaded", func(ctx context.Context) bool {
		return s.pool.Ping(ctx) == nil && s.polls.Ready()
	})
}
