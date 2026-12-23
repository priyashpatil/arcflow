package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/secrets"
	"github.com/priyashpatil/arcflow/internal/secrets/keys"
)

func TestIconOrigins(t *testing.T) {
	got, err := origins("https://cdn.jsdelivr.net/gh/x/svg", []string{"https://Icons.example.com/", "https:"})
	if want := []string{"https://cdn.jsdelivr.net", "https://icons.example.com", "https:"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("origins = %v, %v; want %v", got, err, want)
	}
	if got, _ := origins("/icons", nil); len(got) != 0 {
		t.Errorf("a same-server icon base added %v", got)
	}
	for _, bad := range []string{"https://icons.example.com/svg", "https://*.example.com"} {
		if _, err := origins("", []string{bad}); err == nil {
			t.Errorf("origin %q was accepted", bad)
		}
	}
}

// ARCFLOW_ICON_CDN unset is the pinned default; set but empty is off, and
// then the page may load no remote images.
func TestIconCDN(t *testing.T) {
	t.Setenv("ARCFLOW_ICON_CDN", "") // restores the caller's value afterwards
	os.Unsetenv("ARCFLOW_ICON_CDN")
	if got := iconCDN(); !strings.HasPrefix(got, "https://cdn.jsdelivr.net/gh/homarr-labs/dashboard-icons@") {
		t.Errorf("default %q is not pinned", got)
	}
	t.Setenv("ARCFLOW_ICON_CDN", "")
	if got := iconCDN(); got != "" {
		t.Errorf("empty gave %q", got)
	}
	if got, _ := origins(iconCDN(), nil); len(got) != 0 {
		t.Errorf("icons off still allows %v", got)
	}
}

// Rewrapping onto a new key is audited with its count.
func TestRewrapIsAudited(t *testing.T) {
	url := os.Getenv("ARCFLOW_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ARCFLOW_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	q := db.New(pool)
	const oldKey, newKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", "ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
	old, _ := keys.NewLocal(oldKey, "")
	p, err := secrets.New(old).Seal(ctx, uuid.New(), []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.InsertSecret(ctx, p); err != nil {
		t.Fatal(err)
	}
	rotated, _ := keys.NewLocal(newKey, oldKey)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 2 { // the second run has nothing to rewrap and records nothing
		if err := rewrap(ctx, q, secrets.New(rotated), log); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := q.ListAuditEvents(ctx, db.ListAuditEventsParams{BeforeAt: time.Now().Add(time.Hour), BeforeID: uuid.Max, Lim: 10})
	if err != nil || len(evs) != 1 || evs[0].Action != "secrets.rewrap" || evs[0].ActorType != "system" ||
		!strings.Contains(string(evs[0].Details), `"count": 1`) {
		t.Fatalf("audit events %+v, %v", evs, err)
	}
}

func TestTrustedProxies(t *testing.T) {
	got, err := prefixes([]string{"10.0.0.5", "172.16.0.0/12", "fd00::1"})
	if err != nil || len(got) != 3 || got[0].String() != "10.0.0.5/32" || got[2].String() != "fd00::1/128" {
		t.Errorf("prefixes = %v, %v", got, err)
	}
	if _, err := prefixes([]string{"proxy.internal"}); err == nil {
		t.Error("a host name was accepted")
	}
}
