# REST API, v1alpha1

The API the web app, scripts, and agents use. Every route is under
`/api/v1alpha1` except health and the OpenAPI document. The OpenAPI 3.1
document is the contract for routes and fields: a running server
serves it at `/api/openapi.json`, and `arcflow openapi` prints it. This page
covers only what the document cannot say.

## Conventions

- Auth: `Authorization: Bearer <JWT>` from the configured identity provider;
  the role comes from the token's role claim. See
  [../architecture/security.md](../architecture/security.md).
- Roles: `viewer` reads, `editor` also edits overrides, `admin` also manages
  datasources and secrets and reads the audit log.
- Without a token: `/healthz`, `/readyz`, the web app, and `/config`, which
  gives the web app its OIDC issuer, client ID, scopes, and icon CDN base.
- JSON field names are `snake_case`.
- Errors are RFC 9457 problem details (`application/problem+json`) with a
  stable `type`.
- Lists use keyset pagination: `cursor` and `limit` in, `items` and
  `next_cursor` out; `limit` is capped; no `OFFSET`.
- Edits to overrides are JSON Merge Patch (`application/merge-patch+json`):
  send only the fields to change, `null` removes one.
- Secret fields are write-only: responses show only whether they are set and
  when they changed.

## Topology

`GET /topology` is a read-only resource: the stored nodes and edges under one
node, with overrides, live status, and traffic applied.
`GET /topology/events` streams it live, and `GET /topology/frames` returns
past snapshots over a window. A lens picks which tree over the same stored
rows they follow:

```text
lens     level 0     level 1                level 2      level 3
service  networks ▶  groups, hosts,      ▶  workloads ▶  hosts each
                     devices, externals                  runs on
host     networks ▶  hosts, devices,     ▶  workloads
                     externals
architecture  networks ▶  one card per group, service, gateway, device
                          and external, each with a role, no deeper level
```

In the service lens a group holds its workloads and a host holds the per-host
workloads that have no group. The architecture lens gives one link per pair of
cards and marks a link `hidden` when all its ports are plumbing
(`ARCFLOW_HIDDEN_PORTS`), it reaches an exporter or agent, or either end is
part of the monitoring stack (scrapers, stores, dashboards and the proxies and
MCP servers in front of them) unless clients start it, and a card `plumbing`
when all its links are hidden.
Same-named workloads without a group share one card across hosts; OS units,
tools and cards without links are left out; a host gets a card only as a
gateway forwarding clients' traffic. A card's status and alerts include its
hosts'.

Query parameters, shared by all three routes:

- `lens`: `service` (default), `host`, or `architecture`.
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

- `id`, `parent_id`, `source`, and `target` are view IDs, unique within the
  response, because one stored node can appear under several frames (a host
  under each workload it runs). `node_id` and `edge_ids` point at the stored
  rows. A view ID is derived from the path, so it is stable across snapshots
  and patches.
- `name` and `icon_url` already include overrides; the discovered values are
  on the node detail. Without an icon override, the server guesses a
  dashboard-icons name from the image or unit name. A workload's `category`
  (database, proxy, exporter, system) picks the generic shape the client
  shows when there is no icon or the URL fails.
- There is one response edge per ordered pair of response nodes: the stored
  edges between them, or, between frames, beneath them (`aggregate: true`),
  with their ports listed and their traffic summed. In the host lens, edges
  come from the host pairs that carry them. Clients' traffic a gateway
  forwards runs through it instead, as two more edges with
  `forwarded: true`: clients to gateway, and gateway to destination.
- A link that leaves `parent` ends at a stub (`type: "stub"`) for the
  outside end's ancestor that sits beside `parent`, or for its network when
  it crosses networks, so the canvas shows where traffic goes without
  loading it.
- `layout.direction` is the `parent` node's `layout_direction` override, or
  the server's configured default at the root.
- `revision` is the server's global change counter when the response was
  built.
- `alerts` lists the firing alerts within `parent`, most severe first: each
  alert on a node under it with `node_id` and the `path` of stored nodes to
  open in place to reach it, and, when `parent` is a network or the root,
  the alerts that name no node. A node's `alert_count` and `alert_severity`
  count the alerts on it, and inside it while it is collapsed.
  `GET /alerts` lists every firing alert with its annotations.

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
event: snapshot   data: the full /topology response
event: patch      data: { revision, previous_revision,
                          nodes: { upsert, remove },
                          edges: { upsert, remove } }
event: heartbeat  data: { revision }       every 15 s
```

A patch whose `previous_revision` is not the last revision the client saw
means it missed one; it reloads the snapshot. A new `lens`, `parent`,
`depth`, or `expand` set is a new subscription. The stream closes when the
access token expires; the client reconnects with a fresh one.

## Overrides

- `icon` is a [dashboard-icons](https://github.com/homarr-labs/dashboard-icons)
  name, such as `postgres`, served from the icon CDN, or any `https://` URL.
  The CDN base is a server setting, so offline installs can point it at a
  mirror. ArcFlow hosts no icons.
- Unknown override fields are rejected, and no field can change structure:
  type, parent, ends, direction, protocol, or port.
