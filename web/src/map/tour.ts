import type { Edge, MapAlert, Topology } from '../api';
import { isUnix } from './layout';

// A tour stop: a node with a firing alert, opened to as picking the alert
// does, or a link, selected with its panel.
export type Stop = { kind: 'alert'; alert: MapAlert } | { kind: 'edge'; id: string };

const window5m = 5 * 60_000;
const rank = (s: string) => {
  const i = ['critical', 'error', 'warning', 'info'].indexOf(s);
  return i < 0 ? 4 : i;
};

// Baseline keeps each link's rates from the map's own updates over the last
// five minutes, so the tour can find links whose traffic moved without
// querying anything.
export function baseline() {
  const seen = new Map<string, { t: number; r: number }[]>();
  return {
    add(edges: Edge[], now: number) {
      for (const e of edges) {
        const s = (seen.get(e.id) ?? []).filter((x) => now - x.t < window5m);
        s.push({ t: now, r: e.rate_bps });
        seen.set(e.id, s);
      }
    },
    // change is how far a link's rate is from its mean, relative to the
    // mean; 0 until there are a few samples.
    change(e: Edge) {
      const s = seen.get(e.id) ?? [];
      if (s.length < 3) return 0;
      const mean = s.reduce((a, x) => a + x.r, 0) / s.length;
      return Math.abs(e.rate_bps - mean) / (mean + 1024);
    },
  };
}

// tourStops lists one pass: firing alerts on nodes, the most severe and then
// the oldest first; the busiest links; then the links whose rate moved most.
export function tourStops(data: Topology, base: ReturnType<typeof baseline>): Stop[] {
  const alerts = (data.alerts ?? [])
    .filter((a) => a.node_id && a.path?.length)
    .sort((a, b) => rank(a.severity) - rank(b.severity) || (a.active_since ?? '~').localeCompare(b.active_since ?? '~'))
    .slice(0, 10)
    .map((alert): Stop => ({ kind: 'alert', alert }));
  const edges = (data.edges ?? []).filter((e) => !isUnix(e));
  const busiest = edges
    .filter((e) => e.rate_bps > 0)
    .sort((a, b) => b.rate_bps - a.rate_bps)
    .slice(0, 5);
  const moved = edges
    .filter((e) => !busiest.includes(e) && base.change(e) >= 0.5)
    .sort((a, b) => base.change(b) - base.change(a))
    .slice(0, 3);
  return [...alerts, ...[...busiest, ...moved].map((e): Stop => ({ kind: 'edge', id: e.id }))];
}
