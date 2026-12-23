package secrets

import (
	"context"
	"testing"

	"github.com/google/uuid"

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
