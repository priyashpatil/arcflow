import ELK, { type ElkNode } from 'elkjs/lib/elk-api';
import ElkWorker from 'elkjs/lib/elk-worker.min.js?worker';
import type { Edge, Node } from '../api';
import { midTrim } from '../components/ui';
import type { Direction } from '../prefs';

const elk = new ELK({ workerFactory: () => new ElkWorker() });

export type XY = { x: number; y: number };
export type Box = XY & { width: number; height: number };
export type Route = { points: XY[]; label?: XY };
export type Layout = { boxes: Map<string, Box>; routes: Map<string, Route> };

const elkDirection = { right: 'RIGHT', down: 'DOWN', left: 'LEFT', up: 'UP' } as const;

// A stub is as wide as its label, up to stubChars characters.
const stubChars = 34;
export const stubLabel = (n: Node) => midTrim(`to ${n.name}`, stubChars);

export function nodeSize(n: Node, isFrame: boolean): { width: number; height: number } | undefined {
  if (isFrame) return undefined;
  if (n.type === 'stub') return { width: Math.max(96, Math.round(stubLabel(n).length * 6.8 + 30)), height: 40 };
  return { width: 240, height: 60 };
}

// isUnix: a link made only of Unix sockets, which have a connection count
// but no byte counter.
export const isUnix = (e: Edge) => (e.ports?.length ?? 0) > 0 && e.ports!.every((p) => p === 'unix');

// systemServices returns OS plumbing rather than the services the map is
// about. Plumbing candidates are healthy systemd units and plain processes,
// such as PID 1 outside any service unit, whose every link is a Unix socket.
// A candidate unit goes; a candidate process goes when every peer is a
// candidate and the candidates link it to a unit, so two processes linked
// only to each other stay: that is an app. A workload with a problem always
// stays on the map.
export function systemServices(nodes: Node[], edges: Edge[]) {
  const unixOnly = new Map<string, boolean>();
  const peers = new Map<string, string[]>();
  for (const e of edges)
    for (const [a, b] of [
      [e.source, e.target],
      [e.target, e.source],
    ]) {
      unixOnly.set(a, (unixOnly.get(a) ?? true) && isUnix(e));
      peers.set(a, [...(peers.get(a) ?? []), b]);
    }
  const kind = new Map(
    nodes
      .filter((n) => (n.type === 'workload' || n.type === 'stub') && n.status === 'healthy' && unixOnly.get(n.id))
      .flatMap((n) => (n.attributes?.kind === 'systemd' || n.attributes?.kind === 'process' ? [[n.id, n.attributes.kind]] : [])),
  );
  // The candidates a unit reaches; a Set walk visits what it adds.
  const reach = new Set([...kind].flatMap(([id, k]) => (k === 'systemd' ? [id] : [])));
  for (const id of reach) for (const p of peers.get(id)!) if (kind.has(p)) reach.add(p);
  return new Set([...reach].filter((id) => kind.get(id) === 'systemd' || peers.get(id)!.every((p) => kind.has(p))));
}

// placeStubs puts each stub in the innermost frame holding everything it
// links to, so it sits next to them instead of outside the frame.
export function placeStubs(nodes: Node[], edges: Edge[]): Node[] {
  if (!nodes.some((n) => n.type === 'stub')) return nodes;
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const chain = (id: string | null) => {
    const out: string[] = [];
    for (let p = id; p; p = byId.get(p)?.parent_id ?? null) out.unshift(p);
    return out;
  };
  const shared = new Map<string, string[]>();
  for (const e of edges) {
    for (const [stub, other] of [
      [e.source, e.target],
      [e.target, e.source],
    ]) {
      if (byId.get(stub)?.type !== 'stub' || !byId.has(other)) continue;
      const c = chain(byId.get(other)!.parent_id);
      const cur = shared.get(stub);
      if (!cur) shared.set(stub, c);
      else {
        let i = 0;
        while (i < cur.length && cur[i] === c[i]) i++;
        shared.set(stub, cur.slice(0, i));
      }
    }
  }
  return nodes.map((n) => {
    const c = shared.get(n.id);
    const parent = c?.length ? c[c.length - 1] : null;
    return c && parent !== n.parent_id ? { ...n, parent_id: parent } : n;
  });
}

// portChips turns "tcp/5432" into "TCP:5432", at most two and a count.
export function portChips(e: Edge) {
  const ports = (e.ports ?? []).map((p) => p.replace('/', ':').toUpperCase());
  return ports.length > 2 ? [...ports.slice(0, 2), `+${ports.length - 2}`] : ports;
}

// edgeLabel is the label's text; it also sizes ELK's label box.
export function edgeLabel(e: Edge) {
  return [e.name, ...portChips(e)].filter(Boolean).join(' ');
}

// layout places a view's nodes and routes its links with ELK in a worker.
// Nodes go in key order so the same view always lands in the same place,
// and stay in that order within their layer, so an expand or collapse
// doesn't reshuffle the siblings around it. Node positions are relative to the parent frame, as React Flow expects;
// link routes are absolute.
export async function layout(nodes: Node[], edges: Edge[], frames: Set<string>, direction: Direction): Promise<Layout> {
  const sorted = [...nodes].sort((a, b) => a.key.localeCompare(b.key));
  const elkNodes = new Map<string, ElkNode>();
  for (const n of sorted) {
    elkNodes.set(n.id, {
      id: n.id,
      ...nodeSize(n, frames.has(n.id)),
      layoutOptions: frames.has(n.id) ? { 'elk.padding': '[top=56,left=24,bottom=24,right=24]' } : undefined,
      children: [],
    });
  }
  const root: ElkNode = {
    id: '__root',
    layoutOptions: {
      'elk.algorithm': 'layered',
      'elk.direction': elkDirection[direction],
      'elk.hierarchyHandling': 'INCLUDE_CHILDREN',
      'elk.json.edgeCoords': 'ROOT',
      'elk.layered.considerModelOrder.strategy': 'PREFER_NODES',
      'elk.layered.crossingMinimization.forceNodeModelOrder': 'true',
      'elk.layered.spacing.nodeNodeBetweenLayers': '64',
      'elk.layered.spacing.edgeNodeBetweenLayers': '24',
      'elk.spacing.nodeNode': '28',
      'elk.spacing.edgeNode': '20',
      'elk.spacing.edgeEdge': '14',
      'elk.spacing.edgeLabel': '4',
      'elk.spacing.componentComponent': '48',
      'elk.layered.compaction.connectedComponents': 'true',
      'elk.aspectRatio': '1.6',
      'elk.edgeRouting': 'ORTHOGONAL',
      'elk.edgeLabels.placement': 'CENTER',
    },
    children: [],
    // Sorted, so a patched view lays out like a fresh snapshot.
    edges: [...edges].sort((a, b) => a.id.localeCompare(b.id)).map((e) => ({
      id: e.id,
      sources: [e.source],
      targets: [e.target],
      // Room for "ports  rate" (or "N connections") so labels never sit on cards.
      labels: [
        { id: `${e.id}:l`, text: edgeLabel(e), width: (edgeLabel(e).length + (isUnix(e) ? 15 : 9)) * 6.4 + 20, height: 22 },
      ],
    })),
  };
  for (const n of sorted) {
    const parent = (n.parent_id && elkNodes.get(n.parent_id)) || root;
    parent.children!.push(elkNodes.get(n.id)!);
  }
  const out = await elk.layout(root);
  const boxes = new Map<string, Box>();
  const walk = (n: ElkNode) => {
    for (const c of n.children ?? []) {
      boxes.set(c.id, { x: c.x ?? 0, y: c.y ?? 0, width: c.width ?? 0, height: c.height ?? 0 });
      walk(c);
    }
  };
  walk(out);
  const routes = new Map<string, Route>();
  for (const e of out.edges ?? []) {
    const s = e.sections?.[0];
    if (!s) continue;
    const l = e.labels?.[0];
    routes.set(e.id, {
      points: [s.startPoint, ...(s.bendPoints ?? []), s.endPoint],
      label: l?.x != null ? { x: l.x + (l.width ?? 0) / 2, y: (l.y ?? 0) + (l.height ?? 0) / 2 } : undefined,
    });
  }
  return { boxes, routes };
}
