# ArcFlow architecture

ArcFlow draws a live map of a system's services and the traffic between them.
It reads everything from the user's Prometheus-compatible metrics database and
stores only its own map state; people use it through the web app or the API.

```diagram
 each host / k8s node             user's metrics stack
╭──────────────────────╮ scrape  ╭──────────────────────────────╮
│ arcflow-exporter     │◀━━━━━━━━│ Prometheus / VictoriaMetrics │
╰──────────────────────╯         │ + alert rules (ALERTS series)│
                                 ╰──────────────┬───────────────╯
                                                │ PromQL, pull only
                                                ▼
╭──────────────────╮   SQL    ╭──────────────────────────────╮
│ PostgreSQL       │◀────────▶│ ArcFlow server               │
│ (map state only) │          │ pollers, live view, REST,    │
╰──────────────────╯          │ SSE, auth, secrets           │
╭──────────────────╮  JWKS    │                              │
│ identity provider│◀─────────│                              │
╰──────────────────╯          │                              │
╭──────────────────╮ Transit  │                              │
│ OpenBao, optional│◀─────────│                              │
╰──────────────────╯          ╰───────┬──────────────┬───────╯
                                      │              │
                            REST + SSE│              │REST, bearer JWT
                                      ▼              ▼
                               ╭──────────────╮ ╭──────────────────╮
                               │ web app      │ │ scripts, agents  │
                               ╰──────────────╯ ╰──────────────────╯
```

## Parts

- **Exporter** (`cmd/arcflow-exporter`): publishes each host's listeners,
  connections, and workloads as metrics; see [exporter.md](exporter.md).
- **Server** (`cmd/arcflow`): polls the metrics database, builds the live map,
  and serves the API and SSE; see [server.md](server.md) and
  [../spec/api.md](../spec/api.md).
- **Security** (`internal/auth`, `internal/secrets`): token verification,
  roles, and encrypted credentials; see [security.md](security.md).
- **Web app** (`web/`): the live map and settings; see [web.md](web.md).
- **Metric contract** (`pkg/contract`): the versioned metric names and labels
  shared by the exporter and the server; see
  [../spec/metrics-contract.md](../spec/metrics-contract.md).
- **PostgreSQL**: ArcFlow's own state: the discovered nodes and edges, users'
  overrides, datasources, secrets, and audit events; see
  [../spec/database.md](../spec/database.md).
- **Metrics database**: the user's Prometheus or VictoriaMetrics; holds every
  metric and the `ALERTS` series its alert rules write.
- **Identity provider**: required, one of Zitadel, Authentik, or Keycloak, run
  by the user; signs in people and service accounts and issues the JWTs
  ArcFlow verifies.
- **OpenBao**: optional key provider that wraps data keys through Transit.
- **Scripts and agents**: any REST client with an access token from the
  identity provider.
- **Lab** (`lab/`): a simulator that plays any network into a local metrics
  database, for development and testing; see [lab.md](lab.md).

## Rules every change keeps

- Pull-only: ArcFlow reads topology, metrics, and alert state through PromQL;
  nothing pushes data into it.
- ArcFlow never stores metrics and never evaluates alert rules.
- The exporter never contacts ArcFlow; the server reaches hosts only through
  the metrics database.
- Discovery owns the topology: nodes, edges, and their direction come only
  from observed data. Users change only presentation fields on nodes and
  edges, such as a display name or icon.
- What leaves a host is decided on that host, by the exporter's publishing
  filters; the server has no rules of its own to hide or add topology.
- The metric contract and the REST API are versioned
  `v1alpha1`, `v1beta1`, `v1`; alpha may break, beta and v1 follow a
  deprecation window.
- One server instance and one PostgreSQL database.
