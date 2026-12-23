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
	"sync"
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
	o.minRenew = 0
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
	o.minRenew = 0
	ctx := context.Background()
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err != nil {
		t.Fatalf("first token: %v", err)
	}
	issued.Add(1) // the token expires
	if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err != nil || logins.Load() != 2 {
		t.Fatalf("after expiry: %v, %d logins", err, logins.Load())
	}
	other, _ := NewOpenBao(bao.URL, Auth{RoleID: "other", SecretIDFile: sid, AppRoleMount: "apps"}, "", "arcflow")
	if _, _, _, err := other.Wrap(ctx, []byte("dek"), nil); err == nil {
		t.Error("a refused login wrapped")
	}
	def, _ := NewOpenBao(bao.URL, Auth{RoleID: "role", SecretIDFile: sid}, "", "arcflow")
	if _, _, _, err := def.Wrap(ctx, []byte("dek"), nil); err == nil || loginPath.Load() != "/v1/auth/approle/login" {
		t.Errorf("default mount: %v, logged in at %v", err, loginPath.Load())
	}
}

// Callers refused at once share one login, and a token refused right after
// its login, as a policy denial is, does not log in again.
func TestOpenBaoLogsInOnceForManyRefusals(t *testing.T) {
	var logins atomic.Int32
	var allowed atomic.Bool
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") {
			n := logins.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]string{"client_token": fmt.Sprintf("t%d", n)}})
			return
		}
		if !allowed.Load() || r.Header.Get("X-Vault-Token") != fmt.Sprintf("t%d", logins.Load()) {
			http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"ciphertext": "vault:v1:x"}})
	}))
	defer bao.Close()
	sid := filepath.Join(t.TempDir(), "secret-id")
	if err := os.WriteFile(sid, []byte("sid"), 0o600); err != nil {
		t.Fatal(err)
	}
	o, _ := NewOpenBao(bao.URL, Auth{RoleID: "role", SecretIDFile: sid}, "", "arcflow")
	ctx := context.Background()

	// The policy denies: the first call logs in, the rest keep that token.
	for range 5 {
		if _, _, _, err := o.Wrap(ctx, []byte("dek"), nil); err == nil {
			t.Fatal("a denied call wrapped")
		}
	}
	if n := logins.Load(); n != 1 {
		t.Fatalf("logins after denials: %d, want 1", n)
	}

	// The token expires; ten callers refused together log in once.
	allowed.Store(true)
	o.minRenew = 0
	logins.Add(1) // the server now wants t2, which a login issues as t3
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { _, _, _, _ = o.Wrap(ctx, []byte("dek"), nil) })
	}
	wg.Wait()
	if n := logins.Load(); n != 3 {
		t.Errorf("logins after expiry: %d, want 3", n)
	}
}
