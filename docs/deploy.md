# Deploy ArcFlow

Run the ArcFlow server with Docker Compose, sign in through your identity
provider, and point it at your metrics database. For the exporter on each
host, see [exporter.md](exporter.md); to upgrade, back up, or rotate the
secrets key, see [operate.md](operate.md).

## Before you start

- A Linux host with Docker and the Compose plugin.
- An identity provider: Zitadel, Keycloak, or Authentik. ArcFlow has no
  logins of its own.
- Prometheus or VictoriaMetrics, reachable from the ArcFlow container and
  scraping `arcflow-exporter` on each host.
- The URL people will open ArcFlow at, such as `https://arcflow.example.com`.
  Serve it over HTTPS through your reverse proxy; the identity provider
  redirects back to it.

## 1. Set up the identity provider

Every provider needs the same four things, which become ArcFlow's settings:

- A public client for the web app: authorization code with PKCE, no client
  secret, with `https://arcflow.example.com/` as a redirect and post-logout
  redirect URI.
- JWT access tokens whose `aud` holds a value ArcFlow accepts.
- The roles `viewer`, `editor`, and `admin` in a claim of the access token.
- Each person, or a group they are in, given one of those roles. A token
  without a role is refused.

### Zitadel

1. In the console, create a project `arcflow`. In its settings, turn on
   **Assert Roles on Authentication**.
2. Under **Roles**, add `viewer`, `editor`, and `admin`.
3. Under **Applications**, add a **User Agent** application with **PKCE**,
   and set the redirect and post-logout URIs. Plain `http://` URIs need
   **Development Mode**.
4. In the application's **Token Settings**, set **Auth Token Type** to
   **JWT** and turn on **Add user roles to the access token**.
5. Under the project's **Authorizations**, give each person a role.
6. Note the instance URL, the project's **Resource Id**, and the
   application's **Client Id**:

   ```sh
   ARCFLOW_OIDC_ISSUER=https://auth.example.com
   ARCFLOW_OIDC_CLIENT_ID=<client id>
   ARCFLOW_OIDC_AUDIENCE=<project resource id>
   ARCFLOW_OIDC_ROLE_CLAIM=urn:zitadel:iam:org:project:<project resource id>:roles
   ```

### Keycloak

1. In your realm, create a client `arcflow` with **Client authentication**
   off and **Standard flow** on. Set **Valid redirect URIs** and **Valid post
   logout redirect URIs** to `https://arcflow.example.com/` and **Web
   origins** to `https://arcflow.example.com`.
2. In the client's **Advanced** tab, set **Proof Key for Code Exchange Code
   Challenge Method** to `S256`.
3. In the client's **Client scopes** tab, open `arcflow-dedicated` and add a
   mapper **By configuration**: **Audience**, with **Included Client
   Audience** `arcflow` and **Add to access token** on. Without it the
   token's audience is only `account`.
4. In the client's **Roles** tab, add `viewer`, `editor`, and `admin`, and
   give each person, or a group, one of them under **Role mapping**.
5. Settings:

   ```sh
   ARCFLOW_OIDC_ISSUER=https://keycloak.example.com/realms/<realm>
   ARCFLOW_OIDC_CLIENT_ID=arcflow
   ARCFLOW_OIDC_AUDIENCE=arcflow
   ARCFLOW_OIDC_ROLE_CLAIM=resource_access.arcflow.roles
   ```

### Authentik

1. Create an **OAuth2/OpenID Provider** with **Client type** `Public`, a
   strict redirect URI of `https://arcflow.example.com/`, and a **Signing
   Key**. Without a signing key the tokens are not verifiable and ArcFlow
   refuses them.
2. Create an **Application** with the slug `arcflow` that uses the provider.
3. Create the groups `arcflow-viewer`, `arcflow-editor`, and `arcflow-admin`,
   and add each person to one.
4. Settings, with the role map turning group names into roles:

   ```sh
   ARCFLOW_OIDC_ISSUER=https://authentik.example.com/application/o/arcflow/
   ARCFLOW_OIDC_CLIENT_ID=<client id>
   ARCFLOW_OIDC_AUDIENCE=<client id>
   ARCFLOW_OIDC_ROLE_CLAIM=groups
   ARCFLOW_OIDC_ROLE_MAP=arcflow-viewer=viewer,arcflow-editor=editor,arcflow-admin=admin
   ```

Check: the issuer serves its discovery document.

```sh
curl -fsS https://auth.example.com/.well-known/openid-configuration | head -c 200
```

## 2. Run ArcFlow

1. Make a folder with a database password and a secrets key, which encrypts
   the datasource credentials ArcFlow stores:

   ```sh
   mkdir arcflow && cd arcflow
   echo "POSTGRES_PASSWORD=$(openssl rand -hex 16)" > .env
   echo "ARCFLOW_SECRETS_KEY=$(openssl rand -base64 32)" > arcflow.env
   chmod 600 .env arcflow.env
   ```

2. Append the four `ARCFLOW_OIDC_` lines from step 1 to `arcflow.env`.
3. Save this as `compose.yaml`:

   ```yaml
   services:
     arcflow:
       image: ghcr.io/priyashpatil/arcflow:0.1
       restart: unless-stopped
       env_file: arcflow.env
       environment:
         ARCFLOW_DATABASE_URL: postgres://arcflow:${POSTGRES_PASSWORD}@db:5432/arcflow?sslmode=disable
       ports:
         - "127.0.0.1:8080:8080"
       depends_on:
         db: { condition: service_healthy }

     db:
       image: postgres:17-alpine
       restart: unless-stopped
       environment:
         POSTGRES_USER: arcflow
         POSTGRES_PASSWORD: ${POSTGRES_PASSWORD}
       volumes:
         - db:/var/lib/postgresql/data
       healthcheck:
         test: ["CMD", "pg_isready", "-U", "arcflow"]
         interval: 5s

   volumes:
     db:
   ```

4. Start it:

   ```sh
   docker compose up -d
   ```

5. Point your reverse proxy at `127.0.0.1:8080`. On nginx, add
   `proxy_buffering off;` so the live map's event stream is not held back;
   Caddy and Traefik need nothing extra. Set `ARCFLOW_TRUSTED_PROXIES` to
   the proxy's address so the audit log records clients, not the proxy.

Check: the container is healthy and answers.

```sh
docker compose ps arcflow
curl -fsS http://127.0.0.1:8080/healthz
```

## 3. Add your metrics database

1. Open `https://arcflow.example.com` and sign in as a person with `admin`.
2. Open the menu under your initial, then **Datasources**, then **Add
   datasource**.
3. Give it a name, pick its kind, and enter its URL, such as
   `http://prometheus:9090` or `http://victoriametrics:8428`, with
   credentials if it needs them.
4. Select **Test connection**, then **Add datasource**.

Check: within two minutes, the map shows a network for each `--network`
your exporters report. To keep datasources in a file instead, see
[operate.md](operate.md#list-datasources-in-a-file).

Firing alerts from your rules show on the node their labels name. One with
`severity="critical"` marks it down; any other severity marks it degraded.
Alerts with `severity="none"`, such as a Watchdog, don't show.

## Settings

Set each as an environment variable, or as `NAME=VALUE` lines in the file
`ARCFLOW_CONFIG_FILE` names; the environment wins. Durations are Go
durations, such as `90s`, `2m`, or `24h`.

| Setting                        | Default              | Sets                    |
|--------------------------------|----------------------|-------------------------|
| `ARCFLOW_DATABASE_URL`         | required             | PostgreSQL 15+ URL      |
| `ARCFLOW_OIDC_ISSUER`          | required             | issuer URL              |
| `ARCFLOW_OIDC_CLIENT_ID`       | required             | web app's client        |
| `ARCFLOW_OIDC_AUDIENCE`        | required             | accepted `aud`, a list  |
| `ARCFLOW_OIDC_ROLE_CLAIM`      | required             | claim with the roles    |
| `ARCFLOW_OIDC_ROLE_MAP`        | none                 | `value=role` list       |
| `ARCFLOW_OIDC_SCOPES`          | `openid,profile,email` | web sign-in scopes    |
| `ARCFLOW_SECRETS_PROVIDER`     | `local`              | `local` or `openbao`    |
| `ARCFLOW_SECRETS_KEY`          | none                 | 32-byte key, base64     |
| `ARCFLOW_SECRETS_PREVIOUS_KEY` | none                 | old key, for rotation   |
| `ARCFLOW_OPENBAO_ADDR`         | none                 | OpenBao URL             |
| `ARCFLOW_OPENBAO_TOKEN`        | none                 | OpenBao token           |
| `ARCFLOW_OPENBAO_ROLE_ID`      | none                 | AppRole role ID         |
| `ARCFLOW_OPENBAO_SECRET_ID_FILE` | none               | AppRole secret ID file  |
| `ARCFLOW_OPENBAO_APPROLE_MOUNT` | `approle`           | AppRole auth path       |
| `ARCFLOW_OPENBAO_MOUNT`        | `transit`            | Transit mount           |
| `ARCFLOW_OPENBAO_KEY`          | none                 | Transit key name        |
| `ARCFLOW_LISTEN`               | `:8080`              | listen address          |
| `ARCFLOW_TRUSTED_PROXIES`      | none                 | proxies, IPs or CIDRs   |
| `ARCFLOW_STRUCTURE_INTERVAL`   | `2m`                 | discovery poll, min 10s |
| `ARCFLOW_ARCHIVE_AFTER`        | `24h`                | hide what went unseen   |
| `ARCFLOW_RETIRE_AFTER`         | `1h`                 | drop stale from rollup  |
| `ARCFLOW_RETENTION`            | `2160h`              | delete archived rows    |
| `ARCFLOW_AUDIT_RETENTION`      | `8760h`              | delete audit events     |
| `ARCFLOW_DEFAULT_DIRECTION`    | `right`              | map flow at the root    |
| `ARCFLOW_TIMEZONE`             | viewer's own         | IANA zone times show in |
| `ARCFLOW_HIDDEN_PORTS`         | SSH, DNS, metrics    | links Architecture hides |
| `ARCFLOW_ICON_CDN`             | dashboard-icons      | icon base URL; empty: off |
| `ARCFLOW_ICON_ORIGINS`         | none                 | more icon URL origins   |
| `ARCFLOW_CONFIG_FILE`          | none                 | file of settings        |
| `ARCFLOW_DATASOURCES_FILE`     | none                 | datasources, YAML       |
| `ARCFLOW_IP_RANGES_DOWNLOAD`   | `true`               | fetch provider ranges   |
| `ARCFLOW_IP_RANGES_DIR`        | none                 | range files and cache   |

- `ARCFLOW_DATABASE_URL`, `ARCFLOW_SECRETS_KEY`, `ARCFLOW_SECRETS_PREVIOUS_KEY`,
  and `ARCFLOW_OPENBAO_TOKEN` can instead be read from a file: set
  `ARCFLOW_DATABASE_URL_FILE`, `ARCFLOW_SECRETS_KEY_FILE`,
  `ARCFLOW_SECRETS_PREVIOUS_KEY_FILE`, or `ARCFLOW_OPENBAO_TOKEN_FILE` to its path.
- `ARCFLOW_ARCHIVE_AFTER` is at least twice the structure interval, and
  `ARCFLOW_RETIRE_AFTER` between twice that interval and the archive window.
  `ARCFLOW_DEFAULT_DIRECTION` is `right`, `down`, `left`, or `up`. Settings
  can override `ARCFLOW_TIMEZONE`, a name such as `Asia/Kolkata`, per browser.
- `ARCFLOW_HIDDEN_PORTS` is `port=kind` pairs, such as
  `22=SSH,53=DNS,9100-9101=monitoring`; set but empty hides nothing. Unset, it
  hides SSH, DNS, NTP, syslog, SNMP, OTLP, Prometheus, node_exporter,
  VictoriaMetrics, VictoriaLogs and Loki ports.
- With `openbao`, the token needs `encrypt`, `decrypt`, and `rewrap` on the
  Transit key. Prefer AppRole: set `ARCFLOW_OPENBAO_ROLE_ID` and
  `ARCFLOW_OPENBAO_SECRET_ID_FILE`, and `ARCFLOW_OPENBAO_APPROLE_MOUNT` for
  another AppRole path; ArcFlow logs in again, rereading the secret ID, when
  OpenBao refuses its token. Or point `ARCFLOW_OPENBAO_TOKEN_FILE` at an
  OpenBao Agent file sink, reread then. A token in `ARCFLOW_OPENBAO_TOKEN`
  must outlive the server or be renewed from outside.
- By default, a workload whose image or unit name matches a
  [dashboard-icons](https://github.com/homarr-labs/dashboard-icons) icon
  shows it, loaded by the browser from jsDelivr at the upstream commit
  ArcFlow lists. Set `ARCFLOW_ICON_CDN` to a mirror of that `svg` folder to
  load them from there, or set it to empty to turn icons by name off.
- Icon overrides may use names from `ARCFLOW_ICON_CDN`, or https URLs on
  its origin or one listed in `ARCFLOW_ICON_ORIGINS`, such as
  `https://icons.example.com`; the page loads images only from those.
  `https:` allows any, which lets an editor make viewers' browsers fetch
  any URL.
- Public peers that exporters keep (see [exporter.md](exporter.md)) are named by
  the provider ranges holding them, fetched from AWS, Google, Oracle,
  GitHub, Cloudflare, Fastly, and DigitalOcean on the first such peer and
  daily after. `ARCFLOW_IP_RANGES_DIR` caches them; a file there named like
  `aws.json` is used instead of the download, and `azure.json`, a Service
  Tags file from Microsoft, adds Azure. Offline, fill the folder and set
  `ARCFLOW_IP_RANGES_DOWNLOAD=false`. The daily downloads show on the map as
  the server's own links to those providers.
- For a PostgreSQL server of your own, add `sslmode=verify-full` and
  `sslrootcert=<CA file>` to the URL, and connect as a role that owns the
  database: migrations run on every start. Behind PgBouncer, use 1.21 or
  later with `max_prepared_statements` above 0 in transaction mode; the
  `simple_protocol` and `exec` query modes break ArcFlow's queries.
- If the identity provider, OpenBao, or PostgreSQL uses a private CA, mount
  a folder holding the CA's PEM file and set `SSL_CERT_DIR` to it; the
  public roots stay trusted.

## Scripts and agents

Give a script its own service account in the identity provider, with a role
like a person's and JWT access tokens. It gets a token with the client
credentials grant and calls the API with it; the routes are in
`/api/openapi.json`.

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "https://arcflow.example.com/api/v1alpha1/topology?format=text"
```

On Zitadel, request the scope
`openid urn:zitadel:iam:org:project:id:<project resource id>:aud urn:zitadel:iam:org:projects:roles`
so the token carries the audience and roles.

## Troubleshooting

- **The container exits with `OIDC issuer, audience, and role claim are
  required`**: set the four `ARCFLOW_OIDC_` settings from step 1.
- **Sign-in loops, or the app says `invalid token: audience not accepted`**:
  the access token's `aud` does not hold `ARCFLOW_OIDC_AUDIENCE`. Decode a
  token and compare.
- **`invalid token` with a signature or format error**: the provider issues
  opaque tokens. Set Zitadel's token type to JWT, or give the Authentik
  provider a signing key.
- **`your account has no ArcFlow role`**: give the person a role, or fix
  `ARCFLOW_OIDC_ROLE_CLAIM` or `ARCFLOW_OIDC_ROLE_MAP` to match the token.
- **`identity provider unavailable`**: the container cannot reach
  `ARCFLOW_OIDC_ISSUER`, or does not trust its certificate; see
  `SSL_CERT_DIR` above. It must be the same URL the browser uses.
- **Saving a datasource fails with `no secrets key configured`**: set
  `ARCFLOW_SECRETS_KEY`.
- **The map stays empty**: open the datasource's detail for its last error
  and series counts, and check that `arcflow_exporter_info` returns series
  in your metrics database.
- **The map stops updating behind a proxy**: turn off response buffering
  for ArcFlow.
