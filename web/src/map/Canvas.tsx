import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate } from '@tanstack/react-router';
import { Background, Controls, MarkerType, ReactFlow, ReactFlowProvider, useReactFlow } from '@xyflow/react';
import { ArrowDown, ArrowLeft, ArrowRight, ArrowUp, Crosshair, History } from 'lucide-react';
import { useEffect, useMemo, useRef, useState } from 'react';
import type { Edge, Node, Topology } from '../api';
import { whoAmIOptions } from '../api/@tanstack/react-query.gen';
import { Empty, errorText } from '../components/ui';
import { useLiveTopology } from '../live';
import { DetailPanel } from '../panels/Panel';
import { loadPrefs, type Direction, type Lens } from '../prefs';
import { edgeLabel, layout, nodeSize, type Layout } from './layout';
import { edgeTypes, nodeTypes, type MapEdge, type MapNode } from './nodes';
import { ReplayBar, replayWindow, useReplay, type ReplayWindow } from './Replay';

export type MapSearch = { lens?: Lens; depth?: 1 | 2 | 3; dir?: Direction; parent?: string };
export type Selection = { kind: 'node' | 'edge'; id: string } | null;

const dirIcons = { right: ArrowRight, down: ArrowDown, left: ArrowLeft, up: ArrowUp };
const healthColor = { healthy: '#2f9e6b', stale: '#a3aab4' };

export function MapView({ search }: { search: MapSearch }) {
  const prefs = loadPrefs();
  const navigate = useNavigate({ from: '/' });
  const lens = search.lens ?? prefs.lens;
  const depth = search.depth ?? prefs.depth;
  const q = { lens, depth, parent: search.parent };
  const [replay, setReplay] = useState<ReplayWindow | null>(null);
  const live = useLiveTopology(q, true);
  const rp = useReplay(q, replay);
  const data = replay ? rp.topology : live.data;
  const direction: Direction =
    search.dir ?? (prefs.direction !== 'auto' ? prefs.direction : undefined) ?? data?.layout.direction ?? 'right';
  const [sel, setSel] = useState<Selection>(null);
  const [focus, setFocus] = useState(false);
  const me = useQuery(whoAmIOptions());
  const canEdit = me.data?.role === 'editor' || me.data?.role === 'admin';

  const set = (s: Partial<MapSearch>) => navigate({ search: (old) => ({ ...old, ...s }) });
  const open = (n: Node) => {
    setSel(null);
    set({ parent: n.node_id });
  };
  useEffect(() => setSel(null), [search.parent, lens, depth]);

  const selNode = sel?.kind === 'node' ? data?.nodes?.find((n) => n.id === sel.id) : undefined;
  const selEdge = sel?.kind === 'edge' ? data?.edges?.find((e) => e.id === sel.id) : undefined;

  return (
    <div className="map">
      <div className="toolbar">
        <nav className="crumbs">
          <Link to="/" search={(s) => ({ ...s, parent: undefined })}>
            Networks
          </Link>
          {(data?.path ?? []).map((p) => (
            <span key={p.node_id}>
              <span className="sep">/</span>
              <Link to="/" search={(s) => ({ ...s, parent: p.node_id })}>
                {p.name}
              </Link>
            </span>
          ))}
        </nav>
        <div className="tools">
          <div className="seg" role="group" aria-label="Lens">
            {(['service', 'host'] as const).map((l) => (
              <button
                key={l}
                className={lens === l ? 'on' : ''}
                onClick={() => set({ lens: l, parent: data?.path?.[0]?.node_id })}
              >
                {l === 'service' ? 'Services' : 'Hosts'}
              </button>
            ))}
          </div>
          <label className="field-inline" title="Levels to expand">
            Depth
            <select value={depth} onChange={(e) => set({ depth: Number(e.target.value) as 1 | 2 | 3 })}>
              <option value={1}>1</option>
              <option value={2}>2</option>
              <option value={3}>3</option>
            </select>
          </label>
          <div className="seg" role="group" aria-label="Direction">
            {(['right', 'down', 'left', 'up'] as const).map((d) => {
              const Icon = dirIcons[d];
              return (
                <button key={d} title={`Flow ${d}`} className={direction === d ? 'on' : ''} onClick={() => set({ dir: d })}>
                  <Icon size={15} />
                </button>
              );
            })}
          </div>
          <button
            className={`btn icon-btn ${focus ? 'on' : ''}`}
            title="Focus: highlight the selected node's neighbors"
            onClick={() => setFocus((f) => !f)}
          >
            <Crosshair size={15} /> <span className="hide-sm">Focus</span>
          </button>
          <button
            className={`btn icon-btn ${replay ? 'on' : ''}`}
            title="Replay the last minutes"
            onClick={() => setReplay((r) => (r ? null : replayWindow(15)))}
          >
            <History size={15} /> <span className="hide-sm">Replay</span>
          </button>
        </div>
      </div>
      {live.error != null && !replay && data && (
        <div className="banner warn">Live updates paused: {errorText(live.error)}</div>
      )}
      {data && data.depth.used < data.depth.requested && (
        <div className="banner">Showing depth {data.depth.used}: deeper levels are collapsed to stay readable.</div>
      )}
      {data?.truncated && <div className="banner">Showing the first 500 nodes; see Nodes for the rest.</div>}
      {(data?.alerts?.length ?? 0) > 0 && (
        <div className="banner danger">
          Firing: {data!.alerts!.slice(0, 3).map((a) => a.name).join(', ')}
          {data!.alerts!.length > 3 && ` +${data!.alerts!.length - 3}`}
        </div>
      )}
      <div className={`canvas-wrap ${live.error != null && !replay ? 'offline' : ''}`}>
        <ReactFlowProvider>
          {!data ? (
            <Empty>{live.error != null ? errorText(live.error) : 'Loading the map...'}</Empty>
          ) : !data.nodes?.length ? (
            <Empty>
              Nothing discovered here yet. <Link to="/datasources">Check the datasources</Link>.
            </Empty>
          ) : (
            <Canvas key={JSON.stringify(q)} data={data} direction={direction} sel={sel} setSel={setSel} focus={focus} onOpen={open} />
          )}
        </ReactFlowProvider>
        {replay && <ReplayBar rp={rp} win={replay} setWin={setReplay} />}
        {(selNode || selEdge) && data && (
          <DetailPanel
            node={selNode}
            edge={selEdge}
            nodes={data.nodes ?? []}
            canEdit={canEdit && !replay}
            onOpen={open}
            onClose={() => setSel(null)}
          />
        )}
      </div>
    </div>
  );
}

// validEdges drops edges React Flow and ELK cannot draw: missing ends,
// self loops, and links between a frame and its own contents.
function validEdges(nodes: Node[], edges: Edge[]) {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const ancestors = (id: string) => {
    const out = new Set<string>();
    for (let p = byId.get(id)?.parent_id; p; p = byId.get(p)?.parent_id) out.add(p);
    return out;
  };
  return edges.filter(
    (e) =>
      byId.has(e.source) &&
      byId.has(e.target) &&
      e.source !== e.target &&
      !ancestors(e.source).has(e.target) &&
      !ancestors(e.target).has(e.source),
  );
}

function Canvas(props: {
  data: Topology;
  direction: Direction;
  sel: Selection;
  setSel: (s: Selection) => void;
  focus: boolean;
  onOpen: (n: Node) => void;
}) {
  const { data, direction, sel, setSel, focus, onOpen } = props;
  const flow = useReactFlow();
  const wrap = useRef<HTMLDivElement>(null);
  const nodes = data.nodes ?? [];
  const edges = useMemo(() => validEdges(nodes, data.edges ?? []), [nodes, data.edges]);
  const frames = useMemo(() => new Set(nodes.flatMap((n) => (n.parent_id ? [n.parent_id] : []))), [nodes]);

  // Re-layout only when the structure changes, not on every traffic patch.
  const shape = useMemo(
    () =>
      JSON.stringify([
        direction,
        nodes.map((n) => [n.id, n.parent_id, n.type, frames.has(n.id)]).sort(),
        edges.map((e) => [e.id, e.source, e.target, edgeLabel(e)]).sort(),
      ]),
    [direction, nodes, edges, frames],
  );
  const [boxes, setBoxes] = useState<Layout & { shape: string }>();
  useEffect(() => {
    let live = true;
    layout(nodes, edges, frames, direction).then(
      (l) => live && setBoxes({ shape, ...l }),
      (err) => console.error('layout failed', err),
    );
    return () => {
      live = false;
    };
  }, [shape]); // shape stands for nodes, edges, frames, and direction

  // Fit to the cards and the link routes when the view opens or its
  // direction changes; later patches keep the user's pan and zoom.
  const fitted = useRef<Direction>(undefined);
  useEffect(() => {
    if (!boxes || fitted.current === direction) return;
    const xs: number[] = [];
    const ys: number[] = [];
    for (const n of nodes) {
      const b = !n.parent_id && boxes.boxes.get(n.id);
      if (b) xs.push(b.x, b.x + b.width), ys.push(b.y, b.y + b.height);
    }
    for (const r of boxes.routes.values()) for (const p of r.points) xs.push(p.x), ys.push(p.y);
    if (!xs.length) return;
    const [x, y] = [Math.min(...xs), Math.min(...ys)];
    const [w, h] = [Math.max(...xs) - x, Math.max(...ys) - y];
    const W = wrap.current?.clientWidth ?? 800;
    const H = wrap.current?.clientHeight ?? 600;
    // Never shrink cards past readable; a big map then opens at its center.
    const zoom = Math.max(0.45, Math.min(1.1, (W - 48) / w, (H - 48) / h));
    fitted.current = direction;
    flow.setViewport({ x: (W - w * zoom) / 2 - x * zoom, y: (H - h * zoom) / 2 - y * zoom, zoom }, { duration: 200 });
  }, [boxes?.shape]);

  const lit = useMemo(() => {
    if (!focus || sel?.kind !== 'node') return null;
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const keep = new Set([sel.id]);
    for (const e of edges) {
      if (e.source === sel.id) keep.add(e.target);
      if (e.target === sel.id) keep.add(e.source);
    }
    for (const id of [...keep]) for (let p = byId.get(id)?.parent_id; p; p = byId.get(p)?.parent_id) keep.add(p);
    for (const n of nodes) if (n.parent_id === sel.id) keep.add(n.id);
    return keep;
  }, [focus, sel, nodes, edges]);

  const flowNodes: MapNode[] = useMemo(() => {
    if (!boxes) return [];
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const depthOf = (n?: Node): number => (n?.parent_id ? 1 + depthOf(byId.get(n.parent_id)) : 0);
    return nodes
      .filter((n) => boxes.boxes.has(n.id))
      .map((n) => ({ n, d: depthOf(n) }))
      .sort((a, b) => a.d - b.d)
      .map(({ n }) => {
        const b = boxes.boxes.get(n.id)!;
        const isFrame = frames.has(n.id);
        const size = nodeSize(n, isFrame) ?? { width: b.width, height: b.height };
        return {
          id: n.id,
          type: isFrame ? 'frame' : n.type === 'stub' ? 'stub' : 'card',
          position: { x: b.x, y: b.y },
          ...size,
          parentId: n.parent_id ?? undefined,
          data: { node: n, dir: direction, onOpen },
          draggable: false,
          selected: sel?.kind === 'node' && sel.id === n.id,
          className: lit && !lit.has(n.id) ? 'dim' : undefined,
        };
      });
  }, [boxes, nodes, frames, direction, sel, lit, onOpen]);

  const flowEdges: MapEdge[] = useMemo(
    () =>
      edges.map((e) => ({
        id: e.id,
        source: e.source,
        target: e.target,
        type: 'traffic',
        data: { edge: e, route: boxes?.routes.get(e.id) },
        zIndex: sel?.id === e.id ? 2 : 1,
        selected: sel?.kind === 'edge' && sel.id === e.id,
        markerEnd: {
          type: MarkerType.ArrowClosed,
          width: 12,
          height: 12,
          markerUnits: 'userSpaceOnUse',
          color: healthColor[e.status],
        },
        className: lit && e.source !== sel?.id && e.target !== sel?.id ? 'dim' : undefined,
      })),
    [edges, sel, lit, boxes],
  );

  return (
    <div ref={wrap} className="canvas">
    <ReactFlow
      nodes={flowNodes}
      edges={flowEdges}
      nodeTypes={nodeTypes}
      edgeTypes={edgeTypes}
      nodesDraggable={false}
      nodesConnectable={false}
      edgesFocusable
      minZoom={0.1}
      maxZoom={2}
      onNodeClick={(_, n) => setSel({ kind: 'node', id: n.id })}
      onNodeDoubleClick={(_, n) => n.data.node.collapsed && n.data.node.child_count > 0 && onOpen(n.data.node)}
      onEdgeClick={(_, e) => setSel({ kind: 'edge', id: e.id })}
      onPaneClick={() => setSel(null)}
    >
      <Background gap={20} size={1} color="#d9dee5" />
      <Controls showInteractive={false} position="bottom-left" />
    </ReactFlow>
    </div>
  );
}
