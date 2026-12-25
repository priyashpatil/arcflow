# Exporter

`arcflow-exporter` runs on every host, or as a DaemonSet on Kubernetes, and
publishes what that host listens on and connects to as Prometheus metrics.
The user's Prometheus or VictoriaMetrics scrapes it; ArcFlow never talks to it.

```diagram
╭──────────────────────────╮
│ kernel                   │  sockets, tcp_info, conntrack,
│ /proc, netlink           │  local addresses
╰────────────┬─────────────╯
             │ sampled every 5 s, accumulated in memory
             ▼
╭──────────────────────────╮     ╭──────────────────────────╮
│ collectors               │────▶│ workload resolver        │
│ listeners, connections,  │ pid │ process ▶ container,     │
│ addresses, port mappings │     │ systemd unit, k8s owner  │
╰────────────┬─────────────╯     ╰────────────┬─────────────╯
             │                                │ Docker API (read-only),
             │                                │ cgroups, Kubernetes API
             ▼                                ▼
╭─────────────────────────────────────────────────────────╮
│ metric registry (contract v1alpha1)                     │◀── DNS names
│ aggregates per workload and peer, bounds cardinality    │    (resolved)
╰────────────────────────────┬────────────────────────────╯
                             │ GET /metrics
                             ▼
                   Prometheus / VictoriaMetrics
```

## Parts

- **Entry point** (`cmd/arcflow-exporter`): flags, privilege mode, HTTP
  server for `/metrics` only.
- **Collectors** (`internal/exporter/collect`): a background sampler that
  reads local addresses, listening sockets, established sockets with byte
  counters, and conntrack entries every 5 s; a scrape only reads what it has
  accumulated.
- **Workload resolver** (`internal/exporter/workload`): maps a socket's
  process to a stable workload name and group: Compose project and service,
  container name, systemd unit, Kubernetes owner, or executable; resolves
  peers on this host, loopback included, and Kubernetes pod and Service IPs
  through a read-only watch, to workload keys; lists the enabled systemd
  timers and the services they start, and the units and containers with
  a process, once a minute.
- **Port mappings** (`internal/exporter/ports`): reads Docker published ports
  and conntrack translations so a peer's `host:port` resolves to the right
  container; a mapped port replaces its `docker-proxy` listener.
- **Publishing filters** (`internal/exporter/filter`): the operator's
  include and exclude flags for collectors, addresses, interfaces, workloads,
  and ports; applied before the registry, so filtered data never leaves the
  process.
- **DNS names** (`internal/exporter/dns`): optional; follows
  systemd-resolved's Monitor and keeps a bounded map of public addresses to
  the names the host looked them up by.
- **Registry** (`internal/exporter/registry`): turns collector output into
  metrics defined by the contract, labelling outbound public peers with
  their domain.
- **Metric contract** (`pkg/contract`): metric names, labels, and the contract
  version, shared with the server.

## Rules every change keeps

- Reports facts about its own host's sockets; it may name a peer through the
  Kubernetes API, but never links hosts itself and never contacts ArcFlow or
  other exporters.
- Serves only `/metrics`; never executes commands or accepts input.
- Workload names stay stable across restarts, redeploys, and scaling; never a
  container ID, pod name, or PID.
- Aggregates by workload and peer `ip:port`, never by connection or ephemeral
  port; public addresses collapse to `public` unless the operator keeps
  outbound ones with a flag, and `--peer.fold` groups inbound clients into
  a named peer.
- The host decides what it publishes: filters are flags on the exporter, a
  filtered item never appears in any metric or log, and an exclude always
  wins over an include. The server cannot widen them.
- Publishes its contract version in `arcflow_exporter_info`; metric names
  carry no version.
- Every metric and label comes from `pkg/contract`; a change to them is a
  contract change.
- Needs only `CAP_SYS_ADMIN`, `CAP_SYS_PTRACE`, `CAP_DAC_READ_SEARCH`, and
  `CAP_NET_ADMIN`, never root, plus optional read access to the container
  runtime; its own namespace is read without entering it, so it works
  without `CAP_SYS_ADMIN`. A collector needing more updates `missingCaps`
  and `docs/exporter.md`.
- On Kubernetes, the pod and Service watch is the exporter's only API-server
  load; it uses shared informers, and the lab measures it at fleet size.
