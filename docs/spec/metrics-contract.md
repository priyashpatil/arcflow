# Exporter metric contract, v1alpha1

The metrics `arcflow-exporter` publishes and the ArcFlow server decodes. The
user's Prometheus or VictoriaMetrics scrapes them; ArcFlow reads them through
PromQL. Any change to a name, label, or meaning is a contract change.

The exporter reports facts about its own host, resolving peers to workload
keys where it can. The server links hosts: an outbound connection's peer
becomes the node that owns that address and port.

## Metrics

Every series also carries `host` and `network`; they are left out below.

```text
# exporter
arcflow_exporter_info{contract, version, mode}                       1
arcflow_exporter_series                                              gauge
arcflow_exporter_collect_errors_total{collector}                     counter
arcflow_exporter_truncated_total{collector}                          counter
arcflow_exporter_filtered_total{collector}                           counter
arcflow_exporter_last_sample_timestamp_seconds                       gauge

# host and workloads
arcflow_host_address{interface, address, scope, prefix}              1
arcflow_workload_info{workload, kind, group, role, name, image}      1
arcflow_workload_trigger{workload, kind, name}                       1
arcflow_workload_running{workload}                                   1

# TCP and UDP
arcflow_listener{workload, proto, address, port, netns}              1
arcflow_connections{workload, proto, direction, peer, peer_host,
                    peer_domain, port}                               gauge
arcflow_connection_bytes_total{workload, proto, direction, peer,
                               peer_host, peer_domain, port, flow}   counter
arcflow_port_mapping{proto, host_address, host_port, workload,
                     container_port}                                 1
arcflow_peer_name{peer, peer_domain, name}                           1

# Unix sockets (both ends on this host)
arcflow_unix_listener{workload, path}                                1
arcflow_unix_connections{workload, peer, path}                       gauge

# L7 requests, eBPF mode only; defined now, emitted later
arcflow_requests_total{workload, direction, peer, port, protocol,
                       status_class}                                 counter
arcflow_request_duration_seconds{workload, direction, peer, port,
                                 protocol}                           histogram
```

`1` marks info-style gauges whose value is always 1. `network` is constant
per exporter, so carrying it everywhere adds no series.

| Metric                    | Lowest mode |
|---------------------------|-------------|
| everything above but L7   | standard    |
| requests, durations       | ebpf        |

## Labels

- **host**: the exporter's host name, from its flag or the hostname.
- **network**: scopes keys and links; set by `--network`, defaulting to the
  Kubernetes cluster name, else `default`. Give each environment its own.
- **contract**: `v1alpha1`. Metric names carry no version.
- **mode**: `standard` (root or capabilities plus read-only container runtime
  access; reads every network namespace, names workloads, reads conntrack) or
  `ebpf`. An unprivileged mode is not part of v1alpha1: without privileges
  sockets cannot be tied to the processes that own them.
- **scope**: `host` for loopback and Docker bridge addresses, which never
  link across hosts; `network` for addresses other hosts can reach.
- **prefix**: the subnet an address is on, from its interface's netmask,
  such as `10.0.0.0/20`; empty when unknown, as from exporters before
  v0.1.31.
- **workload**: the workload key; see below.
- **kind**: how the workload was identified: `compose`, `k8s`, `container`,
  `systemd`, `process`. On `arcflow_workload_trigger`, what starts the
  workload on a schedule: `timer`, an enabled systemd timer, whose `name` is
  the timer unit and whose `workload` is the service it starts. The series
  stays while the timer is enabled, whether or not the service is running.
- **workload** on `arcflow_workload_running`: a systemd unit or container
  with at least one process on the host, whether or not it holds sockets.
  Plain `process` workloads are not listed.
- **group**: the application the workload belongs to: the
  `app.kubernetes.io/part-of` label on the pod or container, else the Compose
  project, else the Kubernetes namespace, else empty.
- **role**: the workload's part in that application, such as `database` or
  `frontend`: the `app.kubernetes.io/component` label, else empty.
- **image**: the image of the oldest running instance, so it does not flip
  during a rolling deploy.
- **netns**: `host` when the listener is in the host's network namespace,
  `private` when it is in a container's or pod's own. Only `host` listeners
  are reachable on the host's addresses.
- **proto**: `tcp` or `udp`.
- **direction**: `inbound` or `outbound`; `forwarded` for flows a host
  routes from folded clients to another host, whose `workload` is the
  client group, such as `clients/vpn-clients`, and whose `peer` and `port`
  are the real destination.
- **port**: always the listening side's port: the local port for a listener
  or an inbound connection, the peer's port for an outbound one.
- **peer**: the other end, in one of five forms:
  - a workload key, when the exporter can resolve it: any address on this
    host, loopback included, resolves to the local listener's workload;
    Kubernetes pod and Service IPs resolve through a read-only watch of pods
    and Services; Unix peers always resolve.
  - a private IP address.
  - `public`, for any unicast address outside private ranges, inbound or
    outbound.
    `--peer.public-addresses` keeps outbound public addresses instead.
  - a public network, `/24` for IPv4 and `/48` for IPv6, such as
    `52.219.64.0/24`, for an outbound public address when
    `--peer.public-prefixes` is set, which wins over
    `--peer.public-addresses`. It is masked and written as IPv4 for an
    IPv4-mapped address.
  - `clients/<name>`, for inbound clients that a `--peer.fold` rule groups;
    their addresses are never published.
- **peer_host**: the host a workload-key peer runs on, when the exporter
  knows it (Kubernetes `nodeName`, this host); empty otherwise.
- **peer_domain**: with `--collector.dns`, the registrable domain (the
  public suffix plus one label) of the name this host last looked an
  outbound public peer up by, such as `amazonaws.com`; absent otherwise.
  Connections to one `peer` value split into a series per domain.
- **name**: on `arcflow_workload_trigger`, the trigger's own name, such as
  `logrotate.timer`. On `arcflow_peer_name`, a full name looked up for a peer and
  domain, such as `s3.ap-south-1.amazonaws.com`; at most 100 per host, each
  kept for an hour after its last use.
- **flow**: `sent` or `received`.
- **protocol**: L7 protocol, such as `http`, `grpc`, `postgres`, `redis`.
- **status_class**: `1xx` to `5xx` for HTTP and gRPC; `ok` or `error` for
  others.
- **collector**: the exporter component a health counter is about.

## Labels Prometheus adds

The scrape adds `job` and `instance`, plus whatever the user's
service-discovery relabeling copies from EC2, Azure, GCE, Hetzner, Consul,
Nomad, `file_sd`, or static configs, such as `site`, `env`, or `rack`. The
server stores them as host attributes; the exporter never sets them.

Targets without an exporter still count: an `up{job, instance}` target whose
address an unresolved peer connects to becomes a device instead of an
anonymous external.

## Publishing filters

Flags on the exporter decide what it may publish, in the style of
`node_exporter`. A filtered socket, address, or workload is dropped before
aggregation: it appears in no metric, label, or log, and only its count shows
in `arcflow_exporter_filtered_total`.

```text
--collector.<name> / --no-collector.<name>   tcp, udp, unix, conntrack;
                                             dns, off by default
--network=<name>                             the network label
--peer.public-addresses                      keep outbound public IPs
--peer.public-prefixes                       keep them as their /24 or /48
--peer.fold=<name>=<cidr|interface:NAME|port:PORT>,...
                                             group inbound clients; repeatable
--filter.address-include=<cidr>,...          local and peer addresses
--filter.address-exclude=<cidr>,...
--filter.interface-include=<regex>
--filter.interface-exclude=<regex>
--filter.workload-include=<regex>            matched against the workload
--filter.workload-exclude=<regex>            key, so k8s/<namespace>/ works
                                             as a namespace filter
--filter.port-exclude=<port|range>,...       listening port; default 53
```

- An empty include means everything; an exclude always wins.
- DNS (port 53) is excluded by default, because every workload talks to the
  resolver; `--filter.port-exclude=` with no value shows it. Docker's
  embedded resolver (`127.0.0.11`) counts as port 53 whatever port it binds.
- A connection is dropped when either end is filtered, so an excluded network
  shows up nowhere, not even as a peer.
- Folded clients skip the address filters, since no address is published.
- Filters apply before the series caps, so filtered data never counts
  against them.

## Workload keys

```text
compose/<project>/<service>              fleet-wide within a network
k8s/<namespace>/<owner-kind>/<owner>     fleet-wide within a network
container/<host>/<name>                  per host
systemd/<host>/<unit>                    per host
process/<host>/<executable>              per host
```

A fleet-wide key seen on several hosts is one workload with several
instances, so unrelated hosts running the same Compose project and service
name also merge into one. Keys stay stable across restarts, redeploys, and
scaling.

## Sources

- TCP sockets and byte counters: kernel socket tables and `tcp_info`, read in
  every network namespace.
- UDP flows, and with `--peer.fold` the TCP flows a host forwards:
  conntrack. Byte counts need conntrack accounting (`nf_conntrack_acct`);
  without it, these links show flows only.
- Address translation (Docker published ports, Kubernetes Service IPs):
  conntrack and the container runtime; `peer` is the real destination when
  known. A port mapping replaces the `docker-proxy` listener on that port.
- Unix sockets: the kernel's peer information; no byte counters exist, so
  these links show connection counts only.
- Triggers: the `timers.target.wants` links in systemd's unit directories
  under `--path.rootfs`, and each timer's `Unit=`, read once a minute.
- Running workloads: every PID's cgroup under `--path.procfs`, resolved as
  for sockets, read once a minute.
- Peer domains: systemd-resolved's Monitor, its cache and the results of
  later lookups, through `--collector.dns.socket`.
- L7: eBPF, later.

## Collection

- A background sampler reads live TCP sockets and conntrack UDP flows every
  5 s and adds their byte counts' growth to in-memory counters; a scrape only
  reads them. Bytes a TCP connection moves after the last sample that saw it
  are not counted, so a connection that opens and closes between samples
  counts nothing.
- `arcflow_exporter_last_sample_timestamp_seconds` is the Unix time the
  last sample completed, 0 before the first.
- Counters never reset while the exporter runs, so several scrapers read the
  same values.

## Cardinality rules

- Labels hold stable values only: never pod IPs, container IDs, PIDs,
  ephemeral ports, or public addresses (unless `--peer.public-addresses`
  or `--peer.public-prefixes`).
- Connections aggregate per workload, peer, and port, never per connection.
- At most 2,000 series per host and 100 peers per workload by default. Above
  a cap, half the series are kept for connections, whose lowest-traffic
  peers are dropped first; of the other series, those of `process` workloads
  are dropped first, and workloads absent for 3 samples are forgotten.
  Dropped series are counted in `arcflow_exporter_truncated_total`; a
  dropped peer returns only when it outranks a kept one by 20%, so
  membership does not flap.
- `arcflow_request_duration_seconds` uses six fixed buckets: 5 ms, 25 ms,
  100 ms, 250 ms, 1 s, 5 s.
- Recommended scrape interval: 30 s.

## Cost at the defaults

About 30 workloads per host, 5 peers each, 30 s scrape, 30 days retention.
Estimates; the lab will measure them.

| Fleet     | Active series | Prometheus disk |
|-----------|---------------|-----------------|
| 1 host    | ~500          | ~45 MB          |
| 50 hosts  | ~25,000       | ~2 GB           |
| 300 hosts | ~150,000      | ~13 GB          |
| 300, cap  | 600,000 max   | ~50 GB max      |

## Versioning

- `v1alpha1` may change in any release.
- `v1beta1` stays served for a stated window after deprecation.
- `v1` never removes a metric or label within a major version.
- The server reads `contract` per host, so fleets can upgrade gradually.
