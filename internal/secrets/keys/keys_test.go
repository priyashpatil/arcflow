package keys

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	o, err := NewOpenBao(bao.URL, "", file, "", "arcflow")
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

	fixed, _ := NewOpenBao(bao.URL, "t1", file, "", "arcflow")
	if _, _, _, err := fixed.Wrap(ctx, []byte("dek"), nil); err == nil {
		t.Error("a token set directly was replaced from the file")
	}
}
