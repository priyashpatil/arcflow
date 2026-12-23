package keys

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// An expired token in the file is replaced, as OpenBao Agent does; the next
// call that OpenBao refuses picks up the new one without a restart.
func TestOpenBaoRereadsTokenFileWhenRefused(t *testing.T) {
	var valid atomic.Value
	valid.Store("t1")
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != valid.Load() {
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
			return
		}
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"ciphertext": "vault:v1:" + in["plaintext"]}})
	}))
	defer bao.Close()

	file := filepath.Join(t.TempDir(), "token")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("t1")
	o, err := NewOpenBao(bao.URL, Auth{TokenFile: file}, "", "arcflow")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err != nil {
		t.Fatalf("first token: %v", err)
	}

	valid.Store("t2")
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err == nil {
		t.Fatal("an expired token with nothing new in the file worked")
	}
	write("t2")
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err != nil {
		t.Fatalf("after the file changed: %v", err)
	}

	fixed, _ := NewOpenBao(bao.URL, Auth{Token: "t1", TokenFile: file}, "", "arcflow")
	if _, _, _, err := fixed.Wrap(ctx, []byte("dek"), nil); err == nil {
		t.Error("a token set directly was replaced from the file")
	}
}

// An AppRole login gives the token; when OpenBao refuses it, such as after
// it expired, the provider logs in again with the secret ID file's value.
// AppRole is enabled at apps here, not at its default path.
func TestOpenBaoLogsInAgainWithAppRole(t *testing.T) {
	var issued, logins atomic.Int32
	var loginPath atomic.Value
	valid := func() string { return fmt.Sprintf("t%d", issued.Load()) }
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if strings.HasSuffix(r.URL.Path, "/login") {
			loginPath.Store(r.URL.Path)
			if r.URL.Path != "/v1/auth/apps/login" {
				http.Error(w, `{"errors":["no handler for route"]}`, http.StatusNotFound)
				return
			}
			if in["role_id"] != "role" || in["secret_id"] != "sid" {
				http.Error(w, `{"errors":["invalid role or secret ID"]}`, http.StatusBadRequest)
				return
			}
			logins.Add(1)
			issued.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]string{"client_token": valid()}})
			return
		}
		if r.Header.Get("X-Vault-Token") != valid() {
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"ciphertext": "vault:v1:" + in["plaintext"]}})
	}))
	defer bao.Close()

	sid := filepath.Join(t.TempDir(), "secret-id")
	if err := os.WriteFile(sid, []byte("sid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := NewOpenBao(bao.URL, Auth{RoleID: "role", SecretIDFile: sid, AppRoleMount: "apps"}, "", "arcflow")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err != nil {
		t.Fatalf("first token: %v", err)
	}
	issued.Add(1) // the token expires
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err != nil || logins.Load() != 2 {
		t.Fatalf("after expiry: %v, %d logins", err, logins.Load())
	}
	if _, err := NewOpenBao(bao.URL, Auth{RoleID: "other", SecretIDFile: sid, AppRoleMount: "apps"}, "", "arcflow"); err == nil {
		t.Error("a refused login gave a provider")
	}
	if _, err := NewOpenBao(bao.URL, Auth{RoleID: "role", SecretIDFile: sid}, "", "arcflow"); err == nil || loginPath.Load() != "/v1/auth/approle/login" {
		t.Errorf("default mount: %v, logged in at %v", err, loginPath.Load())
	}
}
