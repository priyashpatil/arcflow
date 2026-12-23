package auth

import "testing"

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
