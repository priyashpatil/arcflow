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
import { ChevronDown, ChevronRight } from 'lucide-react';
import type { Edge, Node } from '../api';
import { fmtRate, midTrim, NodeIcon, plural } from '../components/ui';
import type { Direction, Lens } from '../prefs';
import { isUnix, portChips, stubLabel, type Route, type XY } from './layout';

// onToggle opens a node in place or closes it; open says it was opened
// that way, so it can be closed.
export type NodeData = { node: Node; dir: Direction; lens: Lens; open?: boolean; onToggle?: (n: Node) => void };
export type EdgeData = { edge: Edge; route?: Route };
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

const kind = (n: Node, lens: Lens) => (n.collapsed && n.child_count > 0 ? `${n.type} · ${inside(n, lens)}` : n.type);

export function CardNode({ data, selected }: NodeProps<MapNode>) {
  const n = data.node;
  const stack = (n.type === 'group' || n.type === 'network') && n.collapsed;
  return (
    <div className={`card ${n.status} ${stack ? 'stack' : ''} ${selected ? 'selected' : ''}`}>
      <Handles dir={data.dir} />
      <span className="icon">
        <NodeIcon url={n.icon_url} type={n.type} />
      </span>
      <span className="text">
        <b title={n.name}>{midTrim(n.name, canExpand(n) && data.onToggle ? 15 : 18)}</b>
        <small>{kind(n, data.lens)}</small>
      </span>
      <i className="dot" title={n.status} />
      <ToggleButton data={data} />
    </div>
  );
}

export function FrameNode({ data, selected }: NodeProps<MapNode>) {
  const n = data.node;
  return (
    <div className={`frame ${n.status} ${selected ? 'selected' : ''}`}>
      <Handles dir={data.dir} />
      <div className="frame-head">
        <NodeIcon url={n.icon_url} type={n.type} size={16} />
        <b>{n.name}</b>
        <small>{n.type}</small>
        {n.status !== 'healthy' && <span className={`pill ${n.status}`}>{n.status}</span>}
        <ToggleButton data={data} close />
      </div>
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
  const moving = !unix && e.status !== 'stale' && rate >= 1;
  const ports = e.ports ?? [];
  const amount = unix ? plural(e.connections, 'connection') : fmtRate(rate);
  return (
    <>
      <BaseEdge id={id} path={path} markerEnd={markerEnd} className={`flow-line ${e.status}`} />
      {moving && (
        <path
          d={path}
          className="flow-dash"
          style={{ animationDuration: `${(3.2 - level * 0.65).toFixed(2)}s` }}
        />
      )}
      <EdgeLabelRenderer>
        <div
          className={`edge-label nopan ${selected ? 'selected' : ''}`}
          style={{ transform: `translate(-50%, -50%) translate(${lx}px, ${ly}px)` }}
          title={`${ports.join(', ')}\n${unix || (e.connections === 0 && rate > 0) ? amount : `${amount}, ${plural(e.connections, 'connection')}`}`}
        >
          {e.name && <span className="name">{e.name}</span>}
          {portChips(e).map((p) => (
            <span key={p} className="chip">
              {p}
            </span>
          ))}
          <span className="rate">{amount}</span>
        </div>
      </EdgeLabelRenderer>
    </>
  );
}

export const nodeTypes = { card: CardNode, frame: FrameNode, stub: StubNode };
export const edgeTypes = { traffic: TrafficEdge };
