# Server

`arcflow` is one Go binary. It polls the metrics database, stores the
topology it discovers as node and edge rows, and serves the live map to the
web app and API clients. Auth and secrets are covered in
[security.md](security.md).

```diagram
 Prometheus / VictoriaMetrics
        ▲ PromQL (instant and range queries)
        │
╭───────┴──────────╮  series  ╭──────────────────╮  rows   ╭──────────────────╮
│ pollers          │─────────▶│ topology decode  │────────▶│ topology store   │
│ structure: 2 min │          │ per contract     │         │ upsert by key,   │
│ live: 30 s       │          │ version          │         │ link in SQL      │
╰────────┬─────────╯          ╰──────────────────╯         ╰────────┬─────────╯
         │ traffic, up, ALERTS                                      │ sqlc
         ▼                                                          ▼
╭──────────────────╮  reads   ╭──────────────────╮           PostgreSQL
│ view builder     │◀─────────│ nodes, edges,    │◀─────────────────╯
│ grouping, rollup │          │ overrides        │
│ status, stale    │          ╰────────▲─────────╯
╰────────┬─────────╯                   │ overrides
         │ deltas                      │
         ▼                    ╭────────┴─────────╮
╭──────────────────╮          │ REST API         │◀──── web app, scripts,
│ live hub, SSE    │─────────▶│ /api/v1alpha1    │      agents
╰──────────────────╯          ╰──────────────────╯
```

## Parts

- **Entry point** (`cmd/arcflow`): config from the environment, migrations
  on start, pollers, the HTTP server, the embedded web app, and an
  `arcflow healthcheck` subcommand for container health checks.
- **Datasource file** (`internal/provision`): on start, makes the
  datasources `ARCFLOW_DATASOURCES_FILE` set match it, in one transaction.
- **Pollers** (`internal/poll`): one scheduler per datasource. Structure
  queries (exporter info, addresses, workloads, listeners, port mappings,
  connections, `up`) run every structure interval, default 2 minutes. Live
  queries (traffic, `up`, `ALERTS`) run every datasource poll interval,
  default 30 s. Range queries for replay run on demand.
- **Datasource client** (`internal/promql`): PromQL over HTTP to Prometheus,
  VictoriaMetrics, or any compatible API.
- **Topology decode** (`internal/topology`): decodes exporter series per
  contract version into nodes with their endpoints, placements, and
  outbound connections.
- **Topology store** (`internal/topology/store`): upserts nodes by key,
  writing only changes; links connections to edges in one SQL query, one
  branch per peer form; public peers share one external per domain they
  were looked up by (one on its own organization's published range joins
  that range's), else per published range, else the network's `Internet`;
  a private peer no node owns is a device in its network; inbound clients
  from outside, and those a gateway forwards, join one clients node per
  kind (Internet, VPN, or a fold name); archives what has gone unseen,
  except a workload reported running or started by a reported timer.
- **IP ranges** (`internal/ipranges`): providers' published IP ranges,
  downloaded daily or read from `ARCFLOW_IP_RANGES_DIR`, which name public
  peers, such as "AWS S3 ap-south-1"; loaded on the first public peer.
- **View builder** (`internal/view`): builds one topology response: a
  node's children in a lens, expanded to the requested depth, with
  overrides, live status, traffic, and alerts applied; sums edges between
  frames, ends outgoing links at stubs, marks stale nodes, and renders it as
  text.
- **Live hub** (`internal/live`): keeps a global change counter and streams
  each subscriber the changes to its own lens, parent, and depth.
- **REST API** (`internal/api`): versioned endpoints on huma v2 with its
  `net/http` ServeMux adapter; huma generates the OpenAPI 3.1 document at
  `/api/openapi.json` from the handlers' Go types; see
  [../spec/api.md](../spec/api.md).
- **Database** (`internal/db`): PostgreSQL migrations and sqlc queries.
- **Container image** (`Dockerfile`): one image, built in three stages: Node
  builds `web/`, Go builds a static binary that embeds `web/dist`, and the
  runtime is `distroless/static:nonroot` with only that binary; amd64 and
  arm64. The exporter ships as its own image.

## Rules every change keeps

- Each poll runs a fixed set of queries, independent of host count, all at
  one evaluation time; one poll feeds every subscriber.
- Structure queries return one row per series, so they run on the slow
  interval. Live queries stay small: outbound traffic only, flows summed,
  idle links dropped, and duplicates from paired scrapers taken once (`max`)
  before summing.
- Discovery alone writes nodes, edges, and placements; an edge's direction is
  what the exporter observed, client to server, and the API cannot change it.
  A server's inbound series adds an edge only when its client has no exporter.
- A key is built only from discovered values, so a node or edge seen again
  after archiving keeps its key and ID; each endpoint has exactly one owner.
- The API never changes or deletes a datasource the file set.
- Row IDs are UUIDv7; enum-like columns are `text` with a `CHECK`; who did
  something is the token's `sub` as `text`, with no foreign key.
- Topology writes from every datasource run one at a time, so shared keys
  never deadlock.
- Users change only presentation fields on nodes and edges (display name,
  icon, and any later ones the override structs add), stored apart from the
  discovered rows; discovery never overwrites them, and no override field can
  change structure. An override is keyed by its target's key, so it outlives
  archiving; a new field is a Go struct change with no migration.
- A datasource and its secrets are created, replaced, and deleted in one
  transaction.
- Topology lives in PostgreSQL and is linked there: one row per key, however
  many exporters or datasources report it. Only live status, traffic rates,
  and alert state stay in memory.
- A partial or failed poll changes nothing it did not see; rows only leave
  the map through time-based archiving.
- Status, worst first: `down` (a firing alert with `severity="critical"`),
  `degraded` (any other firing alert; `severity="none"` alerts such as
  Watchdog are ignored), `stale` (its exporter target is
  `up == 0`, no data for 3 live polls, or, on a workload's own card,
  discovery hasn't reported it, running or with sockets, for 10 minutes
  and no timer that starts it is reported), else `healthy`.
- A firing alert goes on the node its own labels name: `workload` (with
  `network`, or unique across networks); Kubernetes `namespace` plus
  `deployment`, `statefulset`, or `daemonset`, which build the workload key;
  else `instance` or `host`, matched to a host or device by address or name
  only, never to the workload on the scrape port. A match must be unique, or
  the alert shows at network level. Users never label alerts for ArcFlow.
- A group's status is the worst of its members; links between groups sum
  their traffic.
- The API is the only way in; the web app gets no private endpoints.
- The OpenAPI document is generated from Go types, never written by hand; the
  web app's client is generated from it.
- Every list endpoint uses keyset cursor pagination (`cursor`, `limit`,
  `next_cursor`) with a capped `limit`; no `OFFSET`, no unbounded lists.
- Responses stay bounded without pagination only where the design bounds
  them: a topology response is one lens and parent, at most 3 levels deep
  and 500 nodes, and replay is capped in frames and points.
- The server never computes or stores node positions; it sends structure and
  a layout direction, and the client lays them out.
- Errors are RFC 9457 problem details with a stable `type`.
- The container needs only the database URL and OIDC settings to start; it
  runs as non-root and holds no state of its own. Settings it needs before it
  can read or decrypt the database come from the environment, never from it.
