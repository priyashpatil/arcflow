# ArcFlow

A live map of your network and services, drawn from the metrics you already
collect. ArcFlow sits on top of Prometheus or VictoriaMetrics, finds your
networks, hosts, workloads, and the traffic between them, and keeps the map
current as things change.

![ArcFlow showing the lab network: the shop group's services and the traffic between them](docs/images/hero.png)

## Features

- **Discovered, not drawn**: a small exporter on each host publishes its
  listeners, connections, and workloads as metrics; ArcFlow builds the map
  from them. Nothing to draw or keep in sync by hand.
- **Live traffic**: links animate with traffic, labelled with protocol, port,
  and rate; health shows on every card and goes grey when data goes stale.
- **Open in place**: open a network, group, or host inside the current map,
  or move into it; the breadcrumb always shows where you are.
- **Two lenses**: see the map by service (groups and workloads) or by host.
- **Replay**: scrub back through the last minutes or hours, played from your
  metrics database.
- **Details on demand**: select a node or link for its traffic history,
  links, and what it runs on; rename it or give it an icon.
- **Alerts on the map**: firing alerts from your own alert rules show on the
  nodes they name.
- **API first**: everything in the app is a versioned REST API with an
  OpenAPI document, plus a live event stream, for scripts and agents.
- **Your sign-in**: works with your OpenID Connect provider, such as Zitadel,
  Authentik, or Keycloak, with viewer, editor, and admin roles.
- **Small footprint**: one container and one PostgreSQL database; ArcFlow
  stores no metrics and only pulls from your metrics database.

| Open in place | Node details |
| --- | --- |
| ![The lab network opened inside the map of all networks](docs/images/open-in-place.png) | ![The api workload selected, its links lit and its detail panel open](docs/images/node-detail.png) |

| Replay | On a phone |
| --- | --- |
| ![The shop group replaying the last 15 minutes](docs/images/replay.png) | ![The lab network on a phone](docs/images/phone.png) |

## Try it

The lab runs ArcFlow against a simulated network, with VictoriaMetrics, a real
exporter, and Zitadel for sign-in. It needs Docker.

1. Start the lab from the repository root:

   ```sh
   docker compose -f lab/compose.yaml up -d --build
   ```

2. Open http://localhost:8000 and sign in as `admin`, with the password set
   in `lab/zitadel/bootstrap.sh`. The map shows the `lab` and `docker-lab`
   networks.
3. For replay data from before the lab started, backfill the last six hours:

   ```sh
   docker compose -f lab/compose.yaml run --rm backfill
   ```

## Run it

ArcFlow needs PostgreSQL, an OpenID Connect provider, a Prometheus or
VictoriaMetrics server, and `arcflow-exporter` on each host it maps.

1. Build the image:

   ```sh
   docker build -t arcflow .
   ```

2. Configure it with the `ARCFLOW_` environment variables read in
   `cmd/arcflow/main.go`; sign-in and secrets are covered in
   [security.md](docs/architecture/security.md).
3. Run the exporter on each host and have your metrics server scrape it; see
   [exporter.md](docs/architecture/exporter.md).
4. Sign in as an admin and add your metrics server under Datasources.

## Docs

- [Architecture](docs/architecture/README.md): the parts and how they connect.
- [API](docs/spec/api.md), [metric contract](docs/spec/metrics-contract.md),
  and [database](docs/spec/database.md).
- [Lab](docs/architecture/lab.md): the simulator and local stack.

ArcFlow is in alpha: the API and the metric contract are `v1alpha1` and may
change.
