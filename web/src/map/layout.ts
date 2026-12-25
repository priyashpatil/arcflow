import ELK, { type ElkExtendedEdge, type ElkNode } from 'elkjs/lib/elk-api';
import ElkWorker from 'elkjs/lib/elk-worker.min.js?worker';
import type { Edge, Node, Topology } from '../api';
import { fmtRate, midTrim, plural } from '../components/ui';
import type { Direction } from '../prefs';

const elk = new ELK({ workerFactory: () => new ElkWorker() });

export type XY = { x: number; y: number };
export type Box = XY & { width: number; height: number };
// back marks a link from a column to one left of it, against the flow.
export type Route = { points: XY[]; label?: XY; back?: boolean };
export type Layout = { boxes: Map<string, Box>; routes: Map<string, Route> };

const elkDirection = { right: 'RIGHT', down: 'DOWN', left: 'LEFT', up: 'UP' } as const;
// The sides a link enters and leaves a frame by, along the flow.
const sides = {
  right: ['WEST', 'EAST'],
  down: ['NORTH', 'SOUTH'],
  left: ['EAST', 'WEST'],
  up: ['SOUTH', 'NORTH'],
} as const;

// A stub is as wide as its label, up to stubChars characters.
const stubChars = 34;
export const stubLabel = (n: Node) => midTrim(`to ${n.name}`, stubChars);

export function nodeSize(n: Node, isFrame: boolean, width = 240): { width: number; height: number } | undefined {
  if (isFrame) return undefined;
  if (n.type === 'stub') return { width: Math.max(96, Math.round(stubLabel(n).length * 6.8 + 30)), height: 40 };
  if (isBox(n.id)) {
    const chips = boxChips(n);
    const items = Math.min(chips.length, boxShown) + (chips.length > boxShown ? 1 : 0);
    return { width, height: 52 + Math.ceil(items / 2) * 30 };
  }
  return { width, height: 60 };
}

// isUnix: a link made only of Unix sockets, which have a connection count
// but no byte counter.
export const isUnix = (e: Edge) => (e.ports?.length ?? 0) > 0 && e.ports!.every((p) => p === 'unix');

// systemServices returns OS plumbing rather than the services the map is
// about. Plumbing candidates are systemd units and plain processes, such as
// PID 1 outside any service unit, whose every link is a Unix socket, and
// that are healthy, stopped, or idle between scheduled runs; a running one
// with no links at all, such as a login prompt running since boot, is a
// candidate too. A candidate unit goes; a candidate process goes when every
// peer is a candidate and the candidates link it to a unit, so two processes
// linked only to each other stay: that is an app. A running workload with a problem always stays on
// the map.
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
      .filter(
        (n) =>
          (n.type === 'workload' || n.type === 'stub') &&
          (n.status === 'healthy' || idle(n)) &&
          (unixOnly.get(n.id) ?? (n.status === 'healthy' && !idle(n))),
      )
      .flatMap((n) => (n.attributes?.kind === 'systemd' || n.attributes?.kind === 'process' ? [[n.id, n.attributes.kind]] : [])),
  );
  // The candidates a unit reaches; a Set walk visits what it adds.
  const reach = new Set([...kind].flatMap(([id, k]) => (k === 'systemd' ? [id] : [])));
  for (const id of reach) for (const p of peers.get(id) ?? []) if (kind.has(p)) reach.add(p);
  return new Set([...reach].filter((id) => kind.get(id) === 'systemd' || peers.get(id)!.every((p) => kind.has(p))));
}

// idle: a workload that isn't running: stopped, or idle between the runs a
// timer starts.
export const idle = (n: Node) => !!(n.attributes?.stopped || n.attributes?.last_run);

// liftExternals draws a network's externals beside its frame rather than in
// it: they are outside the network, so their links cross its border.
export function liftExternals(nodes: Node[]): Node[] {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  return nodes.map((n) => {
    const p = n.parent_id ? byId.get(n.parent_id) : undefined;
    return n.type === 'external' && p?.type === 'network' ? { ...n, parent_id: p.parent_id } : n;
  });
}

// hereId is the frame frameMembers draws around a network's members.
export const hereId = '~here';

// frameMembers frames the members of the network a view is inside, when
// something outside it shows beside them: its externals, and stubs for
// what lies beyond the view. They then sit outside the frame, as when the
// network is opened in place.
export function frameMembers(nodes: Node[], here?: { node_id: string; name: string; type: string; status: Node['status'] }): Node[] {
  if (here?.type !== 'network') return nodes;
  const outside = (n: Node) => n.type === 'external' || n.type === 'stub';
  const top = nodes.filter((n) => !n.parent_id);
  const members = top.filter((n) => !outside(n)).length;
  if (members === 0 || members === top.length) return nodes;
  const frame: Node = {
    id: hereId,
    node_id: here.node_id,
    key: '',
    type: 'network',
    parent_id: null,
    name: here.name,
    icon_url: null,
    status: here.status,
    collapsed: false,
    child_count: members,
    alert_count: 0,
  };
  return [frame, ...nodes.map((n) => (n.parent_id || outside(n) ? n : { ...n, parent_id: hereId }))];
}

// outsideId is the region outsideRegion draws around the services outside
// every network in the view. Ids starting with "~" are frames the map adds,
// which stand for no stored node.
export const outsideId = '~outside';
export const synthetic = (id: string) => id.startsWith('~');

// org is the organization behind an outside service, such as AWS.
export const org = (n: Node) => n.attributes?.org ?? '';

const severity = ['down', 'degraded', 'stale', 'healthy'] as const;

// rollup is a fold's status: the worst of its members', leaving out stopped
// ones, which say nothing of the rest; stale when all of them stopped.
const rollup = (ns: Node[]) =>
  ns.every((n) => n.attributes?.stopped)
    ? 'stale'
    : (severity.find((s) => ns.some((n) => !n.attributes?.stopped && n.status === s)) ?? 'healthy');

// foldOrgs closes each organization with more than one service beside the
// view's networks into one card, outsideId/<org>, unless open names it; the
// links of its services join on the card, summed. parts lists the links
// each joined link stands for.
export function foldOrgs(t: Topology, open: Set<string>): { topology: Topology; parts: Map<string, string[]> } {
  const byOrg = new Map<string, Node[]>();
  for (const n of liftExternals(t.nodes ?? []))
    if (n.type === 'external' && !n.parent_id && org(n)) byOrg.set(org(n), [...(byOrg.get(org(n)) ?? []), n]);
  const into = new Map<string, string>();
  const groups: Node[] = [];
  for (const [o, ns] of byOrg) {
    if (ns.length < 2 || open.has(o)) continue;
    const id = `${outsideId}/${o}`;
    for (const n of ns) into.set(n.id, id);
    const alerted = ns.filter((n) => n.alert_count);
    groups.push({
      id,
      node_id: '',
      key: id,
      type: 'external',
      parent_id: null,
      name: o,
      icon_url: ns.find((n) => n.icon_url)?.icon_url ?? null,
      status: rollup(ns),
      collapsed: true,
      child_count: ns.length,
      alert_count: alerted.reduce((a, n) => a + n.alert_count, 0),
      alert_severity: alerted[0]?.alert_severity,
      attributes: { org: o, caption: plural(ns.length, 'service') },
    });
  }
  if (!groups.length) return { topology: t, parts: new Map() };
  const { edges, parts } = joinEdges(t.edges ?? [], into);
  return { topology: { ...t, nodes: [...(t.nodes ?? []).filter((n) => !into.has(n.id)), ...groups], edges }, parts };
}

// joinEdges moves the ends of links into the cards into names, one link per
// pair of ends, summed; parts lists the links each joined link stands for.
function joinEdges(all: Edge[], into: Map<string, string>) {
  const parts = new Map<string, string[]>();
  const edges = new Map<string, Edge>();
  for (const e of all) {
    const [s, d] = [into.get(e.source) ?? e.source, into.get(e.target) ?? e.target];
    if (s === e.source && d === e.target) {
      edges.set(e.id, e);
      continue;
    }
    if (s === d) continue;
    const id = `~${s}>${d}${e.forwarded ? '>forwarded' : ''}`;
    const was = edges.get(id);
    parts.set(id, [...(parts.get(id) ?? []), e.id]);
    const union = (a: string[] | null | undefined, b: string[] | null | undefined) => [...new Set([...(a ?? []), ...(b ?? [])])].sort();
    edges.set(
      id,
      was
        ? {
            ...was,
            aggregate: true,
            connections: was.connections + e.connections,
            edge_ids: [...(was.edge_ids ?? []), ...(e.edge_ids ?? [])],
            name: was.name === e.name ? was.name : null,
            ports: union(was.ports, e.ports),
            rate_bps: was.rate_bps + e.rate_bps,
            status: was.status === 'healthy' || e.status === 'healthy' ? 'healthy' : 'stale',
            via: union(was.via, e.via),
            hidden: was.hidden?.length && e.hidden?.length ? union(was.hidden, e.hidden) : null,
          }
        : { ...e, id, source: s, target: d },
    );
  }
  return { edges: [...edges.values()], parts };
}

// The architecture lens's columns, left to right, by the role the server
// gives each card.
export const roles = ['entry', 'edge', 'apps', 'data', 'external'] as const;
type Role = (typeof roles)[number];
export const roleNames = { entry: 'Entry', edge: 'Edge', apps: 'Apps', data: 'Data', external: 'External' };

// A box is a card archFold gathers other cards into: ~box/external for a
// network's outside services, with a chip per organization, and
// ~box/<role> for the cards past a column's cap, with a chip per card.
const boxId = (role: string) => `~box/${role}`;
export const isBox = (id: string) => id.startsWith('~box/');
// The box shows the first boxShown chips, the rest on request; a column
// shows at most columnCap cards, those with the most links, and a box for
// the rest.
const boxShown = 6;
const columnCap = 8;
export type BoxChip = { name: string; count: number; node_id: string };
export const boxChips = (n: Node): BoxChip[] => JSON.parse(n.attributes?.chips ?? '[]');
export const boxMore = (n: Node) => boxChips(n).slice(boxShown);
export const boxFirst = (n: Node) => boxChips(n).slice(0, boxShown);

// archFold readies an architecture view: unless showHidden, it leaves out
// the plumbing links and the plumbing cards the server marks; it gathers
// two or more outside services into one box, and a column's cards past the
// cap, those with the fewest links, into another, with chips in name order
// and the Internet last. Links rank cards rather than traffic, so the same
// structure folds the same way on every poll and reload. Plumbing cards,
// when shown, take a column's slots only after the others. The selected
// node stays out of a box, and on the map. hidden names the plumbing kinds
// and counts the plumbing links and cards on the map while shown, with the
// cards gathered into a box apart; while hidden, the same counts say what
// showing them would add.
export function archFold(t: Topology, showHidden: boolean, selected?: string) {
  const all = t.edges ?? [];
  const plumbing = all.filter((e) => e.hidden?.length);
  const hidden = { links: plumbing.length, cards: 0, boxed: 0, kinds: [...new Set(plumbing.flatMap((e) => e.hidden!))].sort() };
  const keep = (n: Node) => !!selected && (n.node_id === selected || !!n.members?.includes(selected));
  let nodes = t.nodes ?? [];
  let edges = all;
  const folded = nodes.filter((n) => !keep(n) && n.plumbing);
  hidden.cards = folded.length;
  if (folded.some((n) => n.category === 'exporter')) hidden.kinds.push('exporters');
  if (!showHidden) {
    nodes = nodes.filter((n) => !folded.includes(n));
    const ids = new Set(nodes.map((n) => n.id));
    edges = all.filter((e) => !e.hidden?.length && ids.has(e.source) && ids.has(e.target));
  }
  const degree = new Map<string, number>();
  for (const e of all) for (const id of [e.source, e.target]) degree.set(id, (degree.get(id) ?? 0) + 1);
  const links = (n: Node) => degree.get(n.id) ?? 0;
  const byName = (a: BoxChip, b: BoxChip) => Number(a.name === 'Internet') - Number(b.name === 'Internet') || a.name.localeCompare(b.name);
  const boxes: Node[] = [];
  const into = new Map<string, string>();
  const gather = (role: (typeof roles)[number], ns: Node[], name: string, chips: BoxChip[]) => {
    const id = boxId(role);
    for (const n of ns) into.set(n.id, id);
    const alerted = ns.filter((n) => n.alert_count);
    boxes.push({
      id,
      node_id: '',
      key: `~${id}`,
      type: role === 'external' ? 'external' : 'group',
      role,
      parent_id: null,
      name,
      icon_url: null,
      status: rollup(ns),
      collapsed: false,
      child_count: ns.length,
      alert_count: alerted.reduce((a, n) => a + n.alert_count, 0),
      alert_severity: alerted[0]?.alert_severity,
      attributes: { caption: plural(ns.length, 'service'), chips: JSON.stringify(chips.sort(byName)) },
    });
  };
  const ext = nodes.filter((n) => n.type === 'external' && n.role === 'external' && !keep(n));
  if (ext.length >= 2) {
    const byOrg = new Map<string, Node[]>();
    for (const n of ext) byOrg.set(org(n) || n.name, [...(byOrg.get(org(n) || n.name) ?? []), n]);
    const chips = [...byOrg].map(([name, ns]) => ({
      name,
      count: ns.length,
      node_id: [...ns].sort((a, b) => links(b) - links(a) || a.key.localeCompare(b.key))[0].node_id,
    }));
    gather('external', ext, 'External services', chips);
  }
  for (const role of roles.filter((r) => r !== 'external')) {
    const column = nodes.filter((n) => n.role === role);
    if (column.length <= columnCap) continue;
    const ranked = [...column].sort(
      (a, b) =>
        Number(keep(b)) - Number(keep(a)) ||
        Number(!!a.plumbing) - Number(!!b.plumbing) ||
        links(b) - links(a) ||
        a.name.localeCompare(b.name) ||
        a.key.localeCompare(b.key),
    );
    const rest = ranked.slice(columnCap - 1).filter((n) => !keep(n));
    gather(role, rest, 'More services', rest.map((n) => ({ name: n.name, count: 1, node_id: n.node_id })));
  }
  if (!showHidden) {
    const shown = archFold(t, true, selected).hidden;
    [hidden.links, hidden.cards, hidden.boxed] = [shown.links, shown.cards, shown.boxed];
  }
  if (!boxes.length) return { topology: { ...t, nodes, edges }, parts: new Map<string, string[]>(), hidden };
  const joined = joinEdges(edges, into);
  if (showHidden) {
    hidden.boxed = folded.filter((n) => into.has(n.id)).length;
    hidden.cards -= hidden.boxed;
    hidden.links = joined.edges.filter((e) => e.hidden?.length).length;
  }
  return { topology: { ...t, nodes: [...nodes.filter((n) => !into.has(n.id)), ...boxes], edges: joined.edges }, parts: joined.parts, hidden };
}

// zoneName names a zone by its range: Private for RFC 1918 and unique local
// addresses, Shared for the carrier-grade NAT range, else Public.
export function zoneName(cidr: string) {
  const [a, b] = cidr.split('.').map(Number);
  const v6 = cidr.includes(':');
  const priv = v6 ? /^f[cd]/i.test(cidr) : a === 10 || (a === 172 && b >= 16 && b < 32) || (a === 192 && b === 168);
  const shared = !v6 && a === 100 && b >= 64 && b < 128;
  return `${priv ? 'Private' : shared ? 'Shared' : 'Public'} zone ${cidr}`;
}

export const isZone = (n: Node) => n.id.startsWith('~zone/');

// zoneFrames frames what of a network sits in one zone, the subnet traffic
// between its hosts runs over (their zone attribute): the hosts, the groups
// and workloads running only on them, and the devices on it, each zone
// tinted apart from the others in its network.
export function zoneFrames(nodes: Node[]): Node[] {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const zones = new Map<string, Node[]>();
  for (const n of nodes) {
    const z = n.attributes?.zone;
    const p = n.parent_id ? byId.get(n.parent_id) : undefined;
    if (!z || (n.parent_id && p?.type !== 'network')) continue;
    const id = `~zone/${n.parent_id ?? ''}/${z}`;
    zones.set(id, [...(zones.get(id) ?? []), n]);
  }
  const frames: Node[] = [];
  const into = new Map<string, string>();
  const tint = new Map<string, number>(); // next tint by network
  for (const id of [...zones.keys()].sort()) {
    const ns = zones.get(id)!;
    if (ns.length < 2) continue;
    const z = ns[0].attributes!.zone;
    const parent = ns[0].parent_id;
    const t = tint.get(parent ?? '') ?? 0;
    tint.set(parent ?? '', t + 1);
    for (const n of ns) into.set(n.id, id);
    frames.push({
      id,
      node_id: '',
      key: id,
      type: 'network',
      parent_id: parent,
      name: zoneName(z),
      icon_url: null,
      status: rollup(ns),
      collapsed: false,
      child_count: ns.length,
      alert_count: 0,
      attributes: { zone: z, tint: String(t % 4) },
    });
  }
  if (!frames.length) return nodes;
  return [...frames, ...nodes.map((n) => (into.has(n.id) ? { ...n, parent_id: into.get(n.id)! } : n))];
}

// outsideRegion gathers the externals beside the view's networks into one
// region, one frame per organization with more than one service there, so
// what lies outside reads apart from what is inside. Its services and
// organizations go busiest first, by the traffic of their links.
export function outsideRegion(nodes: Node[], edges: Edge[]): Node[] {
  // A private peer without an exporter is inside the network, though no
  // node there explains it; it stays beside the network.
  const ext = nodes.filter((n) => n.type === 'external' && !n.parent_id && org(n));
  if (ext.length === 0 || ext.length === nodes.filter((n) => !n.parent_id).length) return nodes;
  const traffic = new Map<string, number>();
  for (const e of edges) for (const id of [e.source, e.target]) traffic.set(id, (traffic.get(id) ?? 0) + e.rate_bps);
  const frame = (id: string, name: string, parent: string | null, count: number, icon: string | null = null): Node => ({
    id,
    node_id: '',
    key: id,
    type: 'external',
    parent_id: parent,
    name,
    icon_url: icon,
    status: 'healthy',
    collapsed: false,
    child_count: count,
    alert_count: 0,
    attributes: { caption: plural(count, 'service'), ...(parent ? { org: name } : {}) },
  });
  const byOrg = new Map<string, Node[]>();
  for (const n of ext) byOrg.set(org(n) || n.name, [...(byOrg.get(org(n) || n.name) ?? []), n]);
  const orgs = [...byOrg].filter(([, ns]) => ns.length > 1);
  const parentOf = new Map(ext.map((n) => [n.id, outsideId]));
  for (const [o, ns] of orgs) for (const n of ns) parentOf.set(n.id, `${outsideId}/${o}`);
  for (const [o, ns] of orgs) traffic.set(`${outsideId}/${o}`, ns.reduce((a, n) => a + (traffic.get(n.id) ?? 0), 0));
  const out = [
    ...orgs.map(([o, ns]) => frame(`${outsideId}/${o}`, o, outsideId, ns.length, ns.find((n) => n.icon_url)?.icon_url)),
    ...nodes.map((n) => (parentOf.has(n.id) ? { ...n, parent_id: parentOf.get(n.id)! } : n)),
  ];
  // Layout goes in key order, so the keys of what the region holds rank it.
  const ranked = out
    .filter((n) => n.parent_id?.startsWith(outsideId))
    .sort((a, b) => (traffic.get(b.id) ?? 0) - (traffic.get(a.id) ?? 0) || a.key.localeCompare(b.key));
  const rank = new Map(ranked.map((n, i) => [n.id, `${outsideId}/${String(i).padStart(4, '0')}`]));
  // An organization closed into one card counts its services.
  const services = ext.reduce((sum, n) => sum + (synthetic(n.id) ? n.child_count : 1), 0);
  // A service named as its organization is, such as a provider's published
  // range, is named by what it was looked up as, else as its addresses, so
  // it reads apart from the frame's head.
  const named = (n: Node) => {
    if (n.name !== org(n) || n.parent_id === outsideId) return n;
    const names = (n.attributes?.names ?? '').split(', ').filter(Boolean);
    return { ...n, name: names.length ? names[0] + (names.length > 1 ? ` +${names.length - 1}` : '') : `${n.name} addresses` };
  };
  return [
    frame(outsideId, 'Outside', null, services),
    ...out.map((n) => named(rank.has(n.id) ? { ...n, key: rank.get(n.id)! } : n)),
  ];
}

// clientsId is the region clientsRegion draws around the kinds of client
// that come in from outside the view's networks.
export const clientsId = '~clients';
export const isClients = (n: Node) => n.type === 'external' && !!n.attributes?.clients;

// clientsRegion gathers the kinds of client beside the view's networks, such
// as Internet and VPN clients, into one region apart from Outside, busiest
// first, each with the total traffic of its links. Each card the clients
// enter at gets the ports they reach as its entry attribute; a gateway that
// forwards them gets the ports it forwards them to as its routes attribute.
export function clientsRegion(nodes: Node[], edges: Edge[]): Node[] {
  const ids = new Set(nodes.filter(isClients).map((n) => n.id));
  if (!ids.size) return nodes;
  const traffic = new Map<string, number>();
  const entry = new Map<string, Set<string>>();
  const routes = new Map<string, Set<string>>();
  for (const e of edges) {
    if (!ids.has(e.source)) continue;
    traffic.set(e.source, (traffic.get(e.source) ?? 0) + e.rate_bps);
    const to = e.forwarded ? routes : entry;
    if (!ids.has(e.target)) to.set(e.target, new Set([...(to.get(e.target) ?? []), ...(e.ports ?? [])]));
  }
  const byPort = (s?: Set<string>) => [...(s ?? [])].sort((a, b) => Number(a.split('/')[1]) - Number(b.split('/')[1])).join(',');
  const top = nodes.filter((n) => !n.parent_id);
  const kinds = top.filter((n) => ids.has(n.id)).sort((a, b) => (traffic.get(b.id) ?? 0) - (traffic.get(a.id) ?? 0) || a.key.localeCompare(b.key));
  const region = kinds.length > 0 && kinds.length < top.length;
  const rank = new Map(kinds.map((n, i) => [n.id, `${clientsId}/${String(i).padStart(4, '0')}`]));
  const out = nodes.map((n) => {
    if (ids.has(n.id))
      return {
        ...n,
        ...(region && rank.has(n.id) ? { parent_id: clientsId, key: rank.get(n.id)! } : {}),
        attributes: { ...n.attributes, total: fmtRate(traffic.get(n.id) ?? 0) },
      };
    const [ports, routed] = [byPort(entry.get(n.id)), byPort(routes.get(n.id))];
    return ports || routed
      ? { ...n, attributes: { ...n.attributes, ...(ports && { entry: ports }), ...(routed && { routes: routed }) } }
      : n;
  });
  if (!region) return out;
  const frame: Node = {
    id: clientsId,
    node_id: '',
    key: clientsId,
    type: 'external',
    parent_id: null,
    name: 'Clients',
    icon_url: null,
    status: 'healthy',
    collapsed: false,
    child_count: kinds.length,
    alert_count: 0,
    attributes: { caption: 'incoming' },
  };
  return [frame, ...out];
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

// overlay matches VPN and overlay interface names. A link reaching an
// address on one says "via wg0" on the map; the panel lists every interface.
const overlay = /^(wg|tun|tap|tailscale|nb|wt\d|zt|vxlan|flannel|cilium|cali|weave|ipsec|ppp|gre|nebula)/;

// routeChips says how a link gets there: forwarded by a gateway, or via an
// overlay interface.
export function routeChips(e: Edge) {
  return [...(e.forwarded ? ['forwarded'] : []), ...(e.via ?? []).filter((v) => overlay.test(v)).map((v) => `via ${v}`)];
}

// chips are a link label's chips; a forwarded link's say so first.
export function chips(e: Edge) {
  return e.forwarded ? [...routeChips(e), ...portChips(e)] : [...portChips(e), ...routeChips(e)];
}

// edgeLabel is the label's text; it also sizes ELK's label box.
export function edgeLabel(e: Edge) {
  return [e.name, ...chips(e)].filter(Boolean).join(' ');
}

// layout places a view's nodes and routes its links with ELK in a worker.
// Each frame's contents are laid out on their own, then its parent's level
// with the frame as one box of that size, so opening or closing a frame only
// resizes it. A link that crosses a frame's border is split at a port on
// that border, each piece laid out in the level it runs through, and the
// pieces joined into one route. Nodes go in key order and keep it within
// their layer, so the same view always lands in the same place. was holds
// the last layout's boxes and parents: a level whose cards all sat there
// before keeps their layers, their order and their place across the flow,
// and a card that grew or shrank pushes the cards after it in its layer
// aside; a level with new cards is laid out afresh. cache holds the view's
// laid-out levels by their input, so a frame that did not change keeps its
// contents exactly. Node positions are relative to the parent frame, as
// React Flow expects; link routes are absolute. columns, for the
// architecture lens, puts each card in the column of its role, links
// without labels, and lays every view out afresh.
export async function layout(
  nodes: Node[],
  edges: Edge[],
  frames: Set<string>,
  direction: Direction,
  was?: { boxes: Map<string, Box>; parents: Map<string, string | null> },
  cache?: Map<string, ElkNode>,
  columns = false,
  width = 240,
): Promise<Layout> {
  if (columns) was = undefined;
  const column = (id: string) => {
    const r = roles.indexOf((nodes.find((n) => n.id === id)?.role ?? 'apps') as (typeof roles)[number]);
    return { 'elk.partitioning.partition': String(r) };
  };
  const level = {
    'elk.algorithm': 'layered',
    'elk.direction': elkDirection[direction],
    'elk.layered.considerModelOrder.strategy': 'PREFER_NODES',
    'elk.layered.crossingMinimization.forceNodeModelOrder': 'true',
    'elk.layered.spacing.nodeNodeBetweenLayers': '64',
    'elk.layered.spacing.edgeNodeBetweenLayers': '24',
    'elk.spacing.nodeNode': '28',
    'elk.spacing.edgeNode': '20',
    'elk.spacing.edgeEdge': '14',
    'elk.spacing.edgeLabel': '4',
    'elk.spacing.componentComponent': '48',
    'elk.edgeRouting': 'ORTHOGONAL',
    'elk.edgeLabels.placement': 'CENTER',
  };
  // Instances of one name side by side go newest first: they rank by the
  // first of their keys and then by when each started, latest first.
  const order = new Map<string, string>();
  const same = new Map<string, Node[]>();
  for (const n of nodes) if (n.attributes?.started) same.set(`${n.parent_id}\u0000${n.name}`, [...(same.get(`${n.parent_id}\u0000${n.name}`) ?? []), n]);
  for (const ns of same.values()) {
    const first = ns.map((n) => n.key).sort()[0];
    [...ns]
      .sort((a, b) => b.attributes!.started.localeCompare(a.attributes!.started))
      .forEach((n, i) => order.set(n.id, `${first}#${String(i).padStart(4, '0')}`));
  }
  const key = (n: Node) => order.get(n.id) ?? n.key;
  const sorted = [...nodes].sort((a, b) => key(a).localeCompare(key(b)));
  const rank = new Map(sorted.map((n, i) => [n.id, i]));
  const elkNodes = new Map<string, ElkNode>();
  for (const n of sorted) {
    elkNodes.set(n.id, {
      id: n.id,
      ...nodeSize(n, frames.has(n.id), width),
      layoutOptions: frames.has(n.id)
        ? {
            ...level,
            'elk.padding': '[top=56,left=24,bottom=24,right=24]',
            'elk.portConstraints': 'FIXED_SIDE',
            // Links come in and go out below the frame's head.
            'elk.spacing.portsSurrounding': '[top=56,left=0,bottom=0,right=0]',
            // Each layer starts at the frame's head, not centred below it.
            'elk.layered.nodePlacement.bk.fixedAlignment': 'LEFTUP',
          }
        : undefined,
      children: [],
      ports: [],
      edges: [],
    });
  }
  const root: ElkNode = {
    id: '__root',
    // Columns order each column's cards to cross fewer links, with key
    // order only breaking ties; the same cards and links still lay out the
    // same way every time. The links into or out of a card meet at one
    // point on its side, so they run together as a trunk.
    layoutOptions: columns
      ? {
          ...level,
          'elk.partitioning.activate': 'true',
          'elk.separateConnectedComponents': 'false',
          'elk.layered.spacing.nodeNodeBetweenLayers': '80',
          'elk.layered.mergeEdges': 'true',
          'elk.layered.crossingMinimization.forceNodeModelOrder': 'false',
          'elk.layered.considerModelOrder.strategy': 'NODES_AND_EDGES',
          'elk.layered.considerModelOrder.crossingCounterNodeInfluence': '0.001',
          'elk.layered.considerModelOrder.crossingCounterPortInfluence': '0.001',
        }
      : { ...level, 'elk.layered.compaction.connectedComponents': 'true', 'elk.aspectRatio': '1.6' },
    children: [],
    edges: [],
  };
  const parent = new Map(sorted.map((n) => [n.id, n.parent_id && elkNodes.has(n.parent_id) ? n.parent_id : null]));
  for (const n of sorted) (elkNodes.get(parent.get(n.id)!) ?? root).children!.push(elkNodes.get(n.id)!);

  // chain lists a node and the frames around it, innermost first.
  const chain = (id: string) => {
    const out: string[] = [];
    for (let p: string | null = id; p; p = parent.get(p) ?? null) out.push(p);
    return out;
  };
  // Sorted, so a patched view lays out like a fresh snapshot.
  const pieces = new Map<string, string[]>();
  // The node or link each border port is for, so ports go in their nodes'
  // key order: ELK places a frame's cards in the order of the ports their
  // links come by.
  const portEnd = new Map<string, string>();
  // A link from a service outside into the view's networks, such as an
  // old inbound one, is laid out the other way, as the outbound links to
  // Outside are, so it comes in on the side facing Outside instead of
  // wrapping around the frames; its route is turned back after. So is a
  // link from a column to one left of it, such as a secrets store calling
  // an app, so it doesn't cut back through the columns between.
  const node = new Map(nodes.map((n) => [n.id, n]));
  const away = (id: string) => node.get(id)?.type === 'external' && !isClients(node.get(id)!);
  const role = (id: string) => node.get(id)?.role ?? 'apps';
  const back = (e: Edge) => columns && roles.indexOf(role(e.source) as Role) > roles.indexOf(role(e.target) as Role);
  const against = new Set(edges.filter(back).map((e) => e.id));
  const turned = new Set(edges.filter((e) => (away(e.source) && !away(e.target)) || against.has(e.id)).map((e) => e.id));
  // In columns, a link between two cards of one column is left out of the
  // layout, which would give the column a layer per hop, and drawn beside
  // the column after.
  const beside = columns ? edges.filter((e) => role(e.source) === role(e.target)).sort((a, b) => a.id.localeCompare(b.id)) : [];
  for (const e of [...edges].sort((a, b) => a.id.localeCompare(b.id))) {
    if (beside.includes(e)) continue;
    const [source, target] = turned.has(e.id) ? [e.target, e.source] : [e.source, e.target];
    const up = chain(source);
    const down = chain(target);
    // top is the innermost frame holding both ends, or null for the root.
    const top = up.find((id) => down.includes(id)) ?? null;
    const climb = top ? up.slice(0, up.indexOf(top)) : up;
    const descend = top ? down.slice(0, down.indexOf(top)) : down;
    // A link enters a frame on the side facing the flow and leaves on the
    // far side, so the level around the frame sees the same flow whether it
    // is open or closed. The links of one card inside a frame share its port
    // and the piece to it, so what a frame holds lays out the same wherever
    // its links go outside: another box opening or closing leaves it as is.
    const port = (frame: string, out: boolean, end: string) => {
      const id = `${end}${out ? '>' : '<'}${frame}`;
      portEnd.set(id, end);
      const f = elkNodes.get(frame)!;
      if (!f.ports!.some((p) => p.id === id))
        f.ports!.push({ id, width: 1, height: 1, layoutOptions: { 'elk.port.side': sides[direction][out ? 1 : 0] } });
      return id;
    };
    const ids: string[] = [];
    const piece = (inside: string | null, from: string, to: string, label = false) => {
      const id = label ? `${e.id}#top` : `${from}~${to}`;
      ids.push(id);
      const level = inside ? elkNodes.get(inside)! : root;
      if (level.edges!.some((x) => x.id === id)) return;
      const text = edgeLabel(e);
      level.edges!.push({
        id,
        sources: [from],
        targets: [to],
        // Room for "ports  rate" (or "N connections") so labels never sit on cards.
        labels: label && !columns ? [{ id: `${e.id}:l`, text, width: (text.length + (isUnix(e) ? 15 : 9)) * 6.4 + 20, height: 22 }] : [],
      });
    };
    // Out of the source's frames, across the level holding both ends, and
    // into the target's frames; an end that is itself the top frame joins
    // through a port on its own border.
    let from = climb[0] ?? port(top!, false, e.id);
    for (const f of climb.slice(1)) {
      const p = port(f, true, source);
      piece(f, from, p);
      from = p;
    }
    const entries = descend.slice(1).map((f) => port(f, false, target));
    piece(top, from, entries.at(-1) ?? descend[0] ?? port(top!, true, e.id), true);
    for (let i = descend.length - 1; i >= 1; i--) piece(descend[i], entries[i - 1], i === 1 ? descend[0] : entries[i - 2]);
    pieces.set(e.id, ids);
  }

  // Along the flow and across it.
  const [flow, across] = direction === 'right' || direction === 'left' ? (['x', 'y'] as const) : (['y', 'x'] as const);
  const span = { x: 'width', y: 'height' } as const;
  // seed places a level's cards for ELK's interactive strategies: layers as
  // they were, and each card where it was across the flow, moved by the
  // growth of the cards before it in its layer.
  const seed = (kids: ElkNode[]) => {
    const old = (k: ElkNode) => was!.boxes.get(k.id)!;
    const layer = new Map<string, number>();
    let n = -1;
    let end = -Infinity;
    for (const k of [...kids].sort((a, b) => old(a)[flow] - old(b)[flow])) {
      if (old(k)[flow] >= end) n++;
      end = Math.max(end, old(k)[flow] + old(k)[span[flow]]);
      layer.set(k.id, n);
    }
    const at = new Map(kids.map((k) => [k.id, old(k)[across]]));
    for (const k of kids) {
      const grew = k[span[across]]! - old(k)[span[across]];
      if (grew)
        for (const o of kids)
          if (layer.get(o.id) === layer.get(k.id) && old(o)[across] >= old(k)[across] + old(k)[span[across]])
            at.set(o.id, at.get(o.id)! + grew);
    }
    return kids
      .map((k) => ({ k, layer: layer.get(k.id)!, at: at.get(k.id)! }))
      .sort((a, b) => a.layer - b.layer || a.at - b.at)
      .map(({ k, layer, at }) => ({ ...k, [flow]: layer * 1e5, [across]: at }));
  };

  // Each level is laid out after the frames in it, so their sizes and
  // border ports are known; positions and routes are relative to the level.
  const boxes = new Map<string, Box>();
  const laid = new Map<string, { at: string; edge: ElkExtendedEdge }>();
  const run = async (g: ElkNode): Promise<void> => {
    const kids = g.children!;
    await Promise.all(kids.filter((k) => frames.has(k.id)).map(run));
    // In id order, so the same contents make the same input whichever
    // links came first.
    const byId = (a: { id: string }, b: { id: string }) => a.id.localeCompare(b.id);
    const at = (p: { id: string }) => rank.get(portEnd.get(p.id) ?? '') ?? Infinity;
    g.ports?.sort((a, b) => at(a) - at(b) || byId(a, b));
    g.edges?.sort(byId);
    const id = g === root ? null : g.id;
    const seeded = was && kids.length > 0 && kids.every((k) => was.boxes.has(k.id) && (was.parents.get(k.id) ?? null) === id);
    const flat = (k: ElkNode): ElkNode => ({
      id: k.id,
      width: k.width,
      height: k.height,
      ports: k.ports,
      layoutOptions: frames.has(k.id) ? { 'elk.portConstraints': 'FIXED_POS' } : columns ? column(k.id) : undefined,
    });
    // The top level, laid out afresh, starts each layer at its head, so
    // Outside's head sits level with the network's beside it wherever their
    // links happen to be: ELK's own placement lines boxes up by their links.
    const head = g === root && !seeded && !columns;
    const graph: ElkNode = {
      id: g.id,
      ports: g.ports,
      layoutOptions: head
        ? { ...g.layoutOptions, 'elk.layered.nodePlacement.strategy': 'INTERACTIVE' }
        : seeded
        ? {
            ...g.layoutOptions,
            'elk.separateConnectedComponents': 'false',
            'elk.layered.cycleBreaking.strategy': 'INTERACTIVE',
            'elk.layered.layering.strategy': 'INTERACTIVE',
            'elk.layered.crossingMinimization.strategy': 'INTERACTIVE',
            'elk.layered.nodePlacement.strategy': 'INTERACTIVE',
            // Ordered by where a card starts, not its centre, so a card
            // that grew keeps its place among the links beside it.
            'elk.layered.interactiveReferencePoint': 'TOP_LEFT',
          }
        : g.layoutOptions,
      children: seeded
        ? seed(kids).map((k) => ({ ...flat(k), x: k.x, y: k.y }))
        : kids.map((k) => (head ? { ...flat(k), [across]: 0 } : flat(k))),
      edges: g.edges,
    };
    // A level whose cards, sizes, ports and links are as they were in an
    // earlier layout of the view keeps that layout exactly.
    const key = JSON.stringify([
      g.id,
      kids.map((k) => [k.id, k.width, k.height, k.ports?.map((p) => [p.id, p.x, p.y]).sort(), columns && column(k.id)]),
      g.ports?.map((p) => p.id),
      g.edges?.map((e) => [e.id, e.sources, e.targets, e.labels?.[0]?.width]),
    ]);
    // ELK takes ports on a graph only when it isn't the top one.
    const wrap: ElkNode = { id: '__wrap', layoutOptions: { 'elk.hierarchyHandling': 'SEPARATE_CHILDREN' }, children: [graph] };
    const out = cache?.get(key) ?? (await elk.layout(wrap)).children![0];
    cache?.set(key, out);
    Object.assign(g, { width: out.width, height: out.height, ports: out.ports });
    for (const c of out.children ?? []) boxes.set(c.id, { x: c.x ?? 0, y: c.y ?? 0, width: c.width ?? 0, height: c.height ?? 0 });
    for (const e of out.edges ?? []) laid.set(e.id, { at: g.id, edge: e });
  };
  await run(root);

  // A level's origin on the canvas.
  const origin = (id: string): XY => {
    const b = boxes.get(id);
    if (!b) return { x: 0, y: 0 };
    const o = origin(parent.get(id) ?? '');
    return { x: o.x + b.x, y: o.y + b.y };
  };
  const routes = new Map<string, Route>();
  for (const [id, ids] of pieces) {
    const points: XY[] = [];
    let label: XY | undefined;
    for (const pid of ids) {
      const { at, edge: e } = laid.get(pid) ?? {};
      const s = e?.sections?.[0];
      if (!s) {
        points.length = 0;
        break;
      }
      const o = origin(at!);
      for (const p of [s.startPoint, ...(s.bendPoints ?? []), s.endPoint]) {
        const last = points.at(-1);
        const q = { x: o.x + p.x, y: o.y + p.y };
        if (!last || Math.abs(last.x - q.x) + Math.abs(last.y - q.y) > 2) points.push(q);
      }
      const l = e!.labels?.[0];
      if (l?.x != null) label = { x: o.x + l.x + (l.width ?? 0) / 2, y: o.y + (l.y ?? 0) + (l.height ?? 0) / 2 };
    }
    if (turned.has(id)) points.reverse();
    if (points.length) routes.set(id, { points, label, ...(against.has(id) && { back: true }) });
  }
  // A link within a column leaves its source's right side and comes back
  // into its target's, through a lane just right of the column; each link
  // of a column gets its own lane.
  const lanes = new Map<number, number>();
  for (const e of beside) {
    const [a, b] = [boxes.get(e.source), boxes.get(e.target)];
    if (!a || !b) continue;
    const right = Math.max(a.x + a.width, b.x + b.width);
    const lane = lanes.get(right) ?? 0;
    lanes.set(right, lane + 1);
    const x = right + 12 + lane * 8;
    const [ay, by] = [a.y + a.height / 2, b.y + b.height / 2];
    routes.set(e.id, { points: [{ x: a.x + a.width, y: ay }, { x, y: ay }, { x, y: by }, { x: b.x + b.width, y: by }] });
  }
  return { boxes, routes };
}
