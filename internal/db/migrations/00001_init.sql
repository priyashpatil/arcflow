-- ArcFlow's own state: the topology discovery builds, user overrides,
-- datasources, encrypted secrets, and the audit log. Metrics, live status,
-- users, sessions, and API tokens are never stored here.
--
-- Keys are built only from discovered values, so the same thing gets the
-- same key after it is archived, deleted, and seen again:
--
--   network:<network>                          exporter `network` label
--   group:<network>/<group>                    part-of label, Compose project, namespace
--   host:<network>/<host>                      an exporter's host
--   workload:<network>/<workload key>          exporter workload key
--   device:<network>/<address>                 `up` target a peer connects to
--   external:<network>/<address>               private peer nothing else explains
--   external:<network>/public                  every public address, one node
--   edge:<from key>|<to key>|<proto>/<port>    unix has no /<port>
--
-- Containment (parent_id) is the service tree: a network holds groups, hosts,
-- devices, and externals; a group holds its workloads; a host holds the
-- per-host workloads that have no group. The host tree is not stored: it is
-- network, then hosts, then the workloads placements put on each.
--
-- Endpoints say where a node is reached, and each has exactly one owner:
--
--   <network>/<ip>                   host or device: an address it owns
--   <network>/<ip>/<proto>/<port>    workload: a host-namespace listener or a
--                                    published port mapping
--
-- A wildcard listener is stored once per network-scope address of its host.
-- When an address gains an owner, the external with that address and its
-- edges are archived.

-- +goose Up
CREATE TABLE nodes (
    id             uuid PRIMARY KEY,       -- UUIDv7, so it sorts by time
    key            text NOT NULL UNIQUE,   -- stable identity, see "Keys" above
    type           text NOT NULL CHECK (type IN
                   ('network', 'group', 'host', 'workload', 'device', 'external')),
    parent_id      uuid REFERENCES nodes,  -- see "Containment" above
    name           text NOT NULL,          -- discovered name
    attributes     jsonb NOT NULL DEFAULT '{}', -- discovered labels: kind, role,
                                                -- image, site, env, ...
    endpoints      text[] NOT NULL DEFAULT '{}', -- see "Endpoints" above
    first_seen_at  timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    archived_at    timestamptz             -- unseen past the archive window
);
CREATE INDEX nodes_parent_id_key_idx ON nodes (parent_id, key);
CREATE INDEX nodes_endpoints_idx ON nodes USING gin (endpoints);
CREATE INDEX nodes_first_seen_at_id_idx ON nodes (first_seen_at, id);

CREATE TABLE edges (
    id             uuid PRIMARY KEY,
    key            text NOT NULL UNIQUE,   -- stable identity, see "Keys" above
    from_node_id   uuid NOT NULL REFERENCES nodes ON DELETE CASCADE, -- client
    to_node_id     uuid NOT NULL REFERENCES nodes ON DELETE CASCADE, -- server
    proto          text NOT NULL CHECK (proto IN ('tcp', 'udp', 'unix')),
    port           integer,                -- listening port; NULL for unix
    first_seen_at  timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    archived_at    timestamptz,
    UNIQUE NULLS NOT DISTINCT (from_node_id, to_node_id, proto, port)
);
CREATE INDEX edges_to_node_id_idx ON edges (to_node_id);

CREATE TABLE edge_hosts (
    edge_id        uuid NOT NULL REFERENCES edges ON DELETE CASCADE,
    from_host_id   uuid NOT NULL REFERENCES nodes ON DELETE CASCADE,
    to_host_id     uuid REFERENCES nodes ON DELETE CASCADE, -- NULL: unknown
    first_seen_at  timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    UNIQUE NULLS NOT DISTINCT (edge_id, from_host_id, to_host_id)
);

CREATE TABLE placements (
    workload_id    uuid NOT NULL REFERENCES nodes ON DELETE CASCADE,
    host_id        uuid NOT NULL REFERENCES nodes ON DELETE CASCADE,
    first_seen_at  timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    PRIMARY KEY (workload_id, host_id)
);
CREATE INDEX placements_host_id_idx ON placements (host_id);

CREATE TABLE overrides (
    target_type   text NOT NULL CHECK (target_type IN ('node', 'edge')),
    target_key    text NOT NULL,           -- nodes.key or edges.key; no FK, so
                                           -- an override outlives its target
    fields        jsonb NOT NULL           -- e.g. {"display_name": "...",
                                           --       "icon": "postgres"}
                  CHECK (jsonb_typeof(fields) = 'object' AND fields <> '{}'),
    updated_by    text NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (target_type, target_key)
);

CREATE TABLE secrets (
    id            uuid PRIMARY KEY,        -- bound into AES-GCM as associated data
    ciphertext    bytea NOT NULL,
    nonce         bytea NOT NULL,
    wrapped_key   bytea NOT NULL,          -- data key wrapped by the key provider
    key_provider  text NOT NULL CHECK (key_provider IN ('local', 'openbao')),
    key_name      text NOT NULL,
    key_version   integer NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE datasources (
    id                        uuid PRIMARY KEY,
    name                      text NOT NULL UNIQUE,
    kind                      text NOT NULL
                              CHECK (kind IN ('prometheus', 'victoriametrics')),
    url                       text NOT NULL,
    auth_type                 text NOT NULL DEFAULT 'none'
                              CHECK (auth_type IN ('none', 'basic', 'bearer')),
    basic_username            text,
    auth_secret_id            uuid REFERENCES secrets,     -- password or bearer token
    headers                   jsonb NOT NULL DEFAULT '{}', -- non-secret, e.g. X-Scope-OrgID
    tls_ca_pem                text,
    tls_client_cert_pem       text,
    tls_client_key_secret_id  uuid REFERENCES secrets,
    tls_skip_verify           boolean NOT NULL DEFAULT false,
    poll_interval_seconds     integer NOT NULL DEFAULT 30  -- live poll: traffic,
                              CHECK (poll_interval_seconds >= 5), -- up, ALERTS
    enabled                   boolean NOT NULL DEFAULT true,
    created_by                text,
    created_at                timestamptz NOT NULL DEFAULT now(),
    updated_at                timestamptz NOT NULL DEFAULT now(),
    CHECK (auth_type <> 'basic'  OR (basic_username IS NOT NULL AND auth_secret_id IS NOT NULL)),
    CHECK (auth_type <> 'bearer' OR auth_secret_id IS NOT NULL)
);

CREATE TABLE audit_events (
    id           uuid PRIMARY KEY,         -- UUIDv7, so it sorts by time
    at           timestamptz NOT NULL DEFAULT now(),
    actor_type   text NOT NULL CHECK (actor_type IN ('subject', 'system')),
    actor_id     text,                     -- token `sub`; NULL for system
    actor_name   text NOT NULL,
    action       text NOT NULL,            -- e.g. node.rename, datasource.update
    target_type  text,
    target_id    text,
    details      jsonb NOT NULL DEFAULT '{}', -- never holds secret values
    ip           inet
);
CREATE INDEX audit_events_at_id_idx ON audit_events (at, id);

-- resolve_peer_ip finds the node a connection to ip:port reaches: the owner
-- of <net>/<ip>/<proto>/<port>, else of <net>/<ip>, in the client's network
-- first, else a match unique across the other networks (never another
-- network's external), so links can cross networks such as VPNs and sites.
-- +goose StatementBegin
CREATE FUNCTION resolve_peer_ip(net text, ip text, proto text, port integer)
RETURNS uuid LANGUAGE sql STABLE AS $$
WITH nets AS (
    SELECT substr(key, 9) AS name FROM nodes
    WHERE type = 'network' AND archived_at IS NULL
), cand AS (
    SELECT n.id,
           nets.name = net AS same_net,
           e = nets.name || '/' || ip || '/' || proto || '/' || port AS has_port
    FROM nets
    JOIN nodes n ON n.archived_at IS NULL
        AND n.endpoints && ARRAY[nets.name || '/' || ip || '/' || proto || '/' || port,
                                 nets.name || '/' || ip]
        AND (nets.name = net OR n.type <> 'external')
    CROSS JOIN LATERAL unnest(n.endpoints) e
    WHERE e IN (nets.name || '/' || ip || '/' || proto || '/' || port, nets.name || '/' || ip)
), ranked AS (
    SELECT same_net, has_port, array_agg(DISTINCT id) AS ids
    FROM cand GROUP BY same_net, has_port
)
SELECT ids[1] FROM ranked
WHERE same_net OR cardinality(ids) = 1
ORDER BY same_net DESC, has_port DESC
LIMIT 1
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION resolve_peer_ip;
DROP TABLE audit_events, datasources, secrets, overrides, placements, edge_hosts, edges, nodes;
