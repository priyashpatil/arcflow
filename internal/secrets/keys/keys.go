// Package keys wraps and unwraps the per-secret data keys: with a local
// master key, or with OpenBao's Transit engine. See
// docs/architecture/security.md.
package keys

import (
	"bytes"
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Provider wraps data keys under a key it holds. ad binds a wrapped key to
// its record where the provider supports it.
type Provider interface {
	Name() string // stored as secrets.key_provider
	Wrap(ctx context.Context, dek, ad []byte) (wrapped []byte, keyName string, version int32, err error)
	Unwrap(ctx context.Context, wrapped []byte, keyName string, version int32, ad []byte) ([]byte, error)
	// Rewrap moves a wrapped key onto the current key; changed is false when
	// it is already there.
	Rewrap(ctx context.Context, wrapped []byte, keyName string, version int32, ad []byte) (out []byte, name string, ver int32, changed bool, err error)
}

// Local wraps with a 32-byte master key. A previous key, when set, still
// unwraps, so rotating is: set the new key, keep the old one as previous
// until the server has rewrapped on start.
type Local struct {
	cur, prev []byte
}

// NewLocal takes the current and optional previous master keys, each 32
// bytes, base64 or hex encoded.
func NewLocal(current, previous string) (*Local, error) {
	cur, err := decodeKey(current)
	if err != nil {
		return nil, fmt.Errorf("secrets key: %w", err)
	}
	l := &Local{cur: cur}
	if previous != "" {
		if l.prev, err = decodeKey(previous); err != nil {
			return nil, fmt.Errorf("previous secrets key: %w", err)
		}
	}
	return l, nil
}

func decodeKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, dec := range []func(string) ([]byte, error){hex.DecodeString, base64.StdEncoding.DecodeString, base64.RawURLEncoding.DecodeString} {
		if b, err := dec(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("want 32 bytes, hex or base64 encoded (openssl rand -base64 32)")
}

// fingerprint names a local key without revealing it.
func fingerprint(k []byte) string {
	h := sha256.Sum256(k)
	return "local-" + hex.EncodeToString(h[:6])
}

// Unconfigured stands in when no key is set, so the server starts with only
// its database and OIDC settings; storing a credential then fails with a
// clear message.
type Unconfigured struct{}

var errNoKey = errors.New("no secrets key configured; set ARCFLOW_SECRETS_KEY or ARCFLOW_SECRETS_KEY_FILE")

func (Unconfigured) Name() string { return "local" }

func (Unconfigured) Wrap(context.Context, []byte, []byte) ([]byte, string, int32, error) {
	return nil, "", 0, errNoKey
}

func (Unconfigured) Unwrap(context.Context, []byte, string, int32, []byte) ([]byte, error) {
	return nil, errNoKey
}

func (Unconfigured) Rewrap(context.Context, []byte, string, int32, []byte) ([]byte, string, int32, bool, error) {
	return nil, "", 0, false, errNoKey
}

func (l *Local) Name() string { return "local" }

func (l *Local) Wrap(_ context.Context, dek, ad []byte) ([]byte, string, int32, error) {
	out, err := seal(l.cur, dek, ad)
	return out, fingerprint(l.cur), 1, err
}

func (l *Local) Unwrap(_ context.Context, wrapped []byte, keyName string, _ int32, ad []byte) ([]byte, error) {
	for _, k := range [][]byte{l.cur, l.prev} {
		if k != nil && fingerprint(k) == keyName {
			return open(k, wrapped, ad)
		}
	}
	return nil, fmt.Errorf("no local key %s is configured", keyName)
}

func (l *Local) Rewrap(ctx context.Context, wrapped []byte, keyName string, version int32, ad []byte) ([]byte, string, int32, bool, error) {
	if keyName == fingerprint(l.cur) {
		return wrapped, keyName, version, false, nil
	}
	dek, err := l.Unwrap(ctx, wrapped, keyName, version, ad)
	if err != nil {
		return nil, "", 0, false, err
	}
	out, name, ver, err := l.Wrap(ctx, dek, ad)
	return out, name, ver, err == nil, err
}

// seal encrypts with AES-256-GCM and returns nonce || ciphertext.
func seal(key, plaintext, ad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, ad), nil
}

func open(key, sealed, ad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize() {
		return nil, errors.New("wrapped key too short")
	}
	return gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], ad)
}

// OpenBao wraps with a Transit key; the key never leaves OpenBao, and
// rotating it there is picked up by Rewrap.
type OpenBao struct {
	Addr, Mount, Key string
	HTTP             *http.Client

	refresh func(context.Context) (string, error) // a new token once OpenBao refuses one; nil for a fixed token
	mu      sync.Mutex
	token   string

	renewMu  sync.Mutex // one refresh at a time
	renewed  time.Time  // when the last refresh started
	minRenew time.Duration
}

// Auth is how the provider gets its token, in this order: Token as given;
// TokenFile, reread when OpenBao refuses the token, so an agent can replace
// it; or an AppRole login with RoleID and the secret ID read from
// SecretIDFile, repeated when OpenBao refuses the token. AppRoleMount is
// where the AppRole auth method is enabled, "approle" when empty.
type Auth struct {
	Token, TokenFile     string
	RoleID, SecretIDFile string
	AppRoleMount         string
}

// NewOpenBao returns a Transit provider; mount defaults to "transit".
func NewOpenBao(addr string, auth Auth, mount, key string) (*OpenBao, error) {
	o := &OpenBao{Addr: strings.TrimRight(addr, "/"), Mount: mount, Key: key, token: auth.Token,
		HTTP: &http.Client{Timeout: 10 * time.Second}, minRenew: 10 * time.Second}
	if addr == "" || key == "" {
		return nil, errors.New("openbao needs an address and a transit key name")
	}
	switch {
	case auth.Token != "":
	case auth.TokenFile != "":
		o.refresh = func(context.Context) (string, error) { return readTrimmed(auth.TokenFile) }
	case auth.RoleID != "" && auth.SecretIDFile != "":
		mount := cmp.Or(strings.Trim(auth.AppRoleMount, "/"), "approle")
		o.refresh = func(ctx context.Context) (string, error) {
			return o.login(ctx, mount, auth.RoleID, auth.SecretIDFile)
		}
	default:
		return nil, errors.New("openbao needs a token, a token file, or an AppRole role ID and secret ID")
	}
	// The first token is fetched on first use, so the server starts while
	// OpenBao does.
	if o.Mount == "" {
		o.Mount = "transit"
	}
	return o, nil
}

func readTrimmed(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read openbao credential: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// login gets a token from the AppRole auth method enabled at mount. The
// secret ID is read on each login, so a rotated one is picked up.
func (o *OpenBao) login(ctx context.Context, mount, roleID, secretIDFile string) (string, error) {
	secretID, err := readTrimmed(secretIDFile)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]string{"role_id": roleID, "secret_id": secretID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.Addr+"/v1/auth/"+mount+"/login", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("openbao approle login: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out.Auth.ClientToken == "" {
		return "", fmt.Errorf("openbao approle login: %s", resp.Status)
	}
	return out.Auth.ClientToken, nil
}

func (o *OpenBao) currentToken() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.token
}

func (o *OpenBao) Name() string { return "openbao" }

func (o *OpenBao) Wrap(ctx context.Context, dek, _ []byte) ([]byte, string, int32, error) {
	var out struct{ Ciphertext string }
	if err := o.call(ctx, "encrypt", map[string]string{"plaintext": base64.StdEncoding.EncodeToString(dek)}, &out); err != nil {
		return nil, "", 0, err
	}
	return []byte(out.Ciphertext), o.Key, version(out.Ciphertext), nil
}

func (o *OpenBao) Unwrap(ctx context.Context, wrapped []byte, keyName string, _ int32, _ []byte) ([]byte, error) {
	if keyName != o.Key {
		return nil, fmt.Errorf("secret is wrapped by transit key %s, configured key is %s", keyName, o.Key)
	}
	var out struct{ Plaintext string }
	if err := o.call(ctx, "decrypt", map[string]string{"ciphertext": string(wrapped)}, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.Plaintext)
}

func (o *OpenBao) Rewrap(ctx context.Context, wrapped []byte, keyName string, ver int32, _ []byte) ([]byte, string, int32, bool, error) {
	if keyName != o.Key {
		return nil, "", 0, false, fmt.Errorf("secret is wrapped by transit key %s, configured key is %s", keyName, o.Key)
	}
	var out struct{ Ciphertext string }
	if err := o.call(ctx, "rewrap", map[string]string{"ciphertext": string(wrapped)}, &out); err != nil {
		return nil, "", 0, false, err
	}
	nv := version(out.Ciphertext)
	return []byte(out.Ciphertext), o.Key, nv, nv != ver, nil
}

// call runs a Transit operation. When OpenBao refuses the token and a new
// one can be had, from the token file or an AppRole login, it retries once
// with that.
func (o *OpenBao) call(ctx context.Context, op string, body map[string]string, data any) error {
	used := o.currentToken()
	if used == "" && o.refresh != nil {
		t, err := o.renew(ctx, used)
		if err != nil {
			return err
		}
		used = t
	}
	status, raw, err := o.post(ctx, op, body, used)
	if status == http.StatusForbidden && o.refresh != nil {
		t, rerr := o.renew(ctx, used)
		if rerr != nil {
			return rerr
		}
		if t != used {
			status, raw, err = o.post(ctx, op, body, t)
		}
	}
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		slog.Warn("openbao refused", "op", op, "status", status, "body", fmt.Sprintf("%.200s", raw))
		return fmt.Errorf("openbao %s: %d %s", op, status, http.StatusText(status))
	}
	var env struct{ Data json.RawMessage }
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("openbao %s: %w", op, err)
	}
	return json.Unmarshal(env.Data, data)
}

// renew replaces the token OpenBao refused, one refresh at a time: a caller
// that waited finds it already replaced, and a refusal soon after a refresh,
// such as a policy denial, keeps the token rather than logging in again.
func (o *OpenBao) renew(ctx context.Context, used string) (string, error) {
	o.renewMu.Lock()
	defer o.renewMu.Unlock()
	if cur := o.currentToken(); cur != used {
		return cur, nil
	}
	if !o.renewed.IsZero() && time.Since(o.renewed) < o.minRenew {
		return used, nil
	}
	o.renewed = time.Now()
	t, err := o.refresh(ctx)
	if err != nil {
		return "", err
	}
	o.mu.Lock()
	o.token = t
	o.mu.Unlock()
	return t, nil
}

func (o *OpenBao) post(ctx context.Context, op string, body map[string]string, token string) (int, []byte, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.Addr+"/v1/"+o.Mount+"/"+op+"/"+o.Key, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("openbao %s: %w", op, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}

// version reads N from a Transit ciphertext "vault:vN:...".
func version(ct string) int32 {
	parts := strings.SplitN(ct, ":", 3)
	if len(parts) < 3 {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(parts[1], "v"))
	return int32(n)
}
