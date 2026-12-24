-- name: GetNode :one
SELECT * FROM nodes WHERE id = sqlc.arg(id);

-- name: GetNodeByKey :one
SELECT * FROM nodes WHERE key = sqlc.arg(key);

-- name: ListNodes :many
-- Keyset by key. Empty filters match everything.
SELECT * FROM nodes
WHERE key > sqlc.arg(after_key)::text
  AND (sqlc.arg(type)::text = '' OR type = sqlc.arg(type)::text)
  AND (sqlc.narg(parent_id)::uuid IS NULL OR parent_id = sqlc.narg(parent_id)::uuid)
  AND (sqlc.arg(match)::text = ''
    OR name ILIKE '%' || replace(replace(replace(sqlc.arg(match)::text, '\', '\\'), '%', '\%'), '_', '\_') || '%' ESCAPE '\'
    OR key ILIKE '%' || replace(replace(replace(sqlc.arg(match)::text, '\', '\\'), '%', '\%'), '_', '\_') || '%' ESCAPE '\')
  AND (sqlc.arg(key)::text = '' OR key = sqlc.arg(key)::text)
  AND ((sqlc.arg(archived)::boolean AND archived_at IS NOT NULL) OR (NOT sqlc.arg(archived)::boolean AND archived_at IS NULL))
ORDER BY key
LIMIT sqlc.arg(lim);

-- name: ListNewNodes :many
-- Keyset by (first_seen_at, id), for the "new nodes" list.
SELECT * FROM nodes
WHERE first_seen_at > sqlc.arg(first_seen_after)::timestamptz
  AND (first_seen_at, id) > (sqlc.arg(after_at)::timestamptz, sqlc.arg(after_id)::uuid)
  AND (sqlc.arg(type)::text = '' OR type = sqlc.arg(type)::text)
  AND archived_at IS NULL
ORDER BY first_seen_at, id
LIMIT sqlc.arg(lim);

-- name: GetEdge :one
SELECT * FROM edges WHERE id = sqlc.arg(id);

-- name: EdgesOfNode :many
-- A host's also include the links its workloads carry and those it
-- forwards, as their host pairs name it.
SELECT * FROM edges e
WHERE (e.from_node_id = sqlc.arg(id) OR e.to_node_id = sqlc.arg(id)
       OR EXISTS (SELECT 1 FROM edge_hosts h WHERE h.edge_id = e.id
                  AND (h.from_host_id = sqlc.arg(id) OR h.to_host_id = sqlc.arg(id))
                  AND h.last_seen_at >= now() - interval '10 minutes'))
  AND e.archived_at IS NULL
ORDER BY e.key;

-- name: PlacementsOfNode :many
SELECT p.workload_id, p.host_id, p.first_seen_at, p.last_seen_at
FROM placements p
WHERE (p.workload_id = sqlc.arg(id) OR p.host_id = sqlc.arg(id))
  AND p.last_seen_at >= now() - interval '10 minutes';

-- name: EdgeHostsOfEdge :many
SELECT * FROM edge_hosts WHERE edge_id = sqlc.arg(edge_id);

-- name: ListOverrides :many
SELECT * FROM overrides;

-- name: GetOverride :one
SELECT * FROM overrides WHERE target_type = sqlc.arg(target_type) AND target_key = sqlc.arg(target_key);

-- name: MergeOverride :one
-- JSON Merge Patch over flat fields: null removes a field; an empty result
-- deletes the row.
WITH merged AS (
    SELECT jsonb_strip_nulls(
        COALESCE((SELECT o.fields FROM overrides o
                  WHERE o.target_type = sqlc.arg(target_type) AND o.target_key = sqlc.arg(target_key)), '{}'::jsonb)
        || sqlc.arg(patch)::jsonb) AS fields
), deleted AS (
    DELETE FROM overrides
    WHERE target_type = sqlc.arg(target_type) AND target_key = sqlc.arg(target_key)
      AND (SELECT fields FROM merged) = '{}'::jsonb
), upserted AS (
    INSERT INTO overrides (target_type, target_key, fields, updated_by, updated_at)
    SELECT sqlc.arg(target_type), sqlc.arg(target_key), fields, sqlc.arg(updated_by), now() FROM merged
    WHERE fields <> '{}'::jsonb
    ON CONFLICT (target_type, target_key)
    DO UPDATE SET fields = EXCLUDED.fields, updated_by = EXCLUDED.updated_by, updated_at = now()
    RETURNING fields
)
SELECT COALESCE((SELECT fields FROM upserted), '{}'::jsonb)::jsonb AS fields;

-- name: ListDatasources :many
SELECT * FROM datasources WHERE name > sqlc.arg(after_name)::text ORDER BY name LIMIT sqlc.arg(lim);

-- name: AllDatasources :many
SELECT * FROM datasources ORDER BY name;

-- name: GetDatasource :one
SELECT * FROM datasources WHERE id = sqlc.arg(id);

-- name: InsertDatasource :one
INSERT INTO datasources (
    id, name, kind, url, auth_type, basic_username, auth_secret_id, headers,
    tls_ca_pem, tls_client_cert_pem, tls_client_key_secret_id, tls_skip_verify,
    poll_interval_seconds, enabled, created_by, provisioned, selector, alert_selector, alerts_url
) VALUES (
    sqlc.arg(id), sqlc.arg(name), sqlc.arg(kind), sqlc.arg(url), sqlc.arg(auth_type), sqlc.arg(basic_username), sqlc.arg(auth_secret_id), sqlc.arg(headers),
    sqlc.arg(tls_ca_pem), sqlc.arg(tls_client_cert_pem), sqlc.arg(tls_client_key_secret_id), sqlc.arg(tls_skip_verify),
    sqlc.arg(poll_interval_seconds), sqlc.arg(enabled), sqlc.arg(created_by), sqlc.arg(provisioned), sqlc.arg(selector), sqlc.arg(alert_selector), sqlc.arg(alerts_url)
) RETURNING *;

-- name: UpdateDatasource :one
UPDATE datasources SET
    name = sqlc.arg(name), kind = sqlc.arg(kind), url = sqlc.arg(url), auth_type = sqlc.arg(auth_type),
    basic_username = sqlc.arg(basic_username), auth_secret_id = sqlc.arg(auth_secret_id), headers = sqlc.arg(headers),
    tls_ca_pem = sqlc.arg(tls_ca_pem), tls_client_cert_pem = sqlc.arg(tls_client_cert_pem),
    tls_client_key_secret_id = sqlc.arg(tls_client_key_secret_id), tls_skip_verify = sqlc.arg(tls_skip_verify),
    poll_interval_seconds = sqlc.arg(poll_interval_seconds), enabled = sqlc.arg(enabled),
    provisioned = sqlc.arg(provisioned), selector = sqlc.arg(selector),
    alert_selector = sqlc.arg(alert_selector), alerts_url = sqlc.arg(alerts_url), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: DeleteDatasource :exec
DELETE FROM datasources WHERE id = sqlc.arg(id);

-- name: ReleaseProvisionedDatasources :execrows
UPDATE datasources SET provisioned = false WHERE provisioned;

-- name: GetSecret :one
SELECT * FROM secrets WHERE id = sqlc.arg(id);

-- name: InsertSecret :exec
INSERT INTO secrets (id, ciphertext, nonce, wrapped_key, key_provider, key_name, key_version)
VALUES (sqlc.arg(id), sqlc.arg(ciphertext), sqlc.arg(nonce), sqlc.arg(wrapped_key), sqlc.arg(key_provider), sqlc.arg(key_name), sqlc.arg(key_version));

-- name: UpdateSecret :exec
UPDATE secrets SET ciphertext = sqlc.arg(ciphertext), nonce = sqlc.arg(nonce), wrapped_key = sqlc.arg(wrapped_key),
    key_provider = sqlc.arg(key_provider), key_name = sqlc.arg(key_name), key_version = sqlc.arg(key_version), updated_at = now()
WHERE id = sqlc.arg(id);

-- name: RewrapSecret :exec
UPDATE secrets SET wrapped_key = sqlc.arg(wrapped_key), key_provider = sqlc.arg(key_provider),
    key_name = sqlc.arg(key_name), key_version = sqlc.arg(key_version)
WHERE id = sqlc.arg(id);

-- name: AllSecrets :many
SELECT * FROM secrets ORDER BY id;

-- name: DeleteSecret :exec
DELETE FROM secrets WHERE id = sqlc.arg(id);

-- name: InsertAuditEvent :exec
INSERT INTO audit_events (id, actor_type, actor_id, actor_name, action, target_type, target_id, details, ip)
VALUES (sqlc.arg(id), sqlc.arg(actor_type), sqlc.arg(actor_id), sqlc.arg(actor_name), sqlc.arg(action), sqlc.arg(target_type), sqlc.arg(target_id), sqlc.arg(details), sqlc.arg(ip));

-- name: ListAuditEvents :many
-- Newest first, keyset by (at, id).
SELECT * FROM audit_events
WHERE (at, id) < (sqlc.arg(before_at)::timestamptz, sqlc.arg(before_id)::uuid)
  AND (sqlc.arg(actor_id)::text = '' OR actor_id = sqlc.arg(actor_id)::text)
  AND (sqlc.arg(action)::text = '' OR action = sqlc.arg(action)::text)
  AND (sqlc.arg(target_type)::text = '' OR target_type = sqlc.arg(target_type)::text)
  AND (sqlc.arg(target_id)::text = '' OR target_id = sqlc.arg(target_id)::text)
ORDER BY at DESC, id DESC
LIMIT sqlc.arg(lim);

-- name: DeleteOldAuditEvents :execrows
DELETE FROM audit_events WHERE at < sqlc.arg(before)::timestamptz;
