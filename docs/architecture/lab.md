# Lab

A local stack for developing and testing ArcFlow against any network, from 3
hosts to hundreds, without running the services in it. A simulator plays the
exporters; everything from the metrics database onward is the real thing.

```diagram
╭──────────────────╮  scrape  ╭─────────────────╮ rules  ╭─────────╮
│ simulator        │◀━━━━━━━━━│ VictoriaMetrics │◀──────▶│ vmalert │
│ one /metrics per │          ╰────────┬──┬─────╯ ALERTS ╰─────────╯
│ simulated host   │  backfill         │  │ scrape ╭───────────────╮
╰────────┬─────────╯─────────────────▶ │  ╰───────▶│ real exporter │
         │ reads                PromQL ▼           ╰───────────────╯
╭────────┴─────────╮          ╭─────────────────╮  SQL   ╭──────────╮
│ scenario files   │          │ ArcFlow server  │───────▶│ Postgres │
╰──────────────────╯          ╰────────┬────────╯        ╰──────────╯
                                       │ OIDC
                              ╭────────┴────────╮
                              │ Zitadel + its   │
                              │ own Postgres    │
                              ╰─────────────────╯
```

## Parts

- **Simulator** (`lab/sim`): a Go program that reads a scenario and serves
  one `/metrics` endpoint per simulated host, speaking the metric contract;
  plays the scenario's timed events; a backfill mode writes past data
  straight into VictoriaMetrics for replay tests.
- **Scenarios** (`lab/scenarios`): YAML files describing networks, hosts,
  devices, workloads with their listeners, connections with traffic rates,
  and events over time, such as a listener stopping, hosts joining, or a
  traffic spike.
- **VictoriaMetrics**: the metrics database; scrapes the simulator like real
  exporters, so `up`, target labels, and staleness behave as in production.
  The simulator publishes its targets through HTTP service discovery, so
  hosts can join and leave mid-scenario, and relabeling sets each target's
  `instance` to its simulated host address.
- **vmalert**: evaluates ordinary alert rules (`lab/rules`) over the
  simulated metrics and remote-writes `ALERTS` back to VictoriaMetrics.
- **Real exporter** (`lab/compose.yaml`): `arcflow-exporter` reading the
  Docker host's kernel, with a Redis server and client giving it live
  traffic; it reports under its own `network`, apart from the simulation.
- **ArcFlow and its Postgres**: the server under test, built from the repo.
- **Zitadel**: the lab's identity provider, with its own Postgres; not part
  of ArcFlow and never shipped with it. ArcFlow and the scripts share the
  `zitadel-local` network, where `localhost:8080` forwards to Zitadel, so
  the issuer URL is the same for them and for the browser.
- **Zitadel bootstrap** (`lab/zitadel`): a script that creates the project,
  the viewer, editor, and admin roles with one user each, an SPA application
  and a machine user that both issue JWT access tokens, and writes ArcFlow's
  OIDC settings to the config file ArcFlow reads.
- **Seed** (`lab/seed`): registers the lab's VictoriaMetrics as a datasource
  through the API as the machine user, and prints a token for `curl`.
- **Compose file** (`lab/compose.yaml`): runs all of the above on the
  developer's machine (OrbStack).

## Rules every change keeps

- The simulator writes only what a real exporter would: contract metrics on
  `/metrics`, nothing ArcFlow-specific, and never `ALERTS` or other derived
  series.
- ArcFlow in the lab is configured exactly as in production: a datasource
  URL and OIDC settings, no lab-only code paths.
- A scenario is a file; a new network shape is a new scenario, not new
  simulator code.
- The simulator never reads the kernel; only the real exporter does, on
  containers with real traffic.
- Lab services stay out of the ArcFlow image and its runtime dependencies.
- Lab credentials are fixed and public: the lab runs only on a developer's
  machine, with ports bound to `127.0.0.1` unless a part needs otherwise.
