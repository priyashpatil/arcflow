# ArcFlow

A live map of your network and services, drawn from the metrics you already
collect. ArcFlow sits on top of Prometheus or VictoriaMetrics, finds your
networks, hosts, workloads, and the traffic between them, and keeps the map
current as things change.

![ArcFlow opening the lab network in place, selecting a service, switching to the host lens, and replaying traffic](docs/images/demo.webp)

## Features

- **Discovered, not drawn**: a small exporter on each host publishes its
  listeners, connections, and workloads as metrics; ArcFlow builds the map
  from them. Nothing to draw or keep in sync by hand.
- **Live traffic**: links animate with traffic, labelled with protocol, port,
  and rate; health shows on every card and goes grey when data goes stale.
- **Open in place**: open a network, group, or host inside the current map,
  or move into it; the breadcrumb always shows where you are.
- **Three lenses**: see a network's architecture as services in columns from
  entry to data, its traffic by service (groups and workloads), or its hosts.
- **Replay**: scrub back through the last minutes or hours, played from your
  metrics database.
- **Details on demand**: select a node or link for its traffic history,
  links, and what it runs on; rename it or give it an icon.
- **Alerts on the map**: firing alerts from your own alert rules show on the
  nodes they name.
- **Named peers**: public peers show as the cloud or CDN range they belong
  to, such as "AWS S3 ap-south-1", and links over a VPN say "via wg0".
- **Tour**: on a wall display, the map moves through firing alerts and the
  busiest links by itself (`?tour=10&kiosk`).
- **API first**: everything in the app is a versioned REST API with an
  OpenAPI document, plus a live event stream, for scripts and agents.
- **Your sign-in**: works with your OpenID Connect provider, such as Zitadel,
  Authentik, or Keycloak, with viewer, editor, and admin roles.
- **Small footprint**: one container and one PostgreSQL database; ArcFlow
  stores no metrics and only pulls from your metrics database.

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

ArcFlow needs PostgreSQL, an OpenID Connect provider, and a Prometheus or
VictoriaMetrics server.

1. [Deploy the server](docs/deploy.md) with Docker Compose, connect your
   identity provider, and add your metrics database. Every setting is listed
   there.
2. [Run the exporter](docs/exporter.md) on each host you want on the map,
   and have your metrics server scrape it.

## Docs

- [Deploy](docs/deploy.md), [operate](docs/operate.md), and
  [exporter](docs/exporter.md) guides,
  [naming outside services](docs/exporter-dns.md), and
  [grouping clients](docs/exporter-clients.md).
- [Architecture](docs/architecture/README.md): the parts and how they connect.
- [API](docs/spec/api.md) and [metric contract](docs/spec/metrics-contract.md).
- [Lab](docs/architecture/lab.md): the simulator and local stack.

ArcFlow is in alpha: the API and the metric contract are `v1alpha1` and may
change.

## License

[MIT](LICENSE)
