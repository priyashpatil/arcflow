// Package auth verifies bearer JWTs from the configured identity provider
// and maps their role claim to viewer, editor, or admin. ArcFlow owns no
// authentication; see docs/architecture/security.md.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// Roles, lowest first.
const (
	Viewer = "viewer"
	Editor = "editor"
	Admin  = "admin"
)

var rank = map[string]int{Viewer: 1, Editor: 2, Admin: 3}

// Allows reports whether role have may do what role need may.
func Allows(have, need string) bool { return rank[have] >= rank[need] && rank[need] > 0 }

// Config is the OIDC verification setup.
type Config struct {
	Issuer    string
	Audiences []string          // the token's aud must hold one of these
	RoleClaim string            // exact claim name, else a dot path
	RoleMap   map[string]string // claim value -> role; empty: values named like roles map to themselves
	WebClient string            // the web app's client ID, never a user's name
}

// Principal is who a verified token speaks for.
type Principal struct {
	Subject, Name, Role string
	Expiry              time.Time
}

// Verifier checks tokens. It discovers the issuer on first use and retries,
// so the server starts even while the identity provider is still booting.
type Verifier struct {
	cfg Config

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
	lastTry  time.Time
	lastErr  error
}

// New returns a verifier for cfg.
func New(cfg Config) (*Verifier, error) {
	if cfg.Issuer == "" || len(cfg.Audiences) == 0 || cfg.RoleClaim == "" {
		return nil, errors.New("OIDC issuer, audience, and role claim are required")
	}
	for v, r := range cfg.RoleMap {
		if rank[r] == 0 {
			return nil, fmt.Errorf("role map: %q maps to %q, want viewer, editor, or admin", v, r)
		}
	}
	return &Verifier{cfg: cfg}, nil
}

func (v *Verifier) get(ctx context.Context) (*oidc.IDTokenVerifier, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.verifier != nil {
		return v.verifier, nil
	}
	if time.Since(v.lastTry) < 5*time.Second {
		return nil, v.lastErr
	}
	v.lastTry = time.Now()
	// go-oidc keeps this context for later key fetches, so the bound is on
	// the client, not a context deadline.
	client := oidc.ClientContext(context.WithoutCancel(ctx), &http.Client{Timeout: 10 * time.Second})
	p, err := oidc.NewProvider(client, v.cfg.Issuer)
	if err != nil {
		v.lastErr = fmt.Errorf("identity provider unavailable: %w", err)
		return nil, v.lastErr
	}
	v.verifier = p.Verifier(&oidc.Config{SkipClientIDCheck: true})
	return v.verifier, nil
}

// ErrUnavailable wraps failures to reach the identity provider, as opposed
// to bad tokens.
var ErrUnavailable = errors.New("identity provider unavailable")

// ErrNoRole means a valid token whose role claim maps to no role.
var ErrNoRole = errors.New("token carries no mapped role")

// ErrNoToken means no bearer token was sent.
var ErrNoToken = errors.New("missing bearer token")

// Verify checks a raw JWT access token and returns its principal. With
// ErrNoRole it also returns the principal, without a role.
func (v *Verifier) Verify(ctx context.Context, raw string) (*Principal, error) {
	if raw == "" {
		return nil, ErrNoToken
	}
	iv, err := v.get(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	tok, err := iv.Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("invalid token: %w", err)
	}
	if !slices.ContainsFunc(tok.Audience, func(a string) bool { return slices.Contains(v.cfg.Audiences, a) }) {
		return nil, errors.New("invalid token: audience not accepted")
	}
	var claims map[string]any
	if err := tok.Claims(&claims); err != nil {
		return nil, fmt.Errorf("invalid token: %w", err)
	}
	role := RoleOf(claims, v.cfg.RoleClaim, v.cfg.RoleMap)
	if role == "" {
		return &Principal{Subject: tok.Subject, Expiry: tok.Expiry}, ErrNoRole
	}
	return &Principal{Subject: tok.Subject, Name: NameOf(claims, tok.Subject, v.cfg.WebClient), Role: role, Expiry: tok.Expiry}, nil
}

// NameOf picks a display name from a token's claims: a profile claim, else
// the client ID of a machine token, else the subject. A user's access token
// from the web app may carry only the web app's client ID, which names no one.
func NameOf(claims map[string]any, subject, webClient string) string {
	for _, c := range []string{"name", "preferred_username", "email", "client_id"} {
		if s, _ := claims[c].(string); s != "" && !(c == "client_id" && s == webClient) {
			return s
		}
	}
	return subject
}

// RoleOf finds the claim (exact name first, then dot path), reads it as a
// set of strings (list items, object keys, or one string, each without a
// leading "/"), maps each, and returns the highest role.
func RoleOf(claims map[string]any, claim string, roleMap map[string]string) string {
	val, _ := lookup(claims, strings.Split(claim, "."))
	var values []string
	switch x := val.(type) {
	case string:
		values = []string{x}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				values = append(values, s)
			}
		}
	case map[string]any:
		for k := range x {
			values = append(values, k)
		}
	}
	best := ""
	for _, s := range values {
		s = strings.TrimPrefix(s, "/")
		r := roleMap[s]
		if len(roleMap) == 0 && rank[s] > 0 {
			r = s
		}
		if rank[r] > rank[best] {
			best = r
		}
	}
	return best
}

// lookup follows a dot path, trying the longest key at each level first, so
// a key that holds dots, such as Keycloak's resource_access.<client ID> for
// a client ID like app.example.com, is found too.
func lookup(cur any, parts []string) (any, bool) {
	if len(parts) == 0 {
		return cur, true
	}
	m, ok := cur.(map[string]any)
	if !ok {
		return nil, false
	}
	for i := len(parts); i >= 1; i-- {
		if v, ok := m[strings.Join(parts[:i], ".")]; ok {
			if r, ok := lookup(v, parts[i:]); ok {
				return r, true
			}
		}
	}
	return nil, false
}
