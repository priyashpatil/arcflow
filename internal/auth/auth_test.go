package auth

import "testing"

// A user's access token from the web app names the user, never the web
// app's client; a machine token from another client keeps its client ID.
func TestNameOf(t *testing.T) {
	for _, tc := range []struct {
		claims map[string]any
		want   string
	}{
		{map[string]any{"client_id": "web-app"}, "user-sub"},
		{map[string]any{"client_id": "web-app", "email": "ana@example.com"}, "ana@example.com"},
		{map[string]any{"preferred_username": "ana", "name": ""}, "ana"},
		{map[string]any{"client_id": "backup-job"}, "backup-job"},
		{map[string]any{}, "user-sub"},
	} {
		if got := NameOf(tc.claims, "user-sub", "web-app"); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.claims, got, tc.want)
		}
	}
}

func TestRoleOf(t *testing.T) {
	zitadel := "urn:zitadel:iam:org:project:123:roles"
	claims := map[string]any{
		zitadel:         map[string]any{"arcflow-editor": map[string]any{"org": "x"}},
		"realm_access":  map[string]any{"roles": []any{"offline_access", "arcflow-admin"}},
		"groups":        []any{"/ops/viewers", "/arcflow-viewer"},
		"plain":         "admin",
		"realm_access2": "x",
		"resource_access": map[string]any{
			"arcflow.example.com": map[string]any{"roles": []any{"arcflow-editor"}},
		},
	}
	m := map[string]string{"arcflow-viewer": Viewer, "arcflow-editor": Editor, "arcflow-admin": Admin}
	for _, tc := range []struct{ claim, want string }{
		{zitadel, Editor},             // exact name holding dots and colons, object keys
		{"realm_access.roles", Admin}, // dot path, list
		{"groups", Viewer},            // leading slash stripped
		{"missing", ""},
		{"realm_access.roles.x", ""},
		{"resource_access.arcflow.example.com.roles", Editor}, // a key holding dots on the path
	} {
		if got := RoleOf(claims, tc.claim, m); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.claim, got, tc.want)
		}
	}
	if got := RoleOf(claims, "plain", nil); got != Admin {
		t.Errorf("empty map: got %q", got)
	}
	if got := RoleOf(claims, "plain", m); got != "" {
		t.Errorf("unmapped value with a map: got %q", got)
	}
}
