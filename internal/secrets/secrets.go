// Package secrets encrypts stored credentials with a per-secret data key
// (AES-256-GCM), bound to the record's ID, and wraps the data key with a key
// provider.
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/secrets/keys"
)

// Store seals and opens secrets.
type Store struct{ p keys.Provider }

// New returns a store wrapping data keys with p.
func New(p keys.Provider) *Store { return &Store{p: p} }

// Seal encrypts plaintext for the secret row id.
func (s *Store) Seal(ctx context.Context, id uuid.UUID, plaintext []byte) (db.InsertSecretParams, error) {
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return db.InsertSecretParams{}, err
	}
	gcm, err := newGCM(dek)
	if err != nil {
		return db.InsertSecretParams{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return db.InsertSecretParams{}, err
	}
	wrapped, name, ver, err := s.p.Wrap(ctx, dek, id[:])
	if err != nil {
		return db.InsertSecretParams{}, fmt.Errorf("wrap data key: %w", err)
	}
	return db.InsertSecretParams{
		ID: id, Ciphertext: gcm.Seal(nil, nonce, plaintext, id[:]), Nonce: nonce,
		WrappedKey: wrapped, KeyProvider: s.p.Name(), KeyName: name, KeyVersion: ver,
	}, nil
}

// Open decrypts one secret row.
func (s *Store) Open(ctx context.Context, sec db.Secret) ([]byte, error) {
	if sec.KeyProvider != s.p.Name() {
		return nil, fmt.Errorf("secret %s was sealed with key provider %s, server uses %s", sec.ID, sec.KeyProvider, s.p.Name())
	}
	dek, err := s.p.Unwrap(ctx, sec.WrappedKey, sec.KeyName, sec.KeyVersion, sec.ID[:])
	if err != nil {
		return nil, fmt.Errorf("unwrap data key of secret %s: %w", sec.ID, err)
	}
	gcm, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, sec.Nonce, sec.Ciphertext, sec.ID[:])
	if err != nil {
		return nil, fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	return pt, nil
}

// Rotate rewraps every data key not yet on the provider's current key. It
// logs each secret it cannot rewrap and goes on, and returns how many
// changed and how many failed, which stay on an older key. Ciphertexts are
// untouched.
func (s *Store) Rotate(ctx context.Context, q *db.Queries, log *slog.Logger) (rewrapped, failed int, err error) {
	all, err := q.AllSecrets(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, sec := range all {
		changed, err := s.rewrap(ctx, q, sec)
		switch {
		case err != nil:
			log.Error("rewrap secret", "secret", sec.ID, "err", err)
			failed++
		case changed:
			rewrapped++
		}
	}
	return rewrapped, failed, nil
}

// rewrap moves one secret's data key onto the current key, and says
// whether it was on another.
func (s *Store) rewrap(ctx context.Context, q *db.Queries, sec db.Secret) (bool, error) {
	if sec.KeyProvider != s.p.Name() {
		return false, fmt.Errorf("sealed with key provider %s, server uses %s", sec.KeyProvider, s.p.Name())
	}
	out, name, ver, changed, err := s.p.Rewrap(ctx, sec.WrappedKey, sec.KeyName, sec.KeyVersion, sec.ID[:])
	if err != nil || !changed {
		return false, err
	}
	return true, q.RewrapSecret(ctx, db.RewrapSecretParams{WrappedKey: out, KeyProvider: s.p.Name(), KeyName: name, KeyVersion: ver, ID: sec.ID})
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
