-- name: UpsertNodes :exec
WITH input AS (
    SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(keys)::text[]) AS key, unnest(sqlc.arg(types)::text[]) AS type, unnest(sqlc.arg(parent_keys)::text[]) AS parent_key, unnest(sqlc.arg(names)::text[]) AS name, unnest(sqlc.arg(attributes)::jsonb[]) AS attributes, unnest(sqlc.arg(endpoints)::jsonb[]) AS endpoints
), resolved AS (
    SELECT i.id, i.key, i.type, p.id AS parent_id, i.name, i.attributes,
           ARRAY(SELECT jsonb_array_elements_text(i.endpoints) ORDER BY 1) AS endpoints
    FROM input i LEFT JOIN nodes p ON p.key = i.parent_key
), inserted AS (
    INSERT INTO nodes (id, key, type, parent_id, name, attributes, endpoints, first_seen_at, last_seen_at)
    SELECT id, key, type, parent_id, name, attributes, endpoints, sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz
    FROM resolved
    ON CONFLICT (key) DO NOTHING
)
UPDATE nodes n SET
    type = r.type, parent_id = r.parent_id, name = r.name,
    attributes = r.attributes, endpoints = r.endpoints, archived_at = NULL,
    last_seen_at = CASE WHEN n.last_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes'
                        THEN sqlc.arg(now)::timestamptz ELSE n.last_seen_at END
FROM resolved r
WHERE n.key = r.key
  AND ((n.type, n.parent_id, n.name, n.attributes, n.endpoints, n.archived_at)
       IS DISTINCT FROM (r.type, r.parent_id, r.name, r.attributes, r.endpoints, NULL::timestamptz)
       OR n.last_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes');

-- name: ReleaseEndpoints :exec
-- Removes the given nodes' endpoints from every other node, so each
-- endpoint keeps exactly one owner.
UPDATE nodes o
SET endpoints = ARRAY(SELECT unnest(o.endpoints) EXCEPT SELECT unnest(n.endpoints) ORDER BY 1)
FROM nodes n
WHERE n.key = ANY(sqlc.arg(keys)::text[]) AND o.id <> n.id AND o.endpoints && n.endpoints;

-- name: ArchiveClaimedExternals :exec
-- A device or external whose address another node now owns leaves the map,
-- with its edges. The Internet, domain, provider, and clients externals need
-- none.
WITH gone AS (
    UPDATE nodes SET archived_at = sqlc.arg(now)::timestamptz
    WHERE type IN ('external', 'device') AND key NOT LIKE '%/public' AND archived_at IS NULL
      AND cardinality(endpoints) = 0 AND attributes->>'provider' IS NULL AND attributes->>'domain' IS NULL
      AND attributes->>'clients' IS NULL
    RETURNING id
)
UPDATE edges SET archived_at = sqlc.arg(now)::timestamptz
WHERE archived_at IS NULL
  AND (from_node_id IN (SELECT id FROM gone) OR to_node_id IN (SELECT id FROM gone));

-- name: LiveExternals :many
-- Every external on the map, whether it still owns an address, and the
-- attributes that tell how it was named.
SELECT key, cardinality(endpoints) > 0 AS owned,
       COALESCE(attributes->>'org', '')::text AS org,
       COALESCE(attributes->>'proxied_by', '')::text AS proxied_by
FROM nodes
WHERE type = 'external' AND archived_at IS NULL;

-- name: ArchiveNodes :exec
-- Archives the given nodes with their edges.
WITH gone AS (
    UPDATE nodes SET archived_at = sqlc.arg(now)::timestamptz
    WHERE key = ANY(sqlc.arg(keys)::text[]) AND archived_at IS NULL
    RETURNING id
)
UPDATE edges SET archived_at = sqlc.arg(now)::timestamptz
WHERE archived_at IS NULL
  AND (from_node_id IN (SELECT id FROM gone) OR to_node_id IN (SELECT id FROM gone));

-- name: ReleaseExternals :exec
-- Clears the addresses of per-address externals whose peers a provider
-- external now stands for, so ArchiveClaimedExternals retires them.
UPDATE nodes SET endpoints = '{}'
WHERE key = ANY(sqlc.arg(keys)::text[]) AND type = 'external' AND cardinality(endpoints) > 0;

-- name: UnresolvedPeerIPs :many
-- Peer IPs no host or workload explains: unknown, or known only as their own
-- device or external node or as one the Internet lists, which the caller
-- upserts to keep it seen.
SELECT DISTINCT p.network::text AS network, p.peer::text AS peer
FROM (SELECT unnest(sqlc.arg(networks)::text[]) AS network, unnest(sqlc.arg(peers)::text[]) AS peer,
             unnest(sqlc.arg(protos)::text[]) AS proto, unnest(sqlc.arg(ports)::int[]) AS port) p
LEFT JOIN nodes n ON n.id = resolve_peer_ip(p.network, p.peer, p.proto, p.port)
WHERE n.id IS NULL
   OR n.key IN ('device:' || p.network || '/' || p.peer, 'external:' || p.network || '/' || p.peer, 'external:' || p.network || '/public');

-- name: ResolveConnections :many
-- One row per input connection, in input order, with both ends resolved;
-- one branch per peer form, which the caller gives (topology.PeerForm). A
-- public peer, or an address or network no node owns, resolves to the
-- external outside names, by range_key, when it has one. to_id is NULL
-- when the peer is unknown.
WITH input AS (
    SELECT unnest(sqlc.arg(networks)::text[]) AS network, unnest(sqlc.arg(workload_keys)::text[]) AS workload_key, unnest(sqlc.arg(host_keys)::text[]) AS host_key, unnest(sqlc.arg(peers)::text[]) AS peer, unnest(sqlc.arg(forms)::text[]) AS form, unnest(sqlc.arg(range_keys)::text[]) AS range_key, unnest(sqlc.arg(peer_hosts)::text[]) AS peer_host, unnest(sqlc.arg(protos)::text[]) AS proto, unnest(sqlc.arg(ports)::int[]) AS port, unnest(sqlc.arg(ords)::int[]) AS ord
), resolved AS (
    SELECT i.ord,
           CASE
             WHEN i.form = 'public' THEN
               (SELECT id FROM nodes WHERE key = COALESCE(NULLIF(i.range_key, ''), 'external:' || i.network || '/public'))
             WHEN i.form = 'workload' THEN
               (SELECT id FROM nodes WHERE key = 'workload:' || i.network || '/' || i.peer)
             ELSE COALESCE(CASE WHEN i.form = 'ip' THEN resolve_peer_ip(i.network, i.peer, i.proto, i.port) END,
                           (SELECT id FROM nodes WHERE key = i.range_key AND archived_at IS NULL))
           END::uuid AS to_id,
           CASE
             WHEN i.form = 'workload' AND i.peer_host <> '' THEN
               (SELECT id FROM nodes WHERE key = 'host:' || i.network || '/' || i.peer_host)
             WHEN i.form = 'ip' THEN
               (SELECT h.id FROM nodes h
                WHERE h.type IN ('host', 'device') AND h.archived_at IS NULL
                  AND h.endpoints @> ARRAY[i.network || '/' || i.peer]
                LIMIT 1)
           END::uuid AS to_host_id,
           i.workload_key, i.host_key
    FROM input i
)
SELECT r.ord::bigint AS ord,
       w.id AS workload_id, w.key AS workload_key, h.id AS host_id,
       t.id AS to_id, COALESCE(t.key, '')::text AS to_key, COALESCE(t.type, '')::text AS to_type,
       COALESCE(r.to_host_id, '00000000-0000-0000-0000-000000000000')::uuid AS to_host_id -- nil when unknown
FROM resolved r
JOIN nodes w ON w.key = r.workload_key
JOIN nodes h ON h.key = r.host_key
LEFT JOIN nodes t ON t.id = r.to_id
ORDER BY r.ord;

-- name: UpsertEdges :exec
WITH input AS (
    SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(keys)::text[]) AS key, unnest(sqlc.arg(from_ids)::uuid[]) AS from_id, unnest(sqlc.arg(to_ids)::uuid[]) AS to_id, unnest(sqlc.arg(protos)::text[]) AS proto, unnest(sqlc.arg(ports)::int[]) AS port
), inserted AS (
    INSERT INTO edges (id, key, from_node_id, to_node_id, proto, port, first_seen_at, last_seen_at)
    SELECT id, key, from_id, to_id, proto, NULLIF(port, 0), sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz FROM input
    ON CONFLICT DO NOTHING
)
UPDATE edges e SET archived_at = NULL, last_seen_at = sqlc.arg(now)::timestamptz
FROM input i
WHERE e.key = i.key
  AND (e.archived_at IS NOT NULL OR e.last_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes');

-- name: EdgeIDsByKey :many
SELECT id, key FROM edges WHERE key = ANY(sqlc.arg(keys)::text[]);

-- name: UpsertEdgeHosts :exec
-- interfaces holds each row's interfaces joined by commas.
WITH input AS (
    SELECT t.edge_id, t.from_host_id, NULLIF(t.to_host_id, '')::uuid AS to_host_id,
           COALESCE(string_to_array(NULLIF(t.interfaces, ''), ','), '{}') AS interfaces
    FROM (SELECT unnest(sqlc.arg(edge_ids)::uuid[]) AS edge_id, unnest(sqlc.arg(from_host_ids)::uuid[]) AS from_host_id,
                 unnest(sqlc.arg(to_host_ids)::text[]) AS to_host_id, unnest(sqlc.arg(interfaces)::text[]) AS interfaces) t
), inserted AS (
    INSERT INTO edge_hosts (edge_id, from_host_id, to_host_id, first_seen_at, last_seen_at, interfaces)
    SELECT edge_id, from_host_id, to_host_id, sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz, interfaces FROM input
    ON CONFLICT DO NOTHING
)
UPDATE edge_hosts eh SET last_seen_at = sqlc.arg(now)::timestamptz, interfaces = i.interfaces
FROM input i
WHERE eh.edge_id = i.edge_id AND eh.from_host_id = i.from_host_id
  AND eh.to_host_id IS NOT DISTINCT FROM i.to_host_id
  AND (eh.last_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes' OR eh.interfaces <> i.interfaces);

-- name: UpsertPlacements :exec
WITH input AS (
    SELECT w.id AS workload_id, h.id AS host_id
    FROM (SELECT unnest(sqlc.arg(workload_keys)::text[]) AS workload_key, unnest(sqlc.arg(host_keys)::text[]) AS host_key) t
    JOIN nodes w ON w.key = t.workload_key
    JOIN nodes h ON h.key = t.host_key
), inserted AS (
    INSERT INTO placements (workload_id, host_id, first_seen_at, last_seen_at)
    SELECT workload_id, host_id, sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz FROM input
    ON CONFLICT DO NOTHING
)
UPDATE placements p SET last_seen_at = sqlc.arg(now)::timestamptz
FROM input i
WHERE p.workload_id = i.workload_id AND p.host_id = i.host_id
  AND p.last_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes';

-- name: MarkScheduled :exec
-- Records that a timer starts each of the given workloads, keeping them on
-- the map, and back on it, while the timer exists.
UPDATE nodes SET scheduled_seen_at = sqlc.arg(now)::timestamptz, archived_at = NULL
WHERE key = ANY(sqlc.arg(keys)::text[]) AND type = 'workload'
  AND (archived_at IS NOT NULL OR scheduled_seen_at IS NULL
       OR scheduled_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes');

-- name: MarkRunning :exec
-- Records that each of the given workloads has a process though it may hold
-- no sockets, so it counts as seen, and comes back on the map.
UPDATE nodes SET last_seen_at = sqlc.arg(now)::timestamptz, archived_at = NULL
WHERE key = ANY(sqlc.arg(keys)::text[]) AND type = 'workload'
  AND (archived_at IS NOT NULL OR last_seen_at < sqlc.arg(now)::timestamptz - interval '5 minutes');

-- name: ArchiveUnseenNodes :execrows
UPDATE nodes SET archived_at = sqlc.arg(now)::timestamptz
WHERE archived_at IS NULL AND last_seen_at < sqlc.arg(before)::timestamptz
  AND (scheduled_seen_at IS NULL OR scheduled_seen_at < sqlc.arg(before)::timestamptz);

-- name: ArchiveUnseenEdges :execrows
UPDATE edges SET archived_at = sqlc.arg(now)::timestamptz
WHERE archived_at IS NULL AND last_seen_at < sqlc.arg(before)::timestamptz;

-- name: DeleteUnseenPlacements :execrows
DELETE FROM placements WHERE last_seen_at < sqlc.arg(before)::timestamptz;

-- name: DeleteUnseenEdgeHosts :execrows
DELETE FROM edge_hosts WHERE last_seen_at < sqlc.arg(before)::timestamptz;

-- name: DeleteArchivedEdges :execrows
DELETE FROM edges WHERE archived_at < sqlc.arg(before)::timestamptz;

-- name: DeleteArchivedNodes :execrows
DELETE FROM nodes WHERE archived_at < sqlc.arg(before)::timestamptz
  AND NOT EXISTS (SELECT 1 FROM nodes c WHERE c.parent_id = nodes.id);

-- name: NodesAt :many
SELECT id, key, type, parent_id, name, attributes, endpoints, first_seen_at, last_seen_at, scheduled_seen_at
FROM nodes
WHERE first_seen_at <= sqlc.arg(at)::timestamptz
  AND (archived_at IS NULL OR archived_at > sqlc.arg(at)::timestamptz)
  AND (last_seen_at >= sqlc.arg(at)::timestamptz - sqlc.arg(seen_within)::interval
       OR scheduled_seen_at >= sqlc.arg(at)::timestamptz - sqlc.arg(seen_within)::interval)
ORDER BY key;

-- name: EdgesAt :many
SELECT id, key, from_node_id, to_node_id, proto, port, first_seen_at, last_seen_at
FROM edges
WHERE first_seen_at <= sqlc.arg(at)::timestamptz
  AND (archived_at IS NULL OR archived_at > sqlc.arg(at)::timestamptz)
  AND last_seen_at >= sqlc.arg(at)::timestamptz - sqlc.arg(seen_within)::interval
ORDER BY key;

-- name: PlacementsAt :many
SELECT workload_id, host_id FROM placements
WHERE first_seen_at <= sqlc.arg(at)::timestamptz AND last_seen_at >= sqlc.arg(at)::timestamptz - interval '10 minutes';

-- name: EdgeHostsAt :many
SELECT edge_id, from_host_id, to_host_id, interfaces FROM edge_hosts
WHERE first_seen_at <= sqlc.arg(at)::timestamptz AND last_seen_at >= sqlc.arg(at)::timestamptz - sqlc.arg(seen_within)::interval;
