package secrets

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/secrets/keys"
)

const (
	oldKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	newKey = "ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
)

func row(p db.InsertSecretParams) db.Secret {
	return db.Secret{ID: p.ID, Ciphertext: p.Ciphertext, Nonce: p.Nonce, WrappedKey: p.WrappedKey,
		KeyProvider: p.KeyProvider, KeyName: p.KeyName, KeyVersion: p.KeyVersion}
}

// Rotation goes on past a secret it cannot rewrap, logs it, and counts it.
func TestRotateGoesPastFailures(t *testing.T) {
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
	old, _ := keys.NewLocal(oldKey, "")
	seal := func(first byte, change func(*db.InsertSecretParams)) uuid.UUID {
		id := uuid.UUID{first}
		p, err := New(old).Seal(ctx, id, []byte("hunter2"))
		if err != nil {
			t.Fatal(err)
		}
		change(&p)
		if err := q.InsertSecret(ctx, p); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Secrets are rewrapped in ID order, so the failures come first.
	corrupt := seal(1, func(p *db.InsertSecretParams) { p.WrappedKey[len(p.WrappedKey)-1] ^= 1 })
	foreign := seal(2, func(p *db.InsertSecretParams) { p.KeyProvider = "openbao" })
	seal(3, func(*db.InsertSecretParams) {})

	var logs bytes.Buffer
	rotated, _ := keys.NewLocal(newKey, oldKey)
	n, failed, err := New(rotated).Rotate(ctx, q, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil || n != 1 || failed != 2 {
		t.Fatalf("rotate = %d rewrapped, %d failed, %v", n, failed, err)
	}
	for _, id := range []uuid.UUID{corrupt, foreign} {
		if !strings.Contains(logs.String(), "secret="+id.String()) {
			t.Errorf("log lacks secret %s:\n%s", id, logs.String())
		}
	}
}

func TestSealOpenBindsRecordAndRotates(t *testing.T) {
	ctx := context.Background()
	old, _ := keys.NewLocal(oldKey, "")
	id := uuid.New()
	p, err := New(old).Seal(ctx, id, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	sec := row(p)
	if pt, err := New(old).Open(ctx, sec); err != nil || string(pt) != "hunter2" {
		t.Fatalf("open: %q %v", pt, err)
	}

	moved := sec
	moved.ID = uuid.New()
	if _, err := New(old).Open(ctx, moved); err == nil {
		t.Error("a ciphertext moved to another record opened")
	}

	rotated, _ := keys.NewLocal(newKey, oldKey)
	if pt, err := New(rotated).Open(ctx, sec); err != nil || string(pt) != "hunter2" {
		t.Fatalf("open with previous key: %q %v", pt, err)
	}
	out, name, ver, changed, err := rotated.Rewrap(ctx, sec.WrappedKey, sec.KeyName, sec.KeyVersion, id[:])
	if err != nil || !changed || name == sec.KeyName {
		t.Fatalf("rewrap: changed=%v name=%s err=%v", changed, name, err)
	}
	sec.WrappedKey, sec.KeyName, sec.KeyVersion = out, name, ver
	onlyNew, _ := keys.NewLocal(newKey, "")
	if pt, err := New(onlyNew).Open(ctx, sec); err != nil || string(pt) != "hunter2" {
		t.Fatalf("open after rotation: %q %v", pt, err)
	}
}
