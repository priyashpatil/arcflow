# Run the exporter

`arcflow-exporter` runs on each Linux host you want on the map and publishes
what the host listens on and connects to as Prometheus metrics. Your
Prometheus or VictoriaMetrics scrapes it; ArcFlow reads the result. How it
works is in [architecture/exporter.md](architecture/exporter.md).

## Before you start

- A Linux host, amd64 or arm64.
- Four capabilities, which root has: `CAP_SYS_ADMIN` to enter network
  namespaces, `CAP_SYS_PTRACE` and `CAP_DAC_READ_SEARCH` to find which
  process owns each socket, and `CAP_NET_ADMIN` for conntrack's flows,
  whose bytes need `net.netfilter.nf_conntrack_acct=1`.
  Both setups below give it only these, not root, but together they are
  close to root: weigh them per host. Without `CAP_SYS_ADMIN` it reads only
  its own namespace, the host's when it runs as the unit or with
  `--network host`, and skips containers that have their own; prefer that
  on sensitive hosts.
- A private address on the host that your metrics server can reach on port
  `9810`. The metrics are plain, unauthenticated HTTP and describe the
  host's network, so bind them there, not to every interface; the exporter
  warns at start when it serves them on every interface without
  `--web.config.file`.
- A network name for the host, such as `prod` or `office`. Hosts with the
  same `--network` are drawn together.

## Run it with Docker

1. Optionally, check that the image was built by ArcFlow's release
   workflow, with the GitHub CLI:

   ```sh
   gh attestation verify oci://ghcr.io/priyashpatil/arcflow-exporter:0.1 --repo priyashpatil/arcflow
   ```

2. Start the container on the host, with the host's private address in
   place of `10.0.0.5`:

   ```sh
   docker run -d --name arcflow-exporter --restart unless-stopped \
     --pid host --network host --cgroupns host \
     --cap-drop ALL --cap-add SYS_ADMIN --cap-add SYS_PTRACE \
     --cap-add DAC_READ_SEARCH --cap-add NET_ADMIN \
     --read-only --security-opt no-new-privileges \
     -v /var/run/docker.sock:/var/run/docker.sock:ro \
     ghcr.io/priyashpatil/arcflow-exporter:0.1 \
     --network=prod --web.listen-address=10.0.0.5:9810
   ```

   The Docker socket names containers by their Compose service or name;
   without it they show as processes. Access to it is root-equivalent, even
   read-only, so leave the mount out where that matters more than names.

Check: the exporter reports itself, and its log has no `Missing
capabilities` warning.

```sh
curl -fsS 10.0.0.5:9810/metrics | grep arcflow_exporter_info
docker logs arcflow-exporter 2>&1 | grep -c 'Missing capabilities'
```

## Or run the binary with systemd

1. Download a release's binary for the host and check it against the
   release's checksums; pick the version from the
   [releases](https://github.com/priyashpatil/arcflow/releases). The
   `gh attestation verify` line, which needs the GitHub CLI, also proves
   ArcFlow's release workflow built it:

   ```sh
   VERSION=v0.1.32
   case $(uname -m) in x86_64) ARCH=amd64 ;; aarch64) ARCH=arm64 ;; esac
   URL=https://github.com/priyashpatil/arcflow/releases/download/$VERSION
   curl -fsSLO "$URL/arcflow-exporter-linux-$ARCH"
   curl -fsSLO "$URL/SHA256SUMS"
   sha256sum --check --ignore-missing SHA256SUMS
   gh attestation verify "arcflow-exporter-linux-$ARCH" --repo priyashpatil/arcflow
   sudo install -m 755 "arcflow-exporter-linux-$ARCH" /usr/local/bin/arcflow-exporter
   ```

2. Save this as `/etc/systemd/system/arcflow-exporter.service`, with the
   host's private address. It runs as an unprivileged user that systemd
   creates, with only the four capabilities:

   ```ini
   [Unit]
   Description=ArcFlow exporter
   Wants=network-online.target
   After=network-online.target

   [Service]
   ExecStart=/usr/local/bin/arcflow-exporter --network=prod --web.listen-address=10.0.0.5:9810
   Restart=always
   DynamicUser=yes
   AmbientCapabilities=CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH CAP_NET_ADMIN
   CapabilityBoundingSet=CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_DAC_READ_SEARCH CAP_NET_ADMIN
   NoNewPrivileges=yes
   ProtectSystem=strict
   ProtectHome=yes
   PrivateDevices=yes
   ProtectKernelTunables=yes
   ProtectKernelModules=yes
   ProtectKernelLogs=yes
   ProtectControlGroups=yes
   ProtectClock=yes
   RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
   RestrictNamespaces=net
   RestrictRealtime=yes
   RestrictSUIDSGID=yes
   LockPersonality=yes
   MemoryDenyWriteExecute=yes
   SystemCallArchitectures=native
   MemoryMax=256M
   TasksMax=256

   [Install]
   WantedBy=multi-user.target
   ```

   It names containers only if it can read the Docker socket; to allow
   that, add `SupplementaryGroups=docker`, which is root-equivalent.

3. Start it:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now arcflow-exporter
   ```

Check: the same `curl` as above prints `arcflow_exporter_info`, and
`journalctl -u arcflow-exporter` has no `Missing capabilities` warning.

## Scrape it

1. Add the hosts to your Prometheus `scrape_configs`, or to the file
   VictoriaMetrics reads with `-promscrape.config`:

   ```yaml
   scrape_configs:
     - job_name: arcflow-exporter
       honor_labels: true
       static_configs:
         - targets: ["10.0.0.5:9810", "10.0.0.6:9810"]
   ```

   `honor_labels` keeps the exporter's `host` and `network` labels when a
   target label of the same name is set elsewhere; otherwise they arrive as
   `exported_host` and `exported_network`, and ArcFlow reads the target
   label's value in their place.

2. Reload the metrics server.

Check: this query in your metrics server returns one series per host.

```text
arcflow_exporter_info
```

Labels your service discovery adds, such as `site` or `env`, show on the
host in ArcFlow. A target without an exporter, such as an SNMP device,
shows as a device when a host connects to its address.

## Serve the metrics over TLS with a password

1. Put the host's certificate and key in `/etc/arcflow-exporter` as
   `tls.crt` and `tls.key`, and save this beside them as `web.yml`, with a
   bcrypt hash of the password from
   `htpasswd -nbBC 10 "" '<password>' | cut -d: -f2`:

   ```yaml
   tls_server_config:
     cert_file: tls.crt
     key_file: tls.key
   basic_auth_users:
     prometheus: <bcrypt hash>
   ```

2. Add `--web.config.file=/etc/arcflow-exporter/web.yml` to the
   container's or the unit's arguments; the container also needs
   `-v /etc/arcflow-exporter:/etc/arcflow-exporter:ro`. The files can stay
   readable by root only: `CAP_DAC_READ_SEARCH` lets the exporter read them.
3. In the scrape job, add `scheme: https`, `tls_config` with your CA's
   `ca_file`, and `basic_auth` with the user and password.

Check: the metrics refuse a request without the password.

```sh
curl -sk -o /dev/null -w '%{http_code}\n' https://10.0.0.5:9810/metrics
```

It prints `401`. The file's format is the
[Prometheus web configuration](https://prometheus.io/docs/prometheus/latest/configuration/https/);
the exporter rereads it on each request.

## Choose what it publishes

The exporter reads every network namespace on the host, so a container
running a VPN or a link to another organisation's network publishes those
peers too. Drop them with the filters below, by their address range or by
the container's workload key.

Filters run inside the exporter, so filtered data never leaves the host.
An exclude always wins over an include. For example, to publish only the
`10.0.0.0/8` addresses and hide the `monitoring` Compose project:

```sh
arcflow-exporter --network=prod \
  --filter.address-include=10.0.0.0/8 \
  --filter.workload-exclude='^compose/monitoring/'
```

Every series belongs to a process's workload, so excluding a workload drops
its listeners, its connections, and its appearance as a peer. To hide a
container's network namespace with every container that joins it, through
`network_mode: service:<name>` or `--network container:<name>`, match any
one of them with `--filter.netns-exclude`, such as
`--filter.netns-exclude='^compose/prod/vpn$'`. The host's namespace is
never hidden this way. Workload keys are listed in the
[metric contract](spec/metrics-contract.md).

## Flags

| Flag                            | Default            | Sets                     |
|---------------------------------|--------------------|--------------------------|
| `--network`                     | `default`          | network the host is in   |
| `--host`                        | hostname           | host name on the map     |
| `--web.listen-address`          | `:9810`            | metrics address          |
| `--web.config.file`             | none               | TLS and basic auth       |
| `--docker.socket`               | Docker's socket    | empty: no container names|
| `--path.procfs`                 | `/proc`            | procfs mount             |
| `--path.rootfs`                 | PID 1's root       | read for systemd timers  |
| `--sample.interval`             | `5s`               | how often to read        |
| `--peer.public-addresses`       | off                | keep public peer IPs     |
| `--peer.public-prefixes`        | off                | keep them as /24 or /48  |
| `--peer.fold`                   | none               | group inbound clients    |
| `--filter.port-exclude`         | `53`               | ports or ranges to drop  |
| `--filter.address-include`      | all                | CIDRs to publish         |
| `--filter.address-exclude`      | none               | CIDRs to drop            |
| `--filter.interface-include`    | all                | interfaces, a regexp     |
| `--filter.interface-exclude`    | none               | interfaces, a regexp     |
| `--filter.workload-include`     | all                | workload keys, a regexp  |
| `--filter.workload-exclude`     | none               | workload keys, a regexp  |
| `--filter.netns-exclude`        | none               | namespaces, a key regexp |
| `--limit.series`                | `2000`             | most series published    |
| `--limit.peers-per-workload`    | `100`              | most peers per workload  |
| `--collector.tcp`               | on                 | TCP sockets              |
| `--collector.udp`               | on                 | UDP sockets              |
| `--collector.unix`              | on                 | Unix sockets             |
| `--collector.conntrack`         | on                 | UDP and forwarded flows  |
| `--collector.dns`               | off                | peers' domains           |
| `--collector.dns.socket`        | resolved's Monitor | where to read lookups    |

Turn a collector off with `--no-collector.<name>`, such as
`--no-collector.unix`; `--collector.dns` needs the setup in
[exporter-dns.md](exporter-dns.md), `--peer.fold` the one in
[exporter-clients.md](exporter-clients.md). Outbound public addresses show as one
`Internet` node unless that or `--peer.public-addresses` or
`--peer.public-prefixes` names them; the server names addresses it finds
in providers' published ranges, such as "AWS S3 ap-south-1". Prefer `--peer.public-prefixes` where peers change
addresses often, as object storage does: it keeps one series per network.
It wins over `--peer.public-addresses`, needs server v0.1.19 or later,
which earlier servers drop, and a network never resolves to one of your
own hosts' public addresses: keep addresses where hosts talk over them.
A network that no range holds but that holds ranges of only one provider,
such as GitHub's single addresses, is named "Likely GitHub".

## Upgrade

1. For the container, pull the image, remove the container, and run the
   `docker run` above again:

   ```sh
   docker pull ghcr.io/priyashpatil/arcflow-exporter:0.1
   docker rm -f arcflow-exporter
   ```

2. For the binary, repeat its download step, then restart the service:

   ```sh
   sudo systemctl restart arcflow-exporter
   ```

Check: `arcflow_exporter_info` shows the new `version`.

## Troubleshooting

- **The log says `Missing capabilities`**: grant the ones it names, as in
  the container or unit above, and run the container with `--pid host`;
  otherwise other namespaces and socket owners are missed.
- **Containers show as processes**: mount the Docker socket, or set
  `--docker.socket` to where it is.
- **A host shows as stale in ArcFlow**: its target is down in your metrics
  server; check `up{job="arcflow-exporter"}`.
- **Hosts share one name**: in a container without `--network host`, the
  hostname is the container's; set `--host`.
- **Connections are missing**: check `arcflow_exporter_filtered_total` and
  `arcflow_exporter_truncated_total`; raise `--limit.series` if it is
  truncating.
