import {
  BaseEdge,
  EdgeLabelRenderer,
  getBezierPath,
  Handle,
  Position,
  type Edge as FlowEdge,
  type EdgeProps,
  type Node as FlowNode,
  type NodeProps,
} from '@xyflow/react';
import { BellRing, ChevronDown, ChevronRight, LogIn } from 'lucide-react';
import { useState } from 'react';
import type { Edge, Node } from '../api';
import { fmtClock, fmtRate, midTrim, NodeIcon, plural, severityClass } from '../components/ui';
import type { Direction, Lens } from '../prefs';
import { boxFirst, boxMore, type BoxChip, isUnix, isZone, outsideId, chips, stubLabel, type Route, type XY } from './layout';

// onToggle opens a node in place or closes it; open says it was opened
// that way, so it can be closed.
// label is the card's name as shown, when it differs from the name.
// hidden counts the system services left out of an open frame.
// idle counts its stopped and scheduled workloads, folded into one line
// unless shown; onIdle shows or folds them.
// onChip selects a stored node from a chip of the External services card.
export type NodeData = {
  node: Node;
  dir: Direction;
  lens: Lens;
  open?: boolean;
  onToggle?: (n: Node) => void;
  label?: Label;
  hidden?: number;
  idle?: Idle;
  onIdle?: (frame: string) => void;
  onChip?: (nodeId: string) => void;
};
export type Idle = { stopped: number; scheduled: number; shown: boolean };
// noData: a replayed moment when the exporter that counts the link's
// traffic had not reported. focused: the link has keyboard focus.
// onPick selects the link, from a click on its label.
export type EdgeData = { edge: Edge; route?: Route; noData?: boolean; focused?: boolean; onPick?: (id: string) => void };
export type MapNode = FlowNode<NodeData>;
export type MapEdge = FlowEdge<EdgeData>;

const sides: Record<Direction, [Position, Position]> = {
  right: [Position.Left, Position.Right],
  left: [Position.Right, Position.Left],
  down: [Position.Top, Position.Bottom],
  up: [Position.Bottom, Position.Top],
};

function Handles({ dir }: { dir: Direction }) {
  const [target, source] = sides[dir];
  return (
    <>
      <Handle type="target" position={target} isConnectable={false} />
      <Handle type="source" position={source} isConnectable={false} />
    </>
  );
}

export const canExpand = (n: Node) => n.collapsed && n.child_count > 0 && n.type !== 'stub';

function ToggleButton({ data, close }: { data: NodeData; close?: boolean }) {
  if (!data.onToggle || (close ? !data.open : !canExpand(data.node))) return null;
  return (
    <button
      className="expand nodrag"
      // Reached by Tab within the map, not the page's own sequence.
      tabIndex={-1}
      title={close ? `Close ${data.node.name}` : `Show what is inside ${data.node.name}`}
      onClick={(e) => {
        e.stopPropagation();
        data.onToggle!(data.node);
      }}
    >
      {close ? <ChevronDown size={15} /> : <ChevronRight size={15} />}
    </button>
  );
}

// inside counts what a node holds: a host holds every workload on it in the
// host lens, but only its ungrouped workloads in the service lens.
export const inside = (n: Node, lens: Lens) =>
  n.type !== 'host' ? `${n.child_count} inside` : lens === 'host' ? plural(n.child_count, 'workload') : `${n.child_count} ungrouped`;

// room is the width a card has for its name, in pixels: less with the
// expand button.
// A card's name gets its width less the icon, status dot, gaps, padding
// and border, and less the expand button when it has one.
const room = (n: Node, card: number) => card - 86 - (canExpand(n) ? 34 : 0);

let ctx: CanvasRenderingContext2D | null | undefined;
// textWidth measures a card name in the card's font.
function textWidth(s: string) {
  ctx ??= document.createElement('canvas').getContext('2d');
  if (!ctx) return s.length * 7.5;
  ctx.font = `500 14px ${getComputedStyle(document.documentElement).fontFamily}`;
  return ctx.measureText(s).width;
}

// roomyWidth is the card width that fits every name at 16px, between the
// usual 240 and 340.
export function roomyWidth(nodes: Node[]) {
  const need = nodes.map((n) => (n.type === 'stub' ? 0 : (textWidth(n.name) * 16) / 14 + 240 - room(n, 240)));
  return Math.min(340, Math.max(240, Math.ceil(Math.max(0, ...need)) + 4));
}

const sep = /[-_.:/@ ]/;

// Label is a card's shown name, small when set in the smaller font.
export type Label = { text: string; small?: boolean };

// cardLabels returns the shown name of each card whose name does not fit.
// Next to siblings that share its start or end, such as deploys named
// app-web-<sha> and app-jobs-<sha> or units named *.service, it shows the
// whole words that differ and then as many neighbouring words as fit, the
// end first; a shared extension such as ".service" is left off without an
// ellipsis, and then also from siblings that fit, so a frame's units show
// it all or none. Other names keep their start and end. When the label at
// 12px shows more of the name than at 14px, it is set at 12px.
// card is the cards' width and px the name's font size.
export function cardLabels(nodes: Node[], card = 240, px = 14, width: (s: string) => number = textWidth): Map<string, Label> {
  const fits = (n: Node, s: string, size: number) => (width(s) * size) / 14 <= room(n, card);
  const siblings = new Map<string | null, Node[]>();
  for (const n of nodes) siblings.set(n.parent_id, [...(siblings.get(n.parent_id) ?? []), n]);
  const out = new Map<string, Label>();
  for (const n of nodes) {
    if (n.type === 'stub' || fits(n, n.name, px)) continue;
    const text = shorten(n.name, siblings.get(n.parent_id)!, (s) => fits(n, s, px));
    const smaller = shorten(n.name, siblings.get(n.parent_id)!, (s) => fits(n, s, px - 2));
    const kept = (t: string) => t.replaceAll('…', '').replace(/\.[a-z]+$/i, '').length;
    out.set(n.id, kept(smaller) > kept(text) ? { text: smaller, small: true } : { text });
  }
  for (const group of siblings.values()) {
    const dropped = new Set(
      group.flatMap((n) => {
        const [l, x] = [out.get(n.id), ext(n.name)];
        return l && x && !l.text.endsWith(x) ? [x] : [];
      }),
    );
    const shown = new Set(group.map((n) => out.get(n.id)?.text ?? n.name));
    for (const n of group) {
      const x = ext(n.name);
      if (n.type === 'stub' || out.has(n.id) || !x || !dropped.has(x)) continue;
      const text = n.name.slice(0, -x.length);
      if (!shown.has(text)) out.set(n.id, { text });
    }
  }
  return out;
}

const ext = (name: string) => name.match(/\.[a-z]+$/i)?.[0];

function shorten(name: string, siblings: Node[], fits: (s: string) => boolean) {
  if (fits(name)) return name;
  let pre = 0;
  let suf = 0;
  for (const s of siblings) {
    if (s.name === name) continue;
    let i = 0;
    while (i < name.length && name[i] === s.name[i]) i++;
    let j = 0;
    while (j < name.length - i && j < s.name.length && name.at(-1 - j) === s.name.at(-1 - j)) j++;
    pre = Math.max(pre, i);
    suf = Math.max(suf, j);
  }
  while (pre > 0 && !sep.test(name[pre - 1])) pre--;
  while (suf > 0 && !sep.test(name[name.length - suf])) suf--;
  if (pre + suf === 0 || pre + suf >= name.length) return trimToFit(name, '', fits);
  // A shared suffix ending in an extension, such as ".service", ends the
  // label there without an ellipsis.
  const dot = name.lastIndexOf('.');
  const end = suf && dot >= name.length - suf && /^\.[a-z]+$/i.test(name.slice(dot)) ? dot : name.length;
  const label = (a: number, b: number) => (a > 0 ? '…' : '') + name.slice(a, b) + (b < end ? '…' : '');
  let [a, b] = [pre, name.length - suf];
  // The differing words alone too long: drop words from their start.
  while (!fits(label(a, b))) {
    const next = name.slice(a, b).search(sep);
    if (next <= 0 || a + next + 1 >= b) break;
    a += next + 1;
  }
  if (!fits(label(a, b))) return trimToFit(name.slice(a, b), '…', fits);
  // Add the next word after, then the one before, while the label fits.
  for (let grew = true; grew; ) {
    grew = false;
    if (b < end) {
      const i = name.slice(b + 1, end).search(sep);
      const r = i < 0 ? end : b + 1 + i;
      if (fits(label(a, r))) [b, grew] = [r, true];
    }
    if (a > 0) {
      const l = Math.max(...[...name.slice(0, a - 1)].map((c, i) => (sep.test(c) ? i + 1 : 0)), 0);
      if (fits(label(l, b))) [a, grew] = [l, true];
    }
  }
  return label(a, b);
}

// trimToFit keeps the start and end of s, after lead, as far as fits.
function trimToFit(s: string, lead: string, fits: (s: string) => boolean) {
  for (let max = s.length; max > 2; max--) if (fits(lead + midTrim(s, max))) return lead + midTrim(s, max);
  return lead + midTrim(s, 2);
}

// AlertBadge counts the firing alerts on a node, and inside it while it is
// closed, in the colour of the most severe.
function AlertBadge({ n }: { n: Node }) {
  if (!n.alert_count) return null;
  return (
    <span className={`alert-badge ${severityClass(n.alert_severity)}`} title={alertsText(n)}>
      <BellRing size={11} />
      {n.alert_count}
    </span>
  );
}

export const alertsText = (n: Node) =>
  `${plural(n.alert_count, 'firing alert')}${n.alert_severity ? `, most severe ${n.alert_severity}` : ''}`;

// kind is a card's second line. An organization closed into one card counts
// its services; an outside service outside a frame of its organization
// names the organization.
const workloadKinds: Record<string, string> = { systemd: 'systemd unit', k8s: 'kubernetes' };

const kind = (n: Node, lens: Lens, framed: boolean) => {
  if (lens === 'architecture' && n.attributes?.caption) return n.attributes.caption;
  if (n.attributes?.clients) return `clients · ${n.attributes.total ?? fmtRate(0)}`;
  if (n.collapsed && n.child_count > 0) return n.attributes?.caption ?? `${n.type} · ${inside(n, lens)}`;
  if (likely(n)) return `${n.type} · a guess`;
  // The kind tells apart a unit and a process of the same name on a host,
  // and the tag or start time instances of one app.
  const k = n.type === 'workload' ? n.attributes?.kind : undefined;
  // A commit hash tag shows as its first 7 digits, as git does.
  const tag = n.attributes?.tag;
  if (k && tag) return `${workloadKinds[k] ?? k} · ${/^[0-9a-f]{12,}$/i.test(tag) ? tag.slice(0, 7) : midTrim(tag, 14)}`;
  if (n.attributes?.last_run) return `scheduled · ran ${when(n.attributes.last_run)}`;
  if (n.attributes?.stopped) return `stopped · ${when(n.attributes.stopped)}`;
  const started = n.attributes?.started;
  if (k && started) return `${workloadKinds[k] ?? k} · ${when(started)}`;
  if (k) return `workload · ${workloadKinds[k] ?? k}`;
  const o = n.attributes?.org;
  return o && !framed && o !== n.name && o !== 'Internet' ? `${n.type} · ${o}` : n.type;
};

// when is a time on a card: the clock, or the day once older than a day, to
// fit.
const when = (t: string) =>
  Date.now() - Date.parse(t) > 20 * 3600_000
    ? new Date(t).toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
    : fmtClock(t, { bare: true });

// likely: an external named after the one provider whose ranges its network
// holds, though no range holds all of it.
const likely = (n: Node) => n.attributes?.match === 'likely';

export function CardNode({ data, selected }: NodeProps<MapNode>) {
  const n = data.node;
  const stack = (n.type === 'group' || n.type === 'network') && n.collapsed;
  return (
    <div
      className={`card ${n.status} ${stack ? 'stack' : ''} ${likely(n) ? 'likely' : ''} ${n.attributes?.last_run ? 'scheduled' : ''} ${selected ? 'selected' : ''}`}
      title={likely(n) ? `Guessed from ${n.attributes!.provider}'s published IP ranges` : undefined}
    >
      <Handles dir={data.dir} />
      <ToggleButton data={data} />
      <span className="icon">
        <NodeIcon node={n} />
      </span>
      <span className="text">
        <b title={n.name} className={data.label?.small ? 'small' : undefined}>
          {data.label?.text ?? n.name}
        </b>
        <small>{kind(n, data.lens, !!n.parent_id && n.parent_id !== outsideId)}</small>
      </span>
      <i className="dot" title={n.status} />
      <AlertBadge n={n} />
      <EntryBadge n={n} />
    </div>
  );
}

// EntryBadge marks a card clients from outside the network come in at: with
// the ports they reach, a non-TCP one with its protocol, such as :443/udp,
// or "routes" for a gateway that forwards them on.
function EntryBadge({ n }: { n: Node }) {
  const ports = n.attributes?.entry?.split(',') ?? [];
  const routes = n.attributes?.routes?.split(',') ?? [];
  if (!ports.length && !routes.length) return null;
  const shown = ports.map((p) => (p.startsWith('tcp/') ? `:${p.slice(4)}` : `:${p.split('/').reverse().join('/')}`));
  const list = (l: string[]) => l.map((p) => p.replace('/', ' ').toUpperCase()).join(', ');
  const title = [
    ports.length ? `Entry point: clients come in on ${list(ports)}` : '',
    routes.length ? `Routes clients on to ${list(routes)}` : '',
  ];
  return (
    <span className="entry-badge" title={title.filter(Boolean).join('\n')}>
      <LogIn size={11} />
      {shown.length > 2 ? `${shown.slice(0, 2).join(' ')} +${shown.length - 2}` : shown.join(' ')}
      {routes.length > 0 && (shown.length ? ' routes' : 'routes')}
    </span>
  );
}

export function FrameNode({ data, selected }: NodeProps<MapNode>) {
  const n = data.node;
  return (
    <div className={`frame ${n.status} ${selected ? 'selected' : ''} ${isZone(n) ? `zone tint-${n.attributes?.tint}` : ''}`}>
      <Handles dir={data.dir} />
      <div className="frame-head">
        <ToggleButton data={data} close />
        <NodeIcon node={n} size={16} />
        <b>{n.name}</b>
        {!isZone(n) && <small>{n.attributes?.caption ?? n.type}</small>}
        {n.status !== 'healthy' && <span className={`pill ${n.status}`}>{n.status}</span>}
        <AlertBadge n={n} />
        {!!data.hidden && <small className="frame-hidden">{plural(data.hidden, 'system service')} hidden</small>}
        {data.idle && (
          <button
            className="frame-idle nodrag"
            tabIndex={-1}
            aria-expanded={data.idle.shown}
            onClick={(e) => {
              e.stopPropagation();
              data.onIdle?.(n.id);
            }}
          >
            {[data.idle.stopped && `${data.idle.stopped} stopped`, data.idle.scheduled && `${data.idle.scheduled} scheduled`]
              .filter(Boolean)
              .join(', ')}
            {data.idle.shown ? ' · hide' : ' · show'}
          </button>
        )}
      </div>
    </div>
  );
}

// BoxNode is a card the architecture lens gathers others into: External
// services with a chip per organization, or a column's overflow with a chip
// per card, in name order, each selecting what it names. The chips past the
// first few open as a list on request.
export function BoxNode({ data, selected }: NodeProps<MapNode>) {
  const n = data.node;
  const more = boxMore(n);
  const [open, setOpen] = useState(false);
  const chip = (c: BoxChip) => (
    <button
      key={c.name + c.node_id}
      className="link-chip nodrag"
      tabIndex={-1}
      title={`${c.name}${c.count > 1 ? `, ${plural(c.count, 'service')}` : ''}: show it`}
      onClick={(ev) => {
        ev.stopPropagation();
        setOpen(false);
        data.onChip?.(c.node_id);
      }}
    >
      <span>{c.name}</span>
      {c.count > 1 && <small>{c.count}</small>}
    </button>
  );
  return (
    <div
      className={`card box ${n.status} ${selected ? 'selected' : ''} ${open ? 'open' : ''}`}
      onKeyDown={(ev) => open && ev.key === 'Escape' && (ev.stopPropagation(), setOpen(false))}
      onMouseLeave={() => setOpen(false)}
    >
      <Handles dir={data.dir} />
      <div className={`box-head ${n.status}`}>
        <span className="icon">
          <NodeIcon node={n} />
        </span>
        <span className="text">
          <b>{n.name}</b>
          <small>{n.attributes?.caption}</small>
        </span>
        <i className="dot" title={n.status} />
        <AlertBadge n={n} />
      </div>
      <div className="box-chips">
        {boxFirst(n).map(chip)}
        {more.length > 0 && (
          <button
            className="more link nodrag"
            tabIndex={-1}
            aria-expanded={open}
            onClick={(ev) => {
              ev.stopPropagation();
              setOpen(!open);
            }}
          >
            {open ? 'Show fewer' : `+${more.length} more`}
          </button>
        )}
      </div>
      {open && <div className="box-more nodrag nowheel">{more.map(chip)}</div>}
    </div>
  );
}

export function StubNode({ data, selected }: NodeProps<MapNode>) {
  return (
    <div className={`stub ${selected ? 'selected' : ''}`} title={`${data.node.name}, outside this view`}>
      <Handles dir={data.dir} />
      <span>{stubLabel(data.node)}</span>
    </div>
  );
}

// roundedPath draws ELK's orthogonal route with corners rounded as far as
// the segments allow, so links read as curves.
function roundedPath(pts: XY[], r = 36) {
  const towards = (a: XY, b: XY, d: number) => {
    const len = Math.hypot(b.x - a.x, b.y - a.y) || 1;
    return { x: a.x + ((b.x - a.x) * d) / len, y: a.y + ((b.y - a.y) * d) / len };
  };
  let d = `M${pts[0].x},${pts[0].y}`;
  for (let i = 1; i < pts.length - 1; i++) {
    const [p, c, n] = [pts[i - 1], pts[i], pts[i + 1]];
    const a = towards(c, p, Math.min(r, Math.hypot(c.x - p.x, c.y - p.y) / 2));
    const b = towards(c, n, Math.min(r, Math.hypot(n.x - c.x, n.y - c.y) / 2));
    d += ` L${a.x},${a.y} Q${c.x},${c.y} ${b.x},${b.y}`;
  }
  const last = pts[pts.length - 1];
  return `${d} L${last.x},${last.y}`;
}

// TrafficEdge: blue while traffic flows, grey dotted when stale; every link
// has the same width, and its motion speeds up with the rate. An idle link
// stays still. A Unix socket link has no rate: it shows its connection
// count and stays still.
export function TrafficEdge({ id, data, selected, markerEnd, ...pos }: EdgeProps<MapEdge>) {
  const route = data!.route;
  const [bezier, bx, by] = getBezierPath(pos);
  const path = route ? roundedPath(route.points) : bezier;
  const lx = route?.label?.x ?? bx;
  const ly = route?.label?.y ?? by;
  const e = data!.edge;
  const unix = isUnix(e);
  const rate = e.rate_bps ?? 0;
  const level = Math.min(4, Math.max(0, Math.log10(1 + rate) - 1.5));
  const moving = !unix && e.status !== 'stale' && rate >= 1 && !data!.noData;
  const ports = e.ports ?? [];
  const amount = data!.noData ? 'no data' : unix ? plural(e.connections, 'connection') : fmtRate(rate);
  return (
    <>
      <BaseEdge id={id} path={path} markerEnd={markerEnd} className={`flow-line ${e.status} ${data!.focused ? 'focused' : ''}`} />
      {moving && (
        <path
          d={path}
          className="flow-dash"
          style={{ animationDuration: `${(3.2 - level * 0.65).toFixed(2)}s` }}
        />
      )}
      <EdgeLabelRenderer>
        <div
          className={`edge-label nopan ${selected ? 'selected' : ''} ${data!.focused ? 'focused' : ''}`}
          style={{ transform: `translate(-50%, -50%) translate(${lx}px, ${ly}px)` }}
          onClick={(ev) => {
            ev.stopPropagation();
            data!.onPick?.(id);
          }}
          title={`${ports.join(', ')}${e.via?.length ? ` via ${e.via.join(', ')}` : ''}\n${unix || (e.connections === 0 && rate > 0) ? amount : `${amount}, ${plural(e.connections, 'connection')}`}`}
        >
          {e.name && <span className="name">{e.name}</span>}
          {chips(e).map((p) => (
            <span key={p} className={p === 'forwarded' ? 'chip forwarded' : 'chip'}>
              {p}
            </span>
          ))}
          <span className="rate">{amount}</span>
        </div>
      </EdgeLabelRenderer>
    </>
  );
}

// ArchEdge is the architecture lens's link: a thin line with an arrow, no
// label, rate or motion; a plumbing link, shown on request, is dashed, and
// one against the flow, such as a store calling an app, dotted.
export function ArchEdge({ id, data, markerEnd, ...pos }: EdgeProps<MapEdge>) {
  const route = data!.route;
  const e = data!.edge;
  const path = route ? roundedPath(route.points) : getBezierPath(pos)[0];
  return (
    <BaseEdge
      id={id}
      path={path}
      markerEnd={markerEnd}
      interactionWidth={28}
      className={`flow-line arch ${e.status} ${e.hidden?.length ? 'plumbing' : ''} ${route?.back ? 'against' : ''} ${data!.focused ? 'focused' : ''}`}
    />
  );
}

export const nodeTypes = { card: CardNode, frame: FrameNode, stub: StubNode, box: BoxNode };
export const edgeTypes = { traffic: TrafficEdge, arch: ArchEdge };
