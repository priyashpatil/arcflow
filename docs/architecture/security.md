# Security

ArcFlow owns no authentication. The user's identity provider signs in people
and machines and issues JWT access tokens; ArcFlow verifies them, maps them to
a role, and encrypts the credentials it keeps for datasources.

```diagram
 browser (SPA)                         script / agent
   │ OIDC code + PKCE                    │ client_credentials
   ▼                                     ▼
╭──────────────────────────────────────────────────╮
│ identity provider (Zitadel, Authentik, Keycloak):│
│ users, passwords, MFA, service accounts          │
╰──────────────────────┬───────────────────────────╯
                       │ JWKS
   │ Bearer JWT        ▼                 │ Bearer JWT
   ▼                                     ▼
╭──────────────────────────────────────────────────╮
│ token verifier: signature, issuer, audience,     │
│ expiry ▶ subject, name, role                     │
╰──────────────────────┬───────────────────────────╯
                       ▼
╭────────────────╮  wrap/unwrap DEK   ╭────────────────────╮
│ secret store   │◀──────────────────▶│ key provider       │
│ AES-256-GCM    │                    │ local key, OpenBao │
╰───────┬────────╯                    ╰────────────────────╯
        │ ciphertext + wrapped DEK
        ▼
   PostgreSQL
```

## Parts

- **Token verifier** (`internal/auth`): verifies bearer JWTs against the
  configured issuer's JWKS with `coreos/go-oidc` (signature, issuer, expiry;
  its client ID check skipped), then checks `aud` against the configured
  audiences itself, and maps the role claim to viewer, editor, or admin.
- **Role claim mapping** (`internal/auth`): config names the claim, by exact
  name first (Zitadel's names hold dots and colons), else as a dot path. Its
  value becomes a set of strings: a list's items, an object's keys, or one
  string, each without a leading `/`. A role map turns values into roles,
  and the highest wins; without one, values named viewer, editor, or admin
  are those roles.
- **SPA sign-in** (`web/src/auth`): `oidc-client-ts` with
  `react-oidc-context`, authorization code with PKCE as a public client;
  reads the issuer and client ID from the unauthenticated `/config` route.
- **Secret store** (`internal/secrets`): envelope encryption of every stored
  credential with a per-secret data key.
- **Key providers** (`internal/secrets/keys`): `local` (master key from file or
  environment) and `openbao` (Transit encrypt, decrypt, rewrap).

## Rules every change keeps

- ArcFlow requires one of the supported identity providers: Zitadel,
  Authentik, or Keycloak. It bundles none.
- ArcFlow never implements authentication: no login, password, session, user,
  or API token code or tables; the identity provider owns all of them.
- Every route except health, `/config`, and the static web app requires a
  valid JWT access token from the configured issuer and audience. Opaque
  tokens are rejected: Zitadel applications and service accounts must issue
  JWT access tokens, and Authentik providers must sign with a key pair.
- An SSE stream closes when its token expires.
- Machines authenticate with the identity provider's client credentials, the
  same way as people, and get roles from the same claim.
- A token without a mapped role is rejected.
- Audit events and overrides record the token's subject; audit events
  also record its display name.
- Secrets are write-only: the API accepts, replaces, deletes, and tests them,
  and reports only whether they are set and when they changed.
- A secret is decrypted only in memory, only by the code that uses it.
- Each ciphertext is bound to its record ID, so it cannot be moved to another
  record.
- Key rotation rewraps data keys; it never needs secrets re-entered.
- The page loads images only from itself, the icon CDN's origin, and
  `ARCFLOW_ICON_ORIGINS`; the API refuses icon URLs from anywhere else, so
  an editor cannot make viewers' browsers fetch arbitrary URLs.
