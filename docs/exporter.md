# Run the exporter

`arcflow-exporter` runs on each Linux host you want on the map and publishes
what the host listens on and connects to as Prometheus metrics. Your
Prometheus or VictoriaMetrics scrapes it; ArcFlow reads the result. How it
works is in [architecture/exporter.md](architecture/exporter.md).

## Before you start

- A Linux host, amd64 or arm64.
- Root, or a container with `--privileged`: the exporter reads other
  processes' sockets and namespaces.
- Port `9810` reachable from your metrics server.
- A network name for the host, such as `prod` or `office`. Hosts with the
  same `--network` are drawn together.

## Run it with Docker

1. Start the container on the host:

   ```sh
   docker run -d --name arcflow-exporter --restart unless-stopped \
     --pid host --network host --cgroupns host --privileged \
     -v /var/run/docker.sock:/var/run/docker.sock:ro \
     ghcr.io/priyashpatil/arcflow-exporter:0.1 \
     --network=prod
   ```

   The Docker socket names containers by their Compose service or name;
   without it they show as processes.

Check: the exporter reports itself.

```sh
curl -fsS localhost:9810/metrics | grep arcflow_exporter_info
```

## Or run the binary with systemd

1. Download the latest release's binary for the host and check it against
   the release's checksums:

   ```sh
   case $(uname -m) in x86_64) ARCH=amd64 ;; aarch64) ARCH=arm64 ;; esac
   URL=https://github.com/priyashpatil/arcflow/releases/latest/download
   curl -fsSLO "$URL/arcflow-exporter-linux-$ARCH"
   curl -fsSLO "$URL/SHA256SUMS"
   sha256sum --check --ignore-missing SHA256SUMS
   sudo install -m 755 "arcflow-exporter-linux-$ARCH" /usr/local/bin/arcflow-exporter
   ```

2. Save this as `/etc/systemd/system/arcflow-exporter.service`:

   ```ini
   [Unit]
   Description=ArcFlow exporter
   Wants=network-online.target
   After=network-online.target

   [Service]
   ExecStart=/usr/local/bin/arcflow-exporter --network=prod
   Restart=always

   [Install]
   WantedBy=multi-user.target
   ```

3. Start it:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now arcflow-exporter
   ```

Check: the same `curl` as above prints `arcflow_exporter_info`.

## Scrape it

1. Add the hosts to your Prometheus `scrape_configs`, or to the file
   VictoriaMetrics reads with `-promscrape.config`:

   ```yaml
   scrape_configs:
     - job_name: arcflow-exporter
       static_configs:
         - targets: ["web-1:9810", "db-1:9810"]
   ```

2. Reload the metrics server.

Check: this query in your metrics server returns one series per host.

```text
arcflow_exporter_info
```

Labels your service discovery adds, such as `site` or `env`, show on the
host in ArcFlow. A target without an exporter, such as an SNMP device,
shows as a device when a host connects to its address.

## Choose what it publishes

Filters run inside the exporter, so filtered data never leaves the host.
An exclude always wins over an include. For example, to publish only the
`10.0.0.0/8` addresses and hide the `monitoring` Compose project:

```sh
arcflow-exporter --network=prod \
  --filter.address-include=10.0.0.0/8 \
  --filter.workload-exclude='^compose/monitoring/'
```

Workload keys, which the workload filters match, are listed in the
[metric contract](spec/metrics-contract.md).

## Flags

| Flag                            | Default            | Sets                     |
|---------------------------------|--------------------|--------------------------|
| `--network`                     | `default`          | network the host is in   |
| `--host`                        | hostname           | host name on the map     |
| `--web.listen-address`          | `:9810`            | metrics address          |
| `--docker.socket`               | Docker's socket    | empty: no container names|
| `--path.procfs`                 | `/proc`            | procfs mount             |
| `--sample.interval`             | `5s`               | how often to read        |
| `--peer.public-addresses`       | off                | keep public peer IPs     |
| `--filter.port-exclude`         | `53`               | ports or ranges to drop  |
| `--filter.address-include`      | all                | CIDRs to publish         |
| `--filter.address-exclude`      | none               | CIDRs to drop            |
| `--filter.interface-include`    | all                | interfaces, a regexp     |
| `--filter.interface-exclude`    | none               | interfaces, a regexp     |
| `--filter.workload-include`     | all                | workload keys, a regexp  |
| `--filter.workload-exclude`     | none               | workload keys, a regexp  |
| `--limit.series`                | `2000`             | most series published    |
| `--limit.peers-per-workload`    | `100`              | most peers per workload  |
| `--collector.tcp`               | on                 | TCP sockets              |
| `--collector.udp`               | on                 | UDP sockets              |
| `--collector.unix`              | on                 | Unix sockets             |
| `--collector.conntrack`         | on                 | UDP flows from conntrack |

Turn a collector off with `--no-collector.<name>`, such as
`--no-collector.unix`. Outbound public addresses show as one `public` node
unless `--peer.public-addresses` is set.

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

- **The log says `Not running as root`**: run it as root, or the container
  with `--privileged` and `--pid host`; otherwise other namespaces and socket
  owners are missed.
- **Containers show as processes**: mount the Docker socket, or set
  `--docker.socket` to where it is.
- **A host shows as stale in ArcFlow**: its target is down in your metrics
  server; check `up{job="arcflow-exporter"}`.
- **Hosts share one name**: in a container without `--network host`, the
  hostname is the container's; set `--host`.
- **Connections are missing**: check `arcflow_exporter_filtered_total` and
  `arcflow_exporter_truncated_total`; raise `--limit.series` if it is
  truncating.
