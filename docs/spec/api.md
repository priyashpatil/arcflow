# REST API, v1alpha1

The API the web app, scripts, and agents use. Every route is under
`/api/v1alpha1` except health and the OpenAPI document. huma generates the
OpenAPI 3.1 document at `/api/openapi.json` from the handlers' Go types; this
page describes the shape, the document is the contract.

## Conventions

- Auth: `Authorization: Bearer <JWT>` from the configured identity provider;
  the role comes from the token's role claim. See
  [../architecture/security.md](../architecture/security.md).
- JSON field names are `snake_case`.
- Errors are RFC 9457 problem details (`application/problem+json`) with a
  stable `type`.
- Lists use keyset pagination: `cursor` and `limit` in, `items` and
  `next_cursor` out; `limit` is capped; no `OFFSET`.
- Edits to overrides are JSON Merge Patch (`application/merge-patch+json`):
  send only the fields to change, `null` removes one.
- Roles: `viewer` reads, `editor` also edits overrides, `admin` also manages
  datasources, secrets, and reads the audit log.

## Topology

| Method | Path                  | Role   | Returns                       |
|--------|-----------------------|--------|-------------------------------|
| GET    | `/topology`           | viewer | the map under a node          |
| GET    | `/topology/events`    | viewer | SSE: snapshot, then patches   |
| GET    | `/topology/frames`    | viewer | past snapshots over a window  |

`/topology` is a read-only resource: the stored nodes and edges under one
node, with overrides, live status, and traffic applied. A lens picks which
tree over the same stored rows it follows:

```text
lens     level 0     level 1                level 2      level 3
service  networks ▶  groups, hosts,      ▶  workloads ▶  hosts each
                     devices, externals                  runs on
host     networks ▶  hosts, devices,     ▶  workloads
                     externals
```

In the service lens a group holds its workloads and a host holds the per-host
workloads that have no group; see [database.md](database.md).

Query parameters, shared by all three routes:

- `lens`: `service` (default) or `host`.
- `parent`: the stored node whose children to show; omitted means level 0.
- `depth`: how many levels below `parent` to expand, 1 to 3, default 1. A
  small network at `depth=3` from the root is the whole map on one canvas.
- `expand`: stored nodes, comma-separated, to open in place as well where
  they fit the node cap; unknown ones are ignored. This opens one branch
  without deepening the whole view.
- `at`: a past moment, for the map as it was then (`/topology` only).
- `format=text`: an indented outline, for agents (`/topology` only).
- `/topology/frames` adds `from`, `to`, and `step`; at most 300 frames and a
  capped number of series times frames, else a problem response asking for a
  smaller window or a deeper `parent`.

A response holds at most 500 nodes, stubs included. When the requested depth
would exceed that, the server stops at the last level that fits, returns that
level's nodes as collapsed frames, and reports the depth it used. When one
level alone exceeds it, the response holds its first 500 nodes by key with
`truncated: true`, and `GET /nodes?parent=` pages the rest.

```json
{
  "parent": { "node_id": "0193...", "key": "network:prod", "name": "prod" },
  "path": [ { "node_id": "0193...", "name": "prod", "type": "network" } ],
  "depth": { "requested": 3, "used": 2 },
  "truncated": false,
  "layout": { "direction": "right" },
  "revision": 1842,
  "nodes": [
    { "id": "v:1a2b", "node_id": "0193...", "key": "group:prod/shop",
      "type": "group", "parent_id": null, "name": "shop",
      "icon_url": "https://cdn.jsdelivr.net/.../svg/shopify.svg",
      "status": "degraded", "collapsed": false, "child_count": 4 },
    { "id": "v:3c4d", "node_id": "0193...",
      "key": "workload:prod/compose/shop/api", "type": "workload",
      "parent_id": "v:1a2b", "name": "api", "icon_url": null,
      "status": "healthy", "collapsed": false, "child_count": 3,
      "attributes": { "role": "backend" } }
  ],
  "edges": [
    { "id": "v:5e6f", "source": "v:3c4d", "target": "v:7a8b",
      "edge_ids": ["0193..."], "name": null, "ports": ["tcp/5432"],
      "rate_bps": 182000, "connections": 12, "status": "healthy",
      "aggregate": false }
  ],
  "alerts": []
}
```

- `id`, `parent_id`, `source`, and `target` are view IDs, unique within the
  response, because one stored node can appear under several frames (a host
  under each workload it runs). `node_id` and `edge_ids` point at the stored
  rows. A view ID is derived from the path, so it is stable across snapshots
  and patches.
- `name` and `icon_url` already include overrides; the discovered values are
  on the node detail. Without an icon override, the server guesses a
  dashboard-icons name from the image or unit name; the client shows a
  generic shape when the URL fails.
- There is one response edge per ordered pair of response nodes: the stored
  edges between them, or, between frames, beneath them (`aggregate: true`),
  with their ports listed and their traffic summed. In the host lens, edges
  come from the host pairs that carry them.
- A link that leaves `parent` ends at a stub (`type: "stub"`) for the
  outside end's ancestor that sits beside `parent`, or for its network when
  it crosses networks, so the canvas shows where traffic goes without
  loading it.
- `layout.direction` is the `parent` node's `layout_direction` override, or
  the server's configured default (`right`) at the root.
- `revision` is the server's global change counter when the response was
  built.
- `alerts` lists firing alerts that name no node, on responses whose
  `parent` is a network or the root; placed alerts show as node status and
  in node detail.

`format=text` prints the same response as a tree, one line per node, its
outgoing edges beneath it:

```text
prod (network)
  shop (group, degraded)
    api (workload, healthy)
      -> db  tcp/5432  182 kB/s
    db (workload, healthy)
```

### Live events

`/topology/events` takes the same `lens`, `parent`, `depth`, and `expand`, and
streams:

```text
event: snapshot   data: the full /topology response, as above
event: patch      data: { revision, previous_revision,
                          nodes: { upsert, remove },
                          edges: { upsert, remove } }
event: heartbeat  data: { revision }       every 15 s
```

A patch whose `previous_revision` is not the last revision the client saw
means it missed one; it reloads the snapshot. A new `lens`, `parent`,
`depth`, or `expand` set is a new subscription. The stream closes when the access token
expires; the client reconnects with a fresh one.

## Nodes and edges

| Method | Path                         | Role   | Returns                 |
|--------|------------------------------|--------|-------------------------|
| GET    | `/nodes`                     | viewer | paged list              |
| GET    | `/nodes/{id}`                | viewer | detail                  |
| PATCH  | `/nodes/{id}/overrides`      | editor | merged override fields  |
| GET    | `/edges/{id}`                | viewer | detail                  |
| PATCH  | `/edges/{id}/overrides`      | editor | merged override fields  |

- `GET /nodes` filters by `type`, `parent`, `match` (name or key), `key`,
  `first_seen_after` (the "new nodes" list), and `archived`.
- Detail returns the discovered row, its `overrides` separately, live status
  and rates, firing alerts, placements or host pairs, and connected edges,
  plus sparklines over `range` (default 1 h) from the metrics database.
- Override fields, v1alpha1:

```text
node   display_name, icon, layout_direction (network and group nodes:
       right, down, left, up)
edge   display_name
```

- `icon` is a [dashboard-icons](https://github.com/homarr-labs/dashboard-icons)
  name, such as `postgres`, served from jsDelivr
  (`https://cdn.jsdelivr.net/gh/homarr-labs/dashboard-icons/svg/<name>.svg`),
  or any `https://` URL. The CDN base is a server setting, so offline
  installs can point it at a mirror. ArcFlow hosts no icons.

## Datasources

| Method        | Path                       | Role  |
|---------------|----------------------------|-------|
| GET           | `/datasources`             | admin |
| GET           | `/datasources/{id}`        | admin |
| POST          | `/datasources`             | admin |
| PATCH, DELETE | `/datasources/{id}`        | admin |
| POST          | `/datasources/test`        | admin |
| POST          | `/datasources/{id}/test`   | admin |

- Secret fields (password, bearer token, client key) are write-only: the
  response shows only `{ "set": true, "updated_at": ... }`.
- `GET /datasources/{id}` includes the live poll status from memory: last
  success, last error, and series counts.
- `/datasources/test` checks an unsaved form; `/datasources/{id}/test` checks
  a saved one.

## Other

| Method | Path                    | Role   |
|--------|-------------------------|--------|
| GET    | `/config`               | none   |
| GET    | `/whoami`               | viewer |
| GET    | `/audit`                | admin  |
| GET    | `/api/openapi.json`     | viewer |
| GET    | `/healthz`, `/readyz`   | none   |

- `/config` gives the web app what it needs before sign-in: the OIDC issuer,
  client ID, and scopes, and the icon CDN base. It holds nothing secret.
- `/whoami` returns the token's subject, name, and role.
- `/audit` is paged and filters by `actor_id`, `action`, `target_type`, and
  `target_id`.
- The health routes sit outside the versioned path and need no token.
