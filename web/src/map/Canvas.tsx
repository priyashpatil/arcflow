import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate, useRouteContext, useRouter } from '@tanstack/react-router';
import {
  Background,
  ControlButton,
  Controls,
  MarkerType,
  MiniMap,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  ViewportPortal,
  type Viewport,
} from '@xyflow/react';
import {
  ArrowDown,
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  BellRing,
  ChevronRight,
  Database,
  History,
  LogOut,
  Maximize,
  Play,
  ScrollText,
  Settings,
  SlidersHorizontal,
  Sparkles,
} from 'lucide-react';
import {
  Fragment,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type FocusEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
} from 'react';
import { useAuth } from 'react-oidc-context';
import type { Edge, MapAlert, Node, Topology } from '../api';
import { getNodeOptions, whoAmIOptions } from '../api/@tanstack/react-query.gen';
import { signout } from '../auth';
import { Empty, errorText, Menu, plural, typeName } from '../components/ui';
import { useLiveTopology, type TopologyQuery } from '../live';
import { DetailPanel } from '../panels/Panel';
import { defaults, loadPrefs, savePrefs, type Direction, type Lens } from '../prefs';
import {
  archFold,
  boxFirst,
  edgeLabel,
  isBox,
  roleNames,
  roles,
  foldOrgs,
  frameMembers,
  hereId,
  isZone,
  layout,
  liftExternals,
  outsideRegion,
  clientsId,
  clientsRegion,
  nodeSize,
  outsideId,
  zoneFrames,
  placeStubs,
  synthetic,
  systemServices,
  idle as isIdle,
  type Box,
  type Layout,
  type XY,
} from './layout';
import { alertsText, canExpand, cardLabels, edgeTypes, roomyWidth, nodeTypes, type Idle, type MapEdge, type MapNode } from './nodes';
import { iso, ReplayBar, replayWindow, useReplay } from './Replay';
import { baseline, tourStops, type Stop } from './tour';

// expand holds stored node IDs, comma-separated, opened in place; orgs the
// organizations outside the networks opened in place, which are closed into
// one card by default (see foldOrgs). select is
// the selection by stored ID, so it outlasts a lens switch: node:<node id>,
// link:<edge id>[~<from node id>[~<to node id>]] for the map link carrying
// that edge between those nodes, alert:<alert id>, or
// alerts for the alert list. replay is the replay window in minutes, ending
// at to, or at the time replay began when to is absent; at is the replayed
// frame. tour moves the focus every that many seconds; kiosk, for a wall
// display, hides the top bar and resumes the tour after a minute idle.
export type MapSearch = {
  lens?: Lens;
  depth?: 1 | 2 | 3;
  dir?: Direction;
  parent?: string;
  expand?: string;
  orgs?: string;
  select?: string;
  replay?: 15 | 60 | 360;
  to?: string;
  at?: string;
  tour?: number;
  kiosk?: true;
};
// alerts: the list of the view's firing alerts, id ''.
export type Selection = { kind: 'node' | 'edge' | 'alert' | 'alerts'; id: string } | null;

// canonicalSearch puts the map's parameters in a fixed order and leaves out
// empty ones and defaults, so one view has one URL. lens and depth are left
// out only while this browser's preference is the default too, so a link
// still says what it shows to someone whose preferences differ.
const order = ['lens', 'depth', 'dir', 'parent', 'expand', 'orgs', 'select', 'replay', 'to', 'at', 'tour', 'kiosk'];
export function canonicalSearch(s: Record<string, unknown>) {
  const p = loadPrefs();
  const omit = (k: string, v: unknown) =>
    v === undefined ||
    v === null ||
    v === '' ||
    (k === 'lens' && v === defaults.lens && p.lens === defaults.lens) ||
    (k === 'depth' && v === 1 && p.depth === 1);
  const out: Record<string, unknown> = {};
  for (const k of [...order, ...Object.keys(s).filter((k) => !order.includes(k)).sort()]) if (k in s && !omit(k, s[k])) out[k] = s[k];
  return out;
}

// Anchor is a node just opened or closed in place, held still on screen
// until a layout shows it so or until passes. fit: refit the map instead,
// as opening a network changes what the view is about. focus: the card or
// its toggle button had focus, and gets it back once the node is redrawn.
type Anchor = { id: string; open: boolean; until: number; fit: boolean; focus: 'card' | 'button' | false };

// held says whether a node's card or one of its buttons has focus.
const held = (id: string): Anchor['focus'] => {
  const a = document.activeElement;
  if (!a?.closest(`.react-flow__node[data-id="${CSS.escape(id)}"]`)) return false;
  return a.classList.contains('react-flow__node') ? 'card' : 'button';
};

const dirIcons = { right: ArrowRight, down: ArrowDown, left: ArrowLeft, up: ArrowUp };
const lensNames = { architecture: 'Architecture', service: 'Traffic', host: 'Hosts' };
const lineColor = { healthy: '#3ea2ff', stale: '#5f6570' };
const minimap = { width: 160, height: 110 };
// An architecture map of at most roomy cards shows their names larger.
const roomy = 20;
// The scale a selection is shown at, at least: a 240 px card is 180 px wide.
// A link is shown whole down to linkScale, so both its ends show.
const readable = 0.75;
// A selection shown with the cards linked to it zooms out as far as
// frameScale to show them all.
const frameScale = 0.6;
// The height of the architecture lens's column headers above the cards.
const colHead = 40;
const linkScale = 0.5;

// The map is read-only: keyboard hints say how to select, not delete. In
// the architecture lens cards don't open in place, so space shows details.
const cardHint = (arch: boolean) =>
  arch
    ? 'Press enter or space to show its details, arrow keys to move between cards, and tab to leave the map.'
    : 'Press enter to show its details, space to open or close it in place when it holds others, arrow keys to move between cards, and tab to leave the map.';
const ariaLabels = (arch: boolean) => ({
  'node.a11yDescription.default': cardHint(arch),
  'node.a11yDescription.keyboardDisabled': cardHint(arch),
  'edge.a11yDescription.default': 'Press enter or space to select the link and show its details.',
});

// quiet is set while the code moves focus itself, such as back to what
// opened a panel, so the map doesn't take it for focus tabbed in.
// still also keeps the camera where it is, as while it centres a selection.
let quiet = false;
let still = false;
const focusQuietly = (el: HTMLElement | null | undefined, keep = false) => {
  [quiet, still] = [true, keep];
  el?.focus();
  [quiet, still] = [false, false];
};
// lastCard is the card that last had focus, which Escape from a panel
// returns to. claim is set by a selection made from the panel, whose
// button may go away with it: the selection then takes focus.
let lastCard: string | undefined;
let claim = false;
// tabbed is when Tab was last pressed anywhere on the page.
let tabbed = 0;
document.addEventListener('keydown', (ev) => ev.key === 'Tab' && (tabbed = performance.now()), true);
const cardEl = (id: string | undefined) =>
  id ? document.querySelector<HTMLElement>(`.react-flow__node[data-id="${CSS.escape(id)}"]`) : null;

// same compares plain data deeply; functions compare by identity.
// inPlace is the breadcrumb for the one network open in place at the root,
// so the map says which network it shows.
const inPlace = (nodes: Node[] | null | undefined) => {
  const open = (nodes ?? []).filter((n) => n.type === 'network' && !n.parent_id && !n.collapsed && n.child_count > 0);
  return open.length === 1 ? [{ node_id: open[0].node_id, name: open[0].name, type: open[0].type }] : [];
};

function same(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object' || Array.isArray(a) !== Array.isArray(b)) return false;
  const ka = Object.keys(a);
  if (ka.length !== Object.keys(b).length) return false;
  return ka.every((k) => same((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k]));
}

// useKeep keeps the object of the last render for every item that did not
// change, and the last array when none did, so React Flow redraws only
// what an update changed.
function useKeep<T extends { id: string }>(next: T[]): T[] {
  const last = useRef<T[]>([]);
  return useMemo(() => {
    const prev = new Map(last.current.map((x) => [x.id, x]));
    const out = next.map((x) => {
      const p = prev.get(x.id);
      return p && same(p, x) ? p : x;
    });
    if (out.length !== last.current.length || out.some((x, i) => x !== last.current[i])) last.current = out;
    return last.current;
  }, [next]);
}

// MapView is the app's frame: the top bar, the live map, and children (a
// page's sheet) over it.
export function MapView({ search, children }: { search: MapSearch; children: ReactNode }) {
  const prefs = loadPrefs();
  const navigate = useNavigate();
  const lens = search.lens ?? prefs.lens;
  const depth = search.depth ?? prefs.depth;
  const expand = useMemo(() => (search.expand ? search.expand.split(',').filter(Boolean).sort() : []), [search.expand]);
  const q: TopologyQuery = { lens, depth, parent: search.parent, ...(expand.length ? { expand } : {}) };
  const scope = `${lens}|${search.parent ?? ''}`;
  const [hideSystem, setHideSystem] = useState(prefs.hideSystem);
  // The architecture lens hides plumbing links until asked to show them.
  const arch = lens === 'architecture';
  const [showHidden, setShowHidden] = useState(false);
  // What a lens switch did to the cards opened in place, said for a while.
  const [lensNote, setLensNote] = useState<string>();
  // The cards each lens had open in place when it was left.
  const openIn = useRef(new Map<Lens, string[]>());
  useEffect(() => {
    if (!lensNote) return;
    const t = setTimeout(() => setLensNote(undefined), 10000);
    return () => clearTimeout(t);
  }, [lensNote]);
  // Replay without to ends at the minute it began, kept while it lasts; a
  // picked frame writes that end down, so the link replays the same frames.
  const began = useRef<string>(undefined);
  if (!search.replay) began.current = undefined;
  else began.current ??= iso(new Date(Math.floor(Date.now() / 60_000) * 60_000));
  const end = search.to ?? began.current;
  const replay = useMemo(() => (search.replay ? replayWindow(search.replay, end) : null), [search.replay, end]);
  // Opening replay writes its end down, so a reload or a shared link
  // replays the same window; a new range keeps the end, and the frame when
  // it is still inside.
  const setReplay = (minutes: number | null) => {
    const w = minutes ? replayWindow(minutes, end) : null;
    const keep = w && search.at && search.at >= w.from && search.at <= w.to ? search.at : undefined;
    set({ replay: (minutes ?? undefined) as MapSearch['replay'], to: w?.to, at: keep });
  };
  // A link with replay but no end gets the minute it was opened.
  useEffect(() => {
    if (search.replay && !search.to) navigate({ to: '.', search: (old) => ({ ...old, to: began.current }), replace: true });
  }, [search.replay, search.to]);
  const setAt = (at?: string) =>
    navigate({ to: '.', search: (old) => ({ ...old, at, to: old.to ?? (at ? began.current : undefined) }), replace: true });
  const live = useLiveTopology(q, true);
  const rp = useReplay(q, replay, search.at, setAt);
  const fresh = replay ? rp.topology : live.data;
  const frame = replay ? rp.list[rp.index] : undefined;
  const noData = frame?.has_data === false;
  // Links whose counting exporter had no sample in the replayed frame.

  // Until a new view's first snapshot lands, the last map stays on screen,
  // unless the new view failed or is in another lens, whose map would read
  // as this one's. The map refits when the view, its depth, or the filter
  // changes.
  const view = `${scope}|${depth}|${hideSystem}|${arch && showHidden}`;
  const last = useRef<{ data: Topology; scope: string }>(undefined);
  if (fresh) last.current = { data: fresh, scope: view };
  const shown = (fresh || replay || live.error == null) && last.current?.scope.startsWith(`${lens}|`) ? last.current : undefined;
  // An organization is open when the URL says so, or while a node of it is
  // selected, so the selection shows.
  const orgs = useMemo(() => (search.orgs ? search.orgs.split(',').filter(Boolean).sort() : []), [search.orgs]);
  const selected = search.select?.startsWith('node:') ? search.select.slice(5) : undefined;
  const selectedOrg = shown?.data.nodes?.find((n) => n.node_id === selected && n.type === 'external')?.attributes?.org;
  const folded = useMemo(
    () =>
      shown &&
      (arch
        ? archFold(shown.data, showHidden, selected)
        : { ...foldOrgs(shown.data, new Set(selectedOrg ? [...orgs, selectedOrg] : orgs)), hidden: undefined }),
    [shown?.data, orgs, selectedOrg, arch, showHidden, arch ? selected : undefined],
  );
  const data = folded?.topology;
  const offline = live.error != null && !replay;
  // Links whose counting exporter had no sample in the replayed frame; a
  // joined link when none of its parts had.
  const silent = useMemo(() => {
    if (!frame || !data) return new Set<string>();
    const counted = new Set((frame.edges ?? []).filter((fe) => fe.has_data).map((fe) => fe.id));
    const parts = (id: string) => folded!.parts.get(id) ?? [id];
    return new Set((data.edges ?? []).filter((e) => !parts(e.id).some((id) => counted.has(id))).map((e) => e.id));
  }, [frame, data]);
  const system = useMemo(() => systemServices(data?.nodes ?? [], data?.edges ?? []), [data]);
  // Each open frame folds its stopped and scheduled workloads, past the
  // system filter, into one line until asked to show them; the selected one
  // stays out.
  const [idleShown, setIdleShown] = useState(() => new Set<string>());
  const idleIn = useMemo(() => {
    const out = new Map<string, Idle>();
    if (arch) return out;
    for (const n of data?.nodes ?? []) {
      if (n.type !== 'workload' || !n.parent_id || !isIdle(n) || (hideSystem && system.has(n.id)) || n.node_id === selected) continue;
      const c = out.get(n.parent_id) ?? { stopped: 0, scheduled: 0, shown: idleShown.has(n.parent_id) };
      if (n.attributes?.last_run) c.scheduled++;
      else c.stopped++;
      out.set(n.parent_id, c);
    }
    return out;
  }, [data, arch, hideSystem, system, selected, idleShown]);
  const showIdle = (frame: string) =>
    setIdleShown((was) => {
      const now = new Set(was);
      if (!now.delete(frame)) now.add(frame);
      return now;
    });
  const drawn = useMemo(() => {
    const out = (n: Node) =>
      (hideSystem && !(arch && showHidden) && system.has(n.id)) ||
      (!!n.parent_id && idleIn.get(n.parent_id)?.shown === false && isIdle(n) && n.node_id !== selected && n.type === 'workload');
    const dropped = new Set((data?.nodes ?? []).filter(out).map((n) => n.id));
    return data && dropped.size
      ? {
          ...data,
          nodes: (data.nodes ?? []).filter((n) => !dropped.has(n.id)),
          edges: (data.edges ?? []).filter((e) => !dropped.has(e.source) && !dropped.has(e.target)),
        }
      : data;
  }, [data, hideSystem, system, idleIn, selected]);
  // The system services left out of each open frame.
  const hiddenIn = useMemo(() => {
    const out = new Map<string, number>();
    if (hideSystem)
      for (const n of data?.nodes ?? []) if (system.has(n.id) && n.parent_id) out.set(n.parent_id, (out.get(n.parent_id) ?? 0) + 1);
    return out;
  }, [data, hideSystem, system]);
  const toggleSystem = () => {
    setHideSystem(!hideSystem);
    savePrefs({ ...loadPrefs(), hideSystem: !hideSystem });
  };

  const direction: Direction = arch
    ? 'right'
    : (search.dir ?? (prefs.direction !== 'auto' ? prefs.direction : undefined) ?? data?.layout.direction ?? 'right');
  const me = useQuery(whoAmIOptions());
  const kiosk = !!search.kiosk;
  const canEdit = (me.data?.role === 'editor' || me.data?.role === 'admin') && !kiosk;
  const anchor = useRef<Anchor>(undefined);

  const set = (s: Partial<MapSearch>) => navigate({ to: '.', search: (old) => ({ ...old, ...s }) });
  // A link opened as written, defaults and all, shows in the address bar in
  // its canonical form.
  const router = useRouter();
  useEffect(() => {
    const href = router.buildLocation({ to: '.', search: (old) => old }).href;
    if (href !== location.pathname + location.search) router.history.replace(href);
  }, []);
  // Stable between expand changes, so cards are not redrawn on every update.
  // deselect also ends the selection in the same step.
  // pickChip selects a stored node from the External services card, which
  // lets it out of the card while it is selected.
  const pickChip = useCallback((id: string) => navigate({ to: '.', search: (old) => ({ ...old, select: `node:${id}` }) }), [navigate]);
  const toggle = useCallback(
    (n: Node, deselect?: boolean) => {
      // The External services card opens its busiest service; a network in
      // the architecture lens opens as its own view, which has no levels.
      if (isBox(n.id)) return void (boxFirst(n)[0] && pickChip(boxFirst(n)[0].node_id));
      if (arch && n.type === 'network')
        return navigate({ to: '.', search: (old) => ({ ...old, parent: n.node_id, expand: undefined, select: undefined }) });
      if (n.id.startsWith(`${outsideId}/`)) {
        // Closing an organization ends a selection inside it, which would
        // hold it open.
        const o = n.id.slice(outsideId.length + 1);
        const next = n.collapsed ? [...orgs, o] : orgs.filter((x) => x !== o);
        anchor.current = { id: n.id, open: n.collapsed, until: Date.now() + 10_000, fit: false, focus: held(n.id) };
        return navigate({
          to: '.',
          search: (old) => ({
            ...old,
            orgs: next.length ? next.sort().join(',') : undefined,
            ...(!n.collapsed && selectedOrg === o ? { select: undefined } : {}),
          }),
        });
      }
      const open = !expand.includes(n.node_id);
      const next = open ? [...expand, n.node_id] : expand.filter((id) => id !== n.node_id);
      anchor.current = { id: n.id, open, until: Date.now() + 10_000, fit: n.type === 'network', focus: held(n.id) };
      navigate({
        to: '.',
        search: (old) => ({ ...old, expand: next.length ? next.sort().join(',') : undefined, ...(deselect ? { select: undefined } : {}) }),
      });
    },
    [expand, orgs, selectedOrg, navigate, arch, pickChip],
  );

  // The selection is the URL's select, found in the view: a node by its
  // stored ID, or the card standing for it in the architecture lens,
  // preferring the card last clicked when a node shows more than once; a
  // link by a stored edge it carries.
  const picked = useRef<string>(undefined);
  const [selKind, selRef] = (() => {
    const s = search.select ?? '';
    const i = s.indexOf(':');
    return i < 0 ? [s, ''] : [s.slice(0, i), s.slice(i + 1)];
  })();
  const alerts = data?.alerts ?? [];
  const holds = (n: Node, id: string) => n.node_id === id || !!n.members?.includes(id);
  const selNode =
    selKind === 'node'
      ? (data?.nodes?.find((n) => n.id === picked.current && holds(n, selRef)) ??
        data?.nodes?.find((n) => holds(n, selRef) && n.type !== 'stub'))
      : undefined;
  // A poll can drop a link for a moment, such as while its hosts are
  // re-resolved; its panel then stays with the last values it had.
  // A stored edge can ride on two links, as forwarded traffic does on the
  // legs to and from its gateway: the link picked last wins.
  // A link's key is a stored edge only it carries, else one of its edges
  // with the stored IDs of its source and, if still shared, its target:
  // <edge id>~<from node id>[~<to node id>].
  const lastEdge = useRef<Edge>(undefined);
  const [pickedLink, setPickedLink] = useState<string>();
  const nodeOf = (id: string) => data?.nodes?.find((n) => n.id === id)?.node_id ?? undefined;
  const carries = (l: Edge, ref: string) => {
    const [e, from, to] = ref.split('~');
    return !!l.edge_ids?.includes(e) && (from === undefined || nodeOf(l.source) === from) && (to === undefined || nodeOf(l.target) === to);
  };
  const carriers = selKind === 'link' ? (data?.edges ?? []).filter((e) => carries(e, selRef)) : [];
  const found = carriers.find((e) => e.id === pickedLink) ?? carriers[0];
  if (found) lastEdge.current = found;
  const selEdge =
    found ?? (selKind === 'link' && lastEdge.current?.edge_ids?.includes(selRef.split('~')[0]) ? lastEdge.current : undefined);
  const selAlert = selKind === 'alert' ? alerts.find((a) => a.id === selRef) : undefined;
  const selAlerts = selKind === 'alerts';
  const sel: Selection = selNode
    ? { kind: 'node', id: selNode.id }
    : selEdge
      ? { kind: 'edge', id: selEdge.id }
      : selAlert
        ? { kind: 'alert', id: selAlert.id }
        : selAlerts
          ? { kind: 'alerts', id: '' }
          : null;
  // Selecting is a step Back undoes; replace is for corrections.
  const setSel = (s: Selection, replace = false) => {
    let v: string | undefined;
    if (s?.kind === 'node') {
      const n = data?.nodes?.find((x) => x.id === s.id);
      picked.current = n?.id;
      v = n && `node:${n.node_id}`;
    } else if (s?.kind === 'edge') {
      const all = data?.edges ?? [];
      const link = all.find((x) => x.id === s.id);
      const ids = link?.edge_ids ?? [];
      const [from, to] = link ? [nodeOf(link.source), nodeOf(link.target)] : [];
      const keys = [...ids, from && `${ids[0]}~${from}`, from && to && `${ids[0]}~${from}~${to}`];
      const key = keys.find((k) => k && all.every((o) => o === link || !carries(o, k))) || ids[0];
      setPickedLink(link?.id);
      v = key && `link:${key}`;
    } else if (s) v = s.kind === 'alert' ? `alert:${s.id}` : 'alerts';
    if (v !== search.select) navigate({ to: '.', search: (old) => ({ ...old, select: v }), replace });
  };
  // Closing a panel leaves focus on the card or link it is on; from the
  // panel or nowhere, a card's panel goes back to the card, a link's to the
  // card last focused when that is one of its ends, such as the one it was
  // opened from, and else to the link; the alerts' to the alerts button.
  const closePanel = () => {
    const s = sel;
    const ends = s?.kind === 'edge' && selEdge ? [selEdge.source, selEdge.target] : [];
    setSel(null);
    const on = document.activeElement?.closest<HTMLElement>('.react-flow__node, .react-flow__edge');
    const opener =
      s?.kind === 'alert' || s?.kind === 'alerts' ? '.alerts-chip' : s && `.react-flow__${s.kind}[data-id="${CSS.escape(s.id)}"]`;
    requestAnimationFrame(() => {
      const back = lastCard && ends.includes(lastCard) ? cardEl(lastCard) : null;
      const to = on?.isConnected ? on : back ?? (opener && document.querySelector<HTMLElement>(opener));
      if (to && to !== document.activeElement) focusQuietly(to);
    });
  };

  // A selection the view doesn't hold, such as a card in a host just closed
  // or an ID from an old link, is dropped from the URL once the view has
  // loaded, so nothing stays dimmed around it. A node the page was opened
  // with, as from a shared link without expand, opens the way to it instead.
  const pending = useRef<{ path: string[]; until: number; view: string; frame?: boolean }>(undefined);
  const gone = !!search.select && !!fresh && !sel && !pending.current;
  const opened = useRef(search.select);
  useEffect(() => {
    if (!fresh) return;
    const first = opened.current;
    opened.current = undefined;
    if (!gone) return;
    const drop = () => navigate({ to: '.', search: (old) => ({ ...old, select: undefined }), replace: true });
    if (selKind === 'node' && first === search.select) openNode(selRef, true).then((ok) => void (ok || drop()), drop);
    else drop();
  }, [gone, !!fresh]);

  // Picking an alert on a node, or a panel's peer outside the view, opens
  // the nodes on the way to it in place, holding the outermost still, and
  // selects the node in the same step; once it is drawn the canvas brings it
  // into view (reveal), framing it when frame is set. When it can't be
  // drawn, such as a hidden system service, the nearest shown node on the
  // way is selected instead.
  const reveal = useRef<{ id: string; frame?: boolean }>(undefined);
  const reach = () => {
    const p = pending.current;
    if (!p || !drawn || (drawn.parent?.node_id ?? '') !== p.view) return;
    const shown = (id: string) => drawn.nodes?.find((n) => holds(n, id) && n.type !== 'stub');
    const target = shown(p.path.at(-1)!);
    const shut = p.path.slice(0, -1).some((id) => shown(id)?.collapsed);
    if (!target && shut && Date.now() < p.until) return;
    pending.current = undefined;
    const hit = target ?? p.path.map(shown).filter(Boolean).at(-1);
    if (hit) {
      reveal.current = { id: hit.id, frame: p.frame };
      picked.current = hit.id;
      if (!target) setSel({ kind: 'node', id: hit.id }, true);
    } else setSel(null, true);
  };
  useEffect(reach, [drawn, search.select]);
  // pickPath goes to the last node of path, the way to it from the view's
  // parent, as an alert's path is; away: from the networks instead, for a
  // node outside the parent, opened in place there.
  const pickPath = (path: string[], o: { replace?: boolean; frame?: boolean; away?: boolean } = {}) => {
    // The architecture lens opens nothing in place: its cards stand for
    // what they hold.
    if (arch && !o.away) {
      pending.current = { path, until: Date.now() + 10_000, view: data?.parent?.node_id ?? search.parent ?? '', frame: o.frame };
      return navigate({ to: '.', search: (old) => ({ ...old, select: `node:${path.at(-1)}` }), replace: o.replace });
    }
    const nodes = o.away ? [] : (data?.nodes ?? []);
    const shut = path.slice(0, -1).filter((id) => !nodes.some((n) => n.node_id === id && n.type !== 'stub' && !n.collapsed));
    pending.current = { path, until: Date.now() + 10_000, view: o.away ? '' : (search.parent ?? ''), frame: o.frame };
    const outer = nodes.find((n) => n.node_id === shut[0] && n.type !== 'stub');
    if (outer) anchor.current = { id: outer.id, open: true, until: Date.now() + 10_000, fit: outer.type === 'network', focus: false };
    const next = [...new Set([...(o.away ? [] : expand), ...shut])].sort();
    navigate({
      to: '.',
      search: (old) => ({
        ...old,
        ...(o.away ? { parent: undefined } : {}),
        expand: next.length ? next.join(',') : undefined,
        select: `node:${path.at(-1)}`,
      }),
      replace: o.replace,
    });
  };
  // An alert on a node no architecture card stands for, such as a host
  // no link names, shows as the alert itself.
  const onCard = (a: MapAlert) => !arch || !!a.path?.some((id) => data?.nodes?.some((n) => holds(n, id)));
  const pickAlert = (a: MapAlert, replace = false, frame = false) =>
    a.node_id && a.path?.length && onCard(a) ? pickPath(a.path, { replace, frame }) : setSel({ kind: 'alert', id: a.id });
  // openNode goes to a stored node by its path in the lens, such as a
  // panel's peer that the view doesn't show, and reports whether it could.
  const queryClient = useQueryClient();
  const openNode = async (id: string, replace = false) => {
    const path = (await queryClient.fetchQuery(getNodeOptions({ path: { id }, query: { lens } }))).path ?? [];
    // In the architecture lens a node in the view's network is selected,
    // which shows the card standing for it, and one outside opens that
    // network's view.
    if (arch) {
      if (!path[0]) return false;
      if (path[0] === (data?.parent?.node_id ?? search.parent)) return pickPath(path, { replace }), true;
      navigate({ to: '.', search: (old) => ({ ...old, parent: path[0], expand: undefined, select: `node:${id}` }), replace });
      return true;
    }
    const i = search.parent ? path.indexOf(search.parent) : -1;
    if (!path.length || i === path.length - 1) return false;
    if (search.parent && i < 0) pickPath(path, { away: true, replace });
    else pickPath(path.slice(i + 1), { replace });
    return true;
  };

  // The tour moves to the next stop every tour seconds, rebuilding the list
  // at the end of each pass; its steps replace the URL rather than adding to
  // history. A pointer, wheel, or key on the map stops it, or in kiosk mode
  // pauses it for a minute.
  const base = useRef(baseline());
  useEffect(() => {
    if (!replay && data) base.current.add(data.edges ?? [], Date.now());
  }, [data]);
  const [paused, setPaused] = useState(false);
  const idle = useRef<ReturnType<typeof setTimeout>>(undefined);
  const pass = useRef<{ stops: Stop[]; i: number }>({ stops: [], i: 0 });
  const advance = useRef<() => void>(undefined);
  advance.current = () => {
    if (!drawn) return;
    const p = pass.current;
    if (p.i >= p.stops.length) pass.current = { stops: tourStops(drawn, base.current), i: 0 };
    const stop = pass.current.stops[pass.current.i++];
    if (stop?.kind === 'alert') pickAlert(stop.alert, true, true);
    else if (stop && drawn.edges?.some((e) => e.id === stop.id)) {
      reveal.current = { id: stop.id, frame: true };
      setSel({ kind: 'edge', id: stop.id }, true);
    }
  };
  const touring = !!search.tour && !paused && !!drawn;
  // A kiosk's pause goes on from the next stop; a new tour starts over.
  useEffect(() => {
    pass.current = { stops: [], i: 0 };
  }, [search.tour]);
  useEffect(() => {
    if (!touring) return;
    advance.current?.();
    const t = setInterval(() => advance.current?.(), search.tour! * 1000);
    return () => clearInterval(t);
  }, [touring, search.tour]);
  useEffect(() => () => clearTimeout(idle.current), []);
  // Escape that stops or pauses the tour does nothing else, such as
  // closing the panel.
  const interrupt = (ev: { type: string; key?: string; stopPropagation: () => void }) => {
    if (!search.tour) return;
    if (ev.key === 'Escape') ev.stopPropagation();
    if (!kiosk) return navigate({ to: '.', search: (old) => ({ ...old, tour: undefined }), replace: true });
    setPaused(true);
    clearTimeout(idle.current);
    idle.current = setTimeout(() => setPaused(false), 60_000);
  };
  // Keys are heard on the whole page while touring, since focus is often
  // on the page itself: Escape anywhere, other keys on the map or the page.
  const interruptRef = useRef(interrupt);
  interruptRef.current = interrupt;
  useEffect(() => {
    if (!search.tour) return;
    const onKey = (ev: globalThis.KeyboardEvent) => {
      const t = ev.target as Element | null;
      if (ev.key === 'Escape' || !t || t === document.body || t.closest('.map')) interruptRef.current(ev);
    };
    document.addEventListener('keydown', onKey, true);
    return () => document.removeEventListener('keydown', onKey, true);
  }, [search.tour]);
  const tooBig = fresh && !arch ? (fresh.nodes ?? []).filter((n) => expand.includes(n.node_id) && canExpand(n)) : [];
  // The architecture lens shows one network: at the root it opens the one
  // a link opened in place, or the only one there is.
  useEffect(() => {
    if (!arch || search.parent || !fresh || replay) return;
    const nets = (fresh.nodes ?? []).filter((n) => n.type === 'network');
    const to = nets.find((n) => expand.includes(n.node_id)) ?? (nets.length === 1 ? nets[0] : undefined);
    if (to) navigate({ to: '.', search: (old) => ({ ...old, parent: to.node_id, expand: undefined }), replace: true });
  }, [arch, search.parent, fresh, replay]);

  return (
    <>
      {!kiosk && (
        <header className="topbar">
          <Link to="/" search={(s) => ({ ...s, parent: undefined, expand: undefined, orgs: undefined, select: undefined })} className="brand">
            <span className="logo" />
            <b>ArcFlow</b>
          </Link>
          <nav className="crumbs" aria-label="Where you are">
            <Link to="/" search={(s) => ({ ...s, parent: undefined, expand: undefined, orgs: undefined, select: undefined })}>
              All networks
            </Link>
            {(data?.path?.length ? data.path : inPlace(data?.nodes)).map((p) => (
              <Fragment key={p.node_id}>
                <ChevronRight size={14} className="sep" />
                <Link to="/" search={(s) => ({ ...s, parent: p.node_id, expand: undefined, orgs: undefined, select: undefined })}>
                  {p.name}
                  <span className="level">{p.type}</span>
                </Link>
              </Fragment>
            ))}
          </nav>
          <div className="tools">
            <div className="seg" role="group" aria-label="Lens">
              {(['architecture', 'service', 'host'] as const).map((l) => (
                <button
                  key={l}
                  className={lens === l ? 'on' : ''}
                  aria-pressed={lens === l}
                  onClick={() => {
                    // The selection goes along: the new lens opens the way to
                    // it, as a shared link does. The architecture lens shows
                    // one network: the one open in place, if any.
                    opened.current = search.select;
                    openIn.current.set(lens, expand);
                    if (l === 'architecture') {
                      setLensNote(undefined);
                      set({ lens: l, parent: data?.path?.[0]?.node_id ?? inPlace(data?.nodes)[0]?.node_id, expand: undefined, orgs: undefined });
                      return;
                    }
                    // Cards opened in place stay open where the new lens has
                    // them: Hosts has no groups and opens only hosts.
                    const types = l === 'host' ? ['network', 'host'] : ['network', 'group', 'host', 'workload'];
                    const byId = new Map((data?.nodes ?? []).map((n) => [n.node_id, n]));
                    const keep = expand.filter((id) => types.includes(byId.get(id)?.type ?? ''));
                    const closed = expand.length - keep.length;
                    const names = keep.map((id) => byId.get(id)!.name).join(', ');
                    setLensNote(
                      !closed
                        ? undefined
                        : keep.length
                          ? `Kept ${names} open; closed ${closed} that ${lensNames[l]} doesn't show.`
                          : `Closed ${plural(closed, 'opened card')}: ${lensNames[l]} doesn't show ${closed === 1 ? 'it' : 'them'}.`,
                    );
                    // What was open the last time this lens showed opens
                    // again, as after a look at Architecture, which opens
                    // nothing in place.
                    const parent = data?.path?.[0]?.node_id;
                    const again = (openIn.current.get(l) ?? []).filter((id) => id !== parent && !expand.includes(id));
                    const open = [...keep, ...again];
                    set({ lens: l, parent, expand: open.length ? open.join(',') : undefined });
                  }}
                >
                  {lensNames[l]}
                </button>
              ))}
            </div>
            <button
              className={`btn icon-btn alerts-chip ${alerts.length ? 'firing' : ''}`}
              title={alerts.length ? 'Firing alerts in this view' : 'Alerts: none firing in this view'}
              aria-pressed={sel?.kind === 'alerts'}
              onClick={() => setSel(sel?.kind === 'alerts' ? null : { kind: 'alerts', id: '' })}
            >
              <BellRing size={15} />
              {alerts.length > 0 && alerts.length}
              <span className="hide-sm">{alerts.length ? 'firing' : 'Alerts'}</span>
            </button>
            <ViewMenu
              arch={arch}
              depth={depth}
              direction={direction}
              tour={search.tour}
              set={set}
              hideSystem={hideSystem}
              hidden={system.size}
              toggleSystem={toggleSystem}
            />
            <div className="seg" role="group" aria-label="Time">
              <button className={`live ${replay ? '' : 'on'}`} aria-pressed={!replay} onClick={() => replay && setReplay(null)}>
                <i className={`dot ${offline ? '' : 'healthy'}`} />
                Live
              </button>
              <button
                className={replay ? 'on' : ''}
                aria-pressed={!!replay}
                onClick={() => !replay && setReplay(15)}
                title="Replay the last minutes"
              >
                <History size={15} />
                <span className="hide-sm">Replay</span>
              </button>
            </div>
            <UserMenu />
          </div>
        </header>
      )}
      <div className="stage">
        <div
          className={`map ${offline ? 'offline' : ''} ${(selNode || selEdge || selAlert || selAlerts) && data ? 'has-panel' : ''}`}
          onPointerDownCapture={interrupt}
          onWheelCapture={interrupt}
        >
          <div className="notices">
            {search.tour && !kiosk && (
              <div className="banner">Touring the map every {search.tour} s; click the map or press a key to stop.</div>
            )}
            {search.tour && kiosk && paused && (
              <div className="banner">Tour paused; it goes on after a minute without a click or key.</div>
            )}
            {offline && data && <div className="banner warn">Live updates paused: {errorText(live.error)}</div>}
            {fresh && fresh.depth.used < fresh.depth.requested && (
              <div className="banner">Showing depth {fresh.depth.used}: deeper levels are collapsed to stay readable.</div>
            )}
            {tooBig.length > 0 && (
              <div className="banner">
                {tooBig.map((n) => n.name).join(', ')} {tooBig.length > 1 ? 'are' : 'is'} too large to open here; open it from its panel.
              </div>
            )}
            {fresh?.truncated && <div className="banner">Showing the first 500 nodes; see New nodes for the rest.</div>}
            {lensNote && (
              <div className="banner" role="status">
                {lensNote}
              </div>
            )}
            {data?.warming && <div className="banner">Loading traffic and health: the server's first poll isn't in yet.</div>}
            {noData && <div className="banner">No data at this moment: no exporter reported.</div>}
            {folded?.hidden && (folded.hidden.links > 0 || folded.hidden.cards > 0 || folded.hidden.boxed > 0) && (
              <div className="banner hidden-pill" role="status">
                {`${showHidden ? 'Showing' : 'Hidden'}: ${folded.hidden.kinds.join(', ')} · ${[
                  folded.hidden.links && plural(folded.hidden.links, 'link'),
                  folded.hidden.cards && plural(folded.hidden.cards, 'card'),
                  folded.hidden.boxed && `${folded.hidden.boxed} folded`,
                ]
                  .filter(Boolean)
                  .join(', ')}`}
                <button className="link" aria-pressed={showHidden} onClick={() => setShowHidden(!showHidden)}>
                  {showHidden ? 'Hide' : 'Show'}
                </button>
              </div>
            )}
          </div>
          <ReactFlowProvider>
            {!data || !drawn ? (
              <Empty>{live.error != null ? errorText(live.error) : 'Loading the map...'}</Empty>
            ) : !data.nodes?.length ? (
              <Empty>
                Nothing discovered here yet. <Link to="/datasources" search={(s) => s}>Check the datasources</Link>.
              </Empty>
            ) : !drawn.nodes?.length ? (
              <Empty>
                Only system services here.{' '}
                <button className="link" onClick={toggleSystem}>
                  Show them
                </button>
                .
              </Empty>
            ) : (
              <Canvas
                data={drawn}
                scope={shown!.scope}
                direction={direction}
                lens={lens}
                expand={expand}
                sel={gone ? null : sel}
                setSel={setSel}
                onToggle={toggle}
                anchor={anchor}
                reveal={reveal}
                silent={silent}
                hidden={hiddenIn}
                idle={idleIn}
                onIdle={showIdle}
                onChip={pickChip}
              />
            )}
          </ReactFlowProvider>
          {replay && <ReplayBar rp={rp} win={replay} setWin={setReplay} />}
          {(selNode || selEdge || selAlert || selAlerts) && data && (
            <DetailPanel
              node={selNode}
              edge={selEdge}
              alert={selAlert}
              alerts={selAlerts ? alerts : undefined}
              onPickAlert={pickAlert}
              nodes={drawn?.nodes ?? []}
              edges={drawn?.edges ?? []}
              onSelect={(s) => {
                if (s?.kind === 'node') reveal.current = { id: s.id };
                claim = true;
                setSel(s);
              }}
              onOpen={(id) => {
                claim = true;
                openNode(id);
              }}
              replay={replay ? { ...replay, at: frame?.at } : undefined}
              canEdit={canEdit && !replay}
              live={!replay}
              lens={lens}
              onClose={closePanel}
            />
          )}
        </div>
        {children}
      </div>
    </>
  );
}

function ViewMenu(p: {
  arch: boolean;
  depth: number;
  direction: Direction;
  tour?: number;
  set: (s: Partial<MapSearch>) => void;
  hideSystem: boolean;
  hidden: number;
  toggleSystem: () => void;
}) {
  return (
    <Menu
      title="View settings"
      buttonClass="btn icon-btn"
      menuClass="form"
      button={
        <>
          <SlidersHorizontal size={15} />
          <span className="hide-sm">View</span>
        </>
      }
    >
      {(close) => (
        <>
          <button
            className="btn"
            aria-pressed={!!p.tour}
            title="Move the focus through alerts and the busiest links every 10 s"
            onClick={() => {
              p.set({ tour: p.tour ? undefined : 10 });
              close();
            }}
          >
            <Play size={15} /> {p.tour ? 'Stop the tour' : 'Tour the map'}
          </button>
          {!p.arch && (
            <label>
              Levels shown
              <select name="depth" value={p.depth} onChange={(e) => p.set({ depth: Number(e.target.value) as 1 | 2 | 3 })}>
                <option value={1}>1: what is here</option>
                <option value={2}>2: and what is inside</option>
                <option value={3}>3: one level deeper</option>
              </select>
            </label>
          )}
          {!p.arch && (
            <div className="field">
              Flow direction
              <div className="seg" role="group" aria-label="Direction">
                {(['right', 'down', 'left', 'up'] as const).map((d) => {
                  const Icon = dirIcons[d];
                  return (
                    <button
                      key={d}
                      title={`Flow ${d}`}
                      aria-label={`Flow ${d}`}
                      aria-pressed={p.direction === d}
                      className={p.direction === d ? 'on' : ''}
                      onClick={() => p.set({ dir: d })}
                    >
                      <Icon size={15} />
                    </button>
                  );
                })}
              </div>
            </div>
          )}
          <label className="check">
            <input type="checkbox" name="hide-system" checked={p.hideSystem} onChange={p.toggleSystem} />
            Hide system services
            {p.hidden > 0 && <small>{p.hidden} here</small>}
          </label>
        </>
      )}
    </Menu>
  );
}

function UserMenu() {
  const { me } = useRouteContext({ from: '__root__' });
  // Some providers' access tokens carry no name; the ID token's profile does.
  const profile = useAuth().user?.profile;
  const name = profile?.name ?? profile?.preferred_username ?? profile?.email ?? me.name ?? me.subject;
  const admin = me.role === 'admin';
  return (
    <Menu title={`${name} (${me.role})`} buttonClass="avatar" button={name.slice(0, 1).toUpperCase()}>
      {(close) => (
        <>
          <div className="menu-head">
            <b>{name}</b>
            {me.role}
          </div>
          <Link to="/nodes" search={(s) => s} onClick={close}>
            <Sparkles size={16} /> New nodes
          </Link>
          {admin && (
            <Link to="/datasources" search={(s) => s} onClick={close}>
              <Database size={16} /> Datasources
            </Link>
          )}
          {admin && (
            <Link to="/audit" search={(s) => s} onClick={close}>
              <ScrollText size={16} /> Audit log
            </Link>
          )}
          <Link to="/settings" search={(s) => s} onClick={close}>
            <Settings size={16} /> Settings
          </Link>
          <hr />
          <button onClick={signout}>
            <LogOut size={16} /> Sign out
          </button>
        </>
      )}
    </Menu>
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

// A laid-out generation: the boxes and routes ELK made for one structure,
// with the frames and parents it assumed. It stays on screen until the
// next one lands, so cards and frames never mix generations.
type Gen = Layout & { shape: string; scope: string; frames: Set<string>; parents: Map<string, string | null> };

// takesFocus says a box is a card the keyboard reaches: any node's, and an
// organization's card or open frame; not a frame the map adds around a view.
const takesFocus = (n: Node) => !synthetic(n.id) || canExpand(n) || n.id.startsWith(`${outsideId}/`) || isBox(n.id);

// readingOrder lists a layout's boxes as a reader goes along the flow:
// layer by layer, across each layer, every frame followed by its contents.
function readingOrder(gen: Gen, direction: Direction): string[] {
  const kids = new Map<string | null, string[]>();
  for (const id of gen.boxes.keys()) {
    const p = gen.parents.get(id) ?? null;
    kids.set(p, [...(kids.get(p) ?? []), id]);
  }
  const [f, size] = direction === 'right' || direction === 'left' ? (['x', 'width'] as const) : (['y', 'height'] as const);
  const a = f === 'x' ? 'y' : 'x';
  const back = direction === 'left' || direction === 'up';
  const box = (id: string) => gen.boxes.get(id)!;
  const reading = (ids: string[]) => {
    const start = (id: string) => (back ? -(box(id)[f] + box(id)[size]) : box(id)[f]);
    const layer = new Map<string, number>();
    let n = -1;
    let end = -Infinity;
    for (const id of [...ids].sort((p, q) => start(p) - start(q))) {
      if (start(id) >= end) n++;
      end = Math.max(end, start(id) + box(id)[size]);
      layer.set(id, n);
    }
    return [...ids].sort((p, q) => layer.get(p)! - layer.get(q)! || box(p)[a] - box(q)[a]);
  };
  const out: string[] = [];
  const walk = (p: string | null) => {
    for (const id of reading(kids.get(p) ?? [])) out.push(id), walk(id);
  };
  walk(null);
  return out;
}

// around is the box holding points.
function around(pts: XY[]): Box {
  const xs = pts.map((p) => p.x);
  const ys = pts.map((p) => p.y);
  const [x, y] = [Math.min(...xs), Math.min(...ys)];
  return { x, y, width: Math.max(...xs) - x, height: Math.max(...ys) - y };
}

// halfway is the point half a polyline's length along it.
function halfway(pts: XY[]): XY {
  const len = (i: number) => Math.hypot(pts[i + 1].x - pts[i].x, pts[i + 1].y - pts[i].y);
  let left = pts.slice(1).reduce((sum, _, i) => sum + len(i), 0) / 2;
  for (let i = 0; i < pts.length - 1; i++) {
    const l = len(i);
    if (left <= l && l > 0) return { x: pts[i].x + ((pts[i + 1].x - pts[i].x) * left) / l, y: pts[i].y + ((pts[i + 1].y - pts[i].y) * left) / l };
    left -= l;
  }
  return pts[0];
}

// absolute returns a box's position on the canvas: ELK's are relative to
// the parent frame.
function absolute(g: Gen, id: string): Box | undefined {
  const b = g.boxes.get(id);
  if (!b) return undefined;
  const p = g.parents.get(id);
  const up = p ? absolute(g, p) : undefined;
  return up ? { ...b, x: b.x + up.x, y: b.y + up.y } : b;
}

function Canvas(props: {
  data: Topology;
  scope: string;
  direction: Direction;
  lens: Lens;
  expand: string[];
  sel: Selection;
  setSel: (s: Selection) => void;
  onToggle: (n: Node, deselect?: boolean) => void;
  anchor: RefObject<Anchor | undefined>;
  reveal: RefObject<{ id: string; frame?: boolean } | undefined>;
  silent: Set<string>;
  hidden: Map<string, number>;
  idle: Map<string, Idle>;
  onIdle: (frame: string) => void;
  onChip: (nodeId: string) => void;
}) {
  const { data, scope, direction, lens, expand, sel, setSel, onToggle, anchor, reveal, silent, hidden, idle, onIdle, onChip } = props;
  // The architecture lens's cards come from the server in columns, with no
  // frames, regions or labels to add.
  const arch = lens === 'architecture';
  const flow = useReactFlow();
  const wrap = useRef<HTMLDivElement>(null);
  const nodes = useKeep(
    useMemo(
      () =>
        arch ? (data.nodes ?? []) : clientsRegion(
          outsideRegion(
            zoneFrames(frameMembers(placeStubs(liftExternals(data.nodes ?? []), data.edges ?? []), data.path?.at(-1))),
            data.edges ?? [],
          ),
          data.edges ?? [],
        ),
      [data.nodes, data.edges, data.path, arch],
    ),
  );
  const edges = useKeep(useMemo(() => validEdges(nodes, data.edges ?? []), [nodes, data.edges]));
  const frames = useMemo(() => new Set(nodes.flatMap((n) => (n.parent_id ? [n.parent_id] : []))), [nodes]);

  // Labels are measured in the card font, so measure again once it loads.
  const [font, setFont] = useState(false);
  useEffect(() => {
    document.fonts.load(`500 14px ${getComputedStyle(document.documentElement).fontFamily}`).then(() => setFont(true));
  }, []);
  const labelConfig = useMemo(() => ariaLabels(arch), [arch]);
  // A small architecture map widens its cards to fit the longest name.
  const big = arch && nodes.length <= roomy;
  const width = useMemo(
    () => (big ? roomyWidth(nodes.filter((n) => !frames.has(n.id))) : undefined),
    [big, nodes, frames, font],
  );
  // Re-layout only when the structure changes, not on every traffic patch.
  const shape = useMemo(
    () =>
      JSON.stringify([
        direction,
        width,
        nodes.map((n) => [n.id, n.parent_id, n.type, frames.has(n.id), n.role ?? '']).sort(),
        edges.map((e) => [e.id, e.source, e.target, edgeLabel(e)]).sort(),
      ]),
    [direction, width, nodes, edges, frames],
  );
  const [gen, setGen] = useState<Gen>();
  // The layouts of this view by shape, so closing what was opened puts
  // every card back where it was.
  const seen = useRef({ view: '', gens: new Map<string, Gen>(), levels: new Map() });
  useEffect(() => {
    let live = true;
    const view = `${scope}|${direction}`;
    if (seen.current.view !== view) seen.current = { view, gens: new Map(), levels: new Map() };
    const cached = seen.current.gens.get(shape);
    if (cached) {
      setGen(place(cached));
      return;
    }
    const parents = new Map(nodes.map((n) => [n.id, n.parent_id ?? null]));
    // The last layout of this view seeds this one, so cards keep their places.
    const was = gen?.scope === scope && fitted.current === view ? gen : undefined;
    layout(nodes, edges, frames, direction, was, seen.current.levels, arch, width).then(
      (l) => {
        if (!live) return;
        const g = { ...l, shape, scope, frames, parents };
        seen.current.gens.set(shape, g);
        setGen(place(g));
      },
      (err) => console.error('layout failed', err),
    );
    return () => {
      live = false;
    };
  }, [shape]); // shape stands for nodes, edges, frames, and direction

  // place moves a new layout of the same view by the map's shift, and after
  // an expand or collapse changes the shift so a card stays where it was on
  // screen: the selected card when the layout keeps it, so the reader keeps
  // what they are looking at, else the toggled node's top-left, under the
  // pointer. The camera stays put; the cards around it move.
  const shift = useRef({ x: 0, y: 0 });
  const place = (g: Gen): Gen => {
    const held = anchor.current;
    if (fitted.current !== `${g.scope}|${direction}`) shift.current = { x: 0, y: 0 };
    else if (held && !held.fit && prev.current) {
      const was = prev.current;
      const keep = [sel?.kind === 'node' ? sel.id : undefined, held.id].find(
        (id) => id && absolute(was, id) && absolute(g, id),
      );
      const a = keep && absolute(was, keep);
      const b = keep && absolute(g, keep);
      if (a && b) shift.current = { x: a.x - b.x, y: a.y - b.y };
    }
    const { x: dx, y: dy } = shift.current;
    if (!dx && !dy) return g;
    const boxes = new Map([...g.boxes].map(([id, b]) => [id, g.parents.get(id) ? b : { ...b, x: b.x + dx, y: b.y + dy }]));
    const move = (p: XY) => ({ x: p.x + dx, y: p.y + dy });
    const routes = new Map([...g.routes].map(([id, r]) => [id, { points: r.points.map(move), label: r.label && move(r.label) }]));
    return { ...g, boxes, routes };
  };

  // On a new generation: fit when the view or direction changed, and again
  // when a later layout of that view has other cards, until the user pans,
  // zooms or opens something, since the view's first layout can come from
  // partial data; and hide links while cards slide to their new places.
  const prev = useRef<Gen>(undefined);
  const fitted = useRef('');
  const refit = useRef(false);
  const fittedCards = useRef('');
  const [settling, setSettling] = useState(false);
  const [focusEdge, setFocusEdge] = useState<string | null>(null);
  useEffect(() => {
    if (!gen) return;
    const old = prev.current;
    prev.current = gen;
    const view = `${gen.scope}|${direction}`;
    // A layout can land before the toggled node's new contents do; the
    // anchor stays until one shows them.
    const toggled = anchor.current;
    const landed = !toggled || gen.frames.has(toggled.id) === toggled.open || Date.now() > toggled.until;
    if (landed) anchor.current = undefined;
    if (toggled) refit.current = !!toggled.fit;
    // A view loaded with a selection, such as from a link, centres it
    // instead of fitting the map; one with a group or host open in place
    // opens as the plain view does, panned as far as it takes to show that.
    const fitOrFocus = () => {
      const open = nodes.find((n) => n.type !== 'network' && expand.includes(n.node_id) && gen.frames.has(n.id))?.id;
      if (!(sel && (sel.kind === 'node' || sel.kind === 'edge') && focusOn(gen, sel.id)))
        // The architecture lens is small by design: it always shows whole.
        fit(gen, arch ? 0 : 0.5, toggled?.fit ? toggled.id : undefined, toggled ? undefined : open);
    };
    // A later layout of the same cards, such as after a link came or went,
    // keeps the camera; only a new set of cards refits it.
    const cards = [...gen.boxes.keys()].sort().join('\n');
    if (fitted.current !== view) {
      fitted.current = view;
      refit.current = true;
      fittedCards.current = cards;
      fitOrFocus();
    } else if (refit.current && (toggled?.fit || cards !== fittedCards.current)) {
      fittedCards.current = cards;
      fitOrFocus();
    }
    // The card and its toggle button are redrawn, so focus moves to the new
    // one, without moving the camera, which the anchor holds.
    if (toggled?.focus && landed)
      requestAnimationFrame(() =>
        focusQuietly(
          wrap.current?.querySelector<HTMLElement>(
            `.react-flow__node[data-id="${CSS.escape(toggled.id)}"]${toggled.focus === 'button' ? ' button.expand' : ''}`,
          ),
          true,
        ),
      );
    // An organization opened past the canvas's edge pans into view, unless
    // a selected card holds the camera. Any other card opened in place
    // shows as much of itself as fits, its top first, by the least pan at
    // the same zoom.
    const holds = sel?.kind === 'node' && !!old && !!absolute(old, sel.id) && !!absolute(gen, sel.id);
    const b = toggled?.open && landed ? absolute(gen, toggled.id) : undefined;
    if (b && toggled!.id.startsWith(`${outsideId}/`)) {
      if (!holds) showBox(b, { ...b, height: 56 });
    } else if (b && !toggled!.fit && gen.frames.has(toggled!.id)) showBox(b);
    if (!old) return;
    setSettling(true);
    const t = setTimeout(() => setSettling(false), 340);
    return () => clearTimeout(t);
  }, [gen]);

  // Ending a card's or link's selection, as Escape does, puts the camera
  // back where it was before the selection, in the same view; one the view
  // opened with goes back to how the view opens, which in the architecture
  // lens is the whole map.
  const selected = sel?.kind === 'node' || sel?.kind === 'edge';
  const wasSelected = useRef(selected);
  const before = useRef<{ v: Viewport; view: string }>(undefined);
  useEffect(() => {
    const here = gen && `${gen.scope}|${direction}`;
    if (selected && !wasSelected.current) before.current = here ? { v: view(), view: here } : undefined;
    if (wasSelected.current && !selected && gen) {
      const b = before.current;
      if (b && b.view === here) moveTo(b.v, 320);
      else if (arch) fit(gen);
      else if (!b) fit(gen, 0.5);
      before.current = undefined;
    }
    wasSelected.current = selected;
  }, [selected]);

  // aim is where the camera's last move is going, so a move made while it
  // is still under way starts from there, not from part way.
  const aim = useRef<{ v: Viewport; until: number }>(undefined);
  // A move that keeps the zoom only pans: the default interpolation zooms
  // out and back in on the way.
  const moveTo = (v: Viewport, duration: number) => {
    const pan = Math.abs(view().zoom - v.zoom) < 1e-6;
    aim.current = { v, until: performance.now() + duration };
    flow.setViewport(v, { duration, ...(pan && { interpolate: 'linear' as const }) });
  };
  const view = () => (aim.current && performance.now() < aim.current.until ? aim.current.v : flow.getViewport());
  // atFit is where the last fit put the camera, and how to fit again: the
  // map refits when the canvas changes size while the camera is still there.
  const atFit = useRef<{ v: Viewport; again: (g: Gen) => void }>(undefined);
  const resized = useRef<() => void>(undefined);
  resized.current = () => {
    const f = atFit.current;
    const v = view();
    if (f && gen && sel?.kind !== 'node' && sel?.kind !== 'edge' && Math.abs(v.x - f.v.x) < 1 && Math.abs(v.y - f.v.y) < 1 && Math.abs(v.zoom - f.v.zoom) < 1e-4) f.again(gen);
  };
  useEffect(() => {
    if (!wrap.current) return;
    let size = '';
    const ro = new ResizeObserver(([e]) => {
      const now = `${Math.round(e.contentRect.width)}x${Math.round(e.contentRect.height)}`;
      if (size && now !== size) resized.current?.();
      size = now;
    });
    ro.observe(wrap.current);
    return () => ro.disconnect();
  }, []);

  const bounds = (g: Gen) => {
    const xs: number[] = [];
    const ys: number[] = [];
    for (const [id, b] of g.boxes) if (!g.parents.get(id)) xs.push(b.x, b.x + b.width), ys.push(b.y, b.y + b.height);
    for (const r of g.routes.values()) for (const p of r.points) xs.push(p.x), ys.push(p.y);
    // Room for the column headers above the cards.
    if (arch && ys.length) ys.push(Math.min(...ys) - colHead);
    return { xs, ys };
  };
  // fit shows the whole map, or with floor no smaller than that scale: a
  // map too large for it shows the network it is about, the one just
  // opened, the view's own, or the largest open, with Clients, where
  // traffic comes from, and the head of Outside, where it goes, as far as
  // they fit; else it starts at the network's top-left, with Outside's
  // header, or else Clients, too when that fits beside it, the rest a pan
  // away. show is a frame to pan to by the least move, as far as it fits.
  // The Fit button shows the whole map at any scale.
  const fit = (g: Gen, floor = 0, about?: string, show?: string) => {
    const { xs, ys } = bounds(g);
    if (!xs.length) return;
    const s = show && absolute(g, show);
    const go = (v: Viewport) => {
      const to = s ? reach(v, s) : v;
      atFit.current = { v: to, again: (g) => fit(g, floor, about) };
      moveTo(to, 320);
    };
    const frame = (xs: number[], ys: number[], maxZoom: number, minZoom: number) => go(framing(xs, ys, maxZoom, minZoom));
    const [x, y] = [Math.min(...xs), Math.min(...ys)];
    const [w, h] = [Math.max(...xs) - x || 1, Math.max(...ys) - y || 1];
    const a = area(w, h);
    if (Math.min(1.1, (a.x1 - a.x0) / w, (a.y1 - a.y0) / h) >= floor) return frame(xs, ys, 1.1, 0);
    const open = [...g.frames].filter((id) => id === hereId || (!g.parents.get(id) && !synthetic(id)));
    const size = (id: string) => (g.boxes.get(id)?.width ?? 0) * (g.boxes.get(id)?.height ?? 0);
    const id = [about, open.includes(hereId) ? hereId : undefined, open.sort((p, q) => size(q) - size(p))[0]].find(
      (id) => id && g.boxes.has(id),
    );
    let b = (id && absolute(g, id)) || { x, y, width: w, height: h };
    const f = free();
    const [x0, y0] = [Math.max(a.x0, f.x0 + 16), Math.max(a.y0, f.y0 + 16)];
    const fits = (xs: number[], ys: number[]) =>
      (Math.max(...xs) - Math.min(...xs)) * floor <= a.x1 - x0 && (Math.max(...ys) - Math.min(...ys)) * floor <= a.y1 - y0;
    const c = !g.parents.get(clientsId) ? g.boxes.get(clientsId) : undefined;
    if (c) {
      const [cx, cy] = [
        [Math.min(c.x, b.x), Math.max(c.x + c.width, b.x + b.width)],
        [Math.min(c.y, b.y), Math.max(c.y + c.height, b.y + b.height)],
      ];
      if (fits(cx, cy)) b = { x: cx[0], y: cy[0], width: cx[1] - cx[0], height: cy[1] - cy[0] };
    }
    const o = !g.parents.get(outsideId) ? g.boxes.get(outsideId) : undefined;
    // The head of Outside: its first cards.
    const head = o && { x: o.x, y: o.y, width: Math.min(o.width, 300), height: Math.min(o.height, 220) };
    const [bx, by] = [
      [b.x, b.x + b.width],
      [b.y, b.y + b.height],
    ];
    if (head) {
      const [hx, hy] = [
        [...bx, head.x, head.x + head.width],
        [...by, head.y, head.y + head.height],
      ];
      if (fits(hx, hy)) return frame(hx, hy, 1.1, floor);
    } else if (fits(bx, by)) return frame(bx, by, 1.1, floor);
    // Anchored at the top-left, not centred, so each layout of the view
    // opens on the same corner.
    let [left, top] = [b.x, b.y];
    if (head && fits([b.x, head.x + head.width], [b.y, head.y, head.y + 48])) [left, top] = [Math.min(b.x, head.x), Math.min(b.y, head.y)];
    else if (c && fits([c.x, b.x + 400], [b.y, c.y])) [left, top] = [Math.min(b.x, c.x), Math.min(b.y, c.y)];
    go({ x: x0 - left * floor, y: y0 - top * floor, zoom: floor });
  };

  // area is the free canvas (see free) left uncovered by the minimap and
  // the controls: above them or beside them, whichever shows the box larger.
  // Without panel, it is as if no panel were open.
  const area = (w: number, h: number, panel = true) => {
    const f = wrap.current ? free(panel) : { x0: 0, y0: 0, x1: 800, y1: 600 };
    const [W, H, top] = [f.x1, f.y1, f.y0];
    const pad = 32;
    if (matchMedia('(max-width: 760px)').matches) return { x0: pad / 2, y0: top + pad, x1: W - pad / 2, y1: H - 70 };
    const above = { x0: pad, y0: top + pad, x1: W - pad, y1: H - minimap.height - 30 };
    const beside = { x0: minimap.width + 30, y0: top + pad, x1: W - 70, y1: H - pad };
    const scale = (a: typeof above) => Math.min((a.x1 - a.x0) / w, (a.y1 - a.y0) / h);
    return scale(above) >= scale(beside) ? above : beside;
  };

  // framing centres the area the points span in the uncovered canvas, no
  // closer than maxZoom and no farther than minZoom.
  const framing = (xs: number[], ys: number[], maxZoom: number, minZoom: number): Viewport => {
    const [x, y] = [Math.min(...xs), Math.min(...ys)];
    const [w, h] = [Math.max(...xs) - x || 1, Math.max(...ys) - y || 1];
    const a = area(w, h);
    const zoom = Math.max(minZoom, Math.min(maxZoom, (a.x1 - a.x0) / w, (a.y1 - a.y0) / h));
    return { x: (a.x0 + a.x1 - w * zoom) / 2 - x * zoom, y: (a.y0 + a.y1 - h * zoom) / 2 - y * zoom, zoom };
  };

  // Zooming out stops a little past where the whole map fits.
  const minZoom = useMemo(() => {
    if (!gen) return 0.1;
    const { xs, ys } = bounds(gen);
    if (!xs.length) return 0.1;
    const W = wrap.current?.clientWidth ?? 800;
    const H = wrap.current?.clientHeight ?? 600;
    const fitZoom = Math.min(W / (Math.max(...xs) - Math.min(...xs) || 1), H / (Math.max(...ys) - Math.min(...ys) || 1));
    return Math.min(0.1, fitZoom * 0.5);
  }, [gen]);

  // A selection dims everything not linked to it.
  const lit = useMemo(() => {
    if (sel?.kind !== 'node' && sel?.kind !== 'edge') return null;
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const keep = new Set<string>();
    if (sel.kind === 'node') {
      keep.add(sel.id);
      for (const e of edges) {
        if (e.source === sel.id) keep.add(e.target);
        if (e.target === sel.id) keep.add(e.source);
      }
      for (const n of nodes) if (n.parent_id === sel.id) keep.add(n.id);
    } else {
      const e = edges.find((x) => x.id === sel!.id);
      if (e) keep.add(e.source).add(e.target);
    }
    for (const id of [...keep]) for (let p = byId.get(id)?.parent_id; p; p = byId.get(p)?.parent_id) keep.add(p);
    return keep;
  }, [sel, nodes, edges]);
  const litEdge = (e: Edge) =>
    !lit || (sel?.kind === 'edge' ? e.id === sel.id : e.source === sel?.id || e.target === sel?.id);

  // rove is the card that last had focus: the map's stop in the page's tab
  // sequence while the view holds it.
  const [rove, setRove] = useState<string>();

  const labels = useMemo(() => cardLabels(nodes, width, big ? 16 : 14), [nodes, width, big, font]);

  // Cards whose parent changed since the last generation jump rather than
  // slide: their positions are relative to a different frame.
  const flowNodes: MapNode[] = useMemo(() => {
    if (!gen) return [];
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const depthOf = (n?: Node): number => (n?.parent_id ? 1 + depthOf(byId.get(n.parent_id)) : 0);
    const zoneOf = (n: Node) => {
      const p = n.parent_id ? byId.get(n.parent_id) : undefined;
      return p && isZone(p) ? p.name : undefined;
    };
    const before = prev.current && prev.current !== gen ? prev.current : undefined;
    // The map is one stop in the page's tab sequence: the card that last had
    // focus, else the selected card, else the first card in reading order.
    // Arrow keys move between cards.
    const focusable = (n?: Node) => !!n && takesFocus(n);
    const entry =
      [rove, sel?.kind === 'node' ? sel.id : undefined].find((id) => id && gen.boxes.has(id) && focusable(byId.get(id))) ??
      readingOrder(gen, direction).find((id) => focusable(byId.get(id)));
    return nodes
      .filter((n) => gen.boxes.has(n.id) && gen.parents.get(n.id) === (n.parent_id ?? null))
      .map((n) => ({ n, d: depthOf(n) }))
      .sort((a, b) => a.d - b.d)
      .map(({ n }) => {
        const b = gen.boxes.get(n.id)!;
        const isFrame = gen.frames.has(n.id);
        const size = nodeSize(n, isFrame, width) ?? { width: b.width, height: b.height };
        const jump = before?.parents.has(n.id) && before.parents.get(n.id) !== (n.parent_id ?? null);
        return {
          id: n.id,
          type: isBox(n.id) ? 'box' : isFrame ? 'frame' : n.type === 'stub' ? 'stub' : 'card',
          position: { x: b.x, y: b.y },
          ...size,
          parentId: n.parent_id ?? undefined,
          data: {
            node: n,
            dir: direction,
            lens,
            // An organization's frame shows only while it is open.
            open: synthetic(n.id) ? n.id.startsWith(`${outsideId}/`) : expand.includes(n.node_id),
            onToggle,
            label: labels.get(n.id),
            hidden: hidden.get(n.id),
            idle: idle.get(n.id),
            onIdle,
            onChip,
          },
          // A zone is announced as a group, and every card in it says so.
          ...(isZone(n) ? { ariaRole: 'group' as const } : {}),
          ariaLabel:
            n.type === 'stub'
              ? `${n.name}, outside this view`
              : isZone(n)
                ? `${n.name}, ${n.child_count} inside`
                : isBox(n.id)
                  ? `${n.name}, ${n.attributes?.caption}, ${n.status}; press enter to show the first`
                : synthetic(n.id) && canExpand(n)
                  ? `${n.name}, organization, ${n.attributes?.caption}, ${n.status}; press enter to open it`
                  : n.id.startsWith(`${outsideId}/`)
                    ? `${n.name}, organization, open; press enter to close it`
                    : `${n.name}, ${typeName(n)}, ${n.status}${n.alert_count ? `, ${alertsText(n)}` : ''}${canExpand(n) ? ', closed' : isFrame ? ', open' : ''}${zoneOf(n) ? `, in ${zoneOf(n)}` : ''}`,
          draggable: false,
          deletable: false,
          // Frames the map adds, such as the one around the members of the
          // network the view is inside, stand for no node: nothing to select.
          // An organization's card or frame takes focus, and Enter opens or
          // closes it.
          ...(synthetic(n.id) ? { selectable: false, focusable: takesFocus(n) } : {}),
          ...(focusable(n)
            ? { domAttributes: { tabIndex: n.id === entry ? 0 : -1 } }
            : isZone(n)
              ? { domAttributes: { 'aria-roledescription': undefined, 'aria-describedby': undefined } }
              : {}),
          selected: sel?.kind === 'node' && sel.id === n.id,
          className: [lit && !lit.has(n.id) ? 'dim' : '', jump ? 'jump' : ''].join(' ').trim() || undefined,
        };
      });
  }, [gen, nodes, direction, lens, expand, sel, rove, lit, onToggle, labels, hidden, idle, onChip]);

  const names = useMemo(() => new Map(nodes.map((n) => [n.id, n.name])), [nodes]);
  // Stable, so links are not redrawn when setSel changes.
  const setSelRef = useRef(setSel);
  setSelRef.current = setSel;
  const pickEdge = useCallback((id: string) => setSelRef.current({ kind: 'edge', id }), []);
  const flowEdges: MapEdge[] = useMemo(
    () =>
      edges
        .filter((e) => gen?.routes.has(e.id))
        .map((e) => ({
          id: e.id,
          source: e.source,
          target: e.target,
          type: arch ? 'arch' : 'traffic',
          ariaLabel: `Link from ${names.get(e.source)} to ${names.get(e.target)}${gen!.routes.get(e.id)?.back ? ', against the flow' : ''}${e.hidden?.length ? `, ${e.hidden.join(', ')}` : ''}`,
          deletable: false,
          data: { edge: e, route: gen!.routes.get(e.id), noData: silent.has(e.id), focused: e.id === focusEdge, onPick: pickEdge },
          zIndex: sel?.id === e.id ? 2 : 1,
          // Out of the page's tab sequence: a selected card's panel lists its
          // links.
          domAttributes: { tabIndex: -1 },
          selected: sel?.kind === 'edge' && sel.id === e.id,
          markerEnd: {
            type: MarkerType.ArrowClosed,
            width: arch ? 9 : 12,
            height: arch ? 9 : 12,
            markerUnits: 'userSpaceOnUse',
            color: lineColor[e.status],
          },
          className: litEdge(e) ? undefined : 'dim',
        })),
    [edges, sel, lit, gen, names, silent, focusEdge, arch],
  );
  // The architecture lens's columns: each role's span across the canvas,
  // headed by its name, with a rule between two.
  const columns = useMemo(() => {
    if (!arch || !gen) return undefined;
    const role = new Map(nodes.map((n) => [n.id, n.role]));
    const span = new Map<string, { x0: number; x1: number }>();
    let [top, bottom] = [Infinity, -Infinity];
    for (const [id, b] of gen.boxes) {
      const r = role.get(id);
      if (!r || gen.parents.get(id)) continue;
      const s = span.get(r) ?? { x0: Infinity, x1: -Infinity };
      span.set(r, { x0: Math.min(s.x0, b.x), x1: Math.max(s.x1, b.x + b.width) });
      [top, bottom] = [Math.min(top, b.y), Math.max(bottom, b.y + b.height)];
    }
    const cols = roles.filter((r) => span.has(r)).map((r) => ({ role: r, ...span.get(r)! }));
    return cols.length ? { cols, top, bottom } : undefined;
  }, [arch, gen, nodes]);
  const keptNodes = useKeep(flowNodes);
  const keptEdges = useKeep(flowEdges);

  // The map's card elements that take focus, by id, and its one stop in the
  // page's tab sequence.
  const cardEls = () => {
    const root = wrap.current!;
    const els = new Map<string, HTMLElement>();
    for (const el of root.querySelectorAll<HTMLElement>('.react-flow__node[tabindex]')) els.set(el.getAttribute('data-id')!, el);
    const entry = root.querySelector<HTMLElement>('.react-flow__node[tabindex="0"]') ?? undefined;
    return { els, entry };
  };
  // away is the page's tab stop before or after the map, as the browser
  // would go on from its entry card.
  const away = (entry: HTMLElement | undefined, back: boolean) => {
    if (!entry) return undefined;
    const stops = [...document.querySelectorAll<HTMLElement>('a[href], button, input, select, textarea, [tabindex]')].filter(
      (s) => s.tabIndex >= 0 && !s.matches(':disabled') && s.getClientRects().length > 0 && s !== entry,
    );
    const after = (s: HTMLElement) => entry.compareDocumentPosition(s) & Node.DOCUMENT_POSITION_FOLLOWING;
    return back ? stops.filter((s) => !after(s)).at(-1) : stops.find(after);
  };
  // step finds the card an arrow key moves to: the nearest whose centre lies
  // that way, preferring ones in line; none when nothing does. A frame counts by its head, so its
  // cards lie below it.
  const step = (g: Gen, from: string, key: string, ids: string[]) => {
    const at = (id: string) => {
      const b = absolute(g, id)!;
      const h = g.frames.has(id) ? Math.min(b.height, 56) : b.height;
      return { x: b.x + b.width / 2, y: b.y + h / 2 };
    };
    const o = at(from);
    let best: string | undefined;
    let score = Infinity;
    for (const id of ids) {
      if (id === from || !g.boxes.has(id)) continue;
      const p = at(id);
      const [dx, dy] = [p.x - o.x, p.y - o.y];
      const [along, across] =
        key === 'ArrowRight' ? [dx, dy] : key === 'ArrowLeft' ? [-dx, dy] : key === 'ArrowDown' ? [dy, dx] : [-dy, dx];
      // Only cards within 45 degrees of the arrow count.
      if (along < 1 || Math.abs(across) > along) continue;
      const s = along + 2 * Math.abs(across);
      if (s < score) [best, score] = [id, s];
    }
    return best;
  };
  // free is the part of the canvas nothing covers, in canvas pixels: left
  // of the detail panel beside the map or above it as a bottom sheet, unless
  // not panel, below the banners, and above the replay bar.
  const free = (panel = true) => {
    const el = wrap.current!;
    const r = el.getBoundingClientRect();
    const out = { x0: 0, y0: 0, x1: el.clientWidth, y1: el.clientHeight };
    const map = el.closest('.map');
    // Where the panel ends up, while it still slides in: its layout box,
    // which its slide's transform doesn't move.
    const sheet = panel ? map?.querySelector<HTMLElement>('.panel') : null;
    const home = sheet?.offsetParent?.getBoundingClientRect();
    if (sheet && home) {
      const left = home.left + sheet.offsetLeft - r.left;
      const top = home.top + sheet.offsetTop - r.top;
      if (left > 200) out.x1 = Math.min(out.x1, left);
      else if (top > 100) out.y1 = Math.min(out.y1, top);
    }
    const notices = map?.querySelector<HTMLElement>('.notices');
    if (notices?.childElementCount) out.y0 = Math.max(out.y0, notices.getBoundingClientRect().bottom - r.top);
    const replay = map?.querySelector<HTMLElement>('.replay');
    if (replay) out.y1 = Math.min(out.y1, replay.getBoundingClientRect().top - r.top);
    return out;
  };

  // showBox brings a box into the free canvas by the least pan, at the same
  // zoom, as keyboard focus does. A box too large to show whole gives way
  // to orElse, when given.
  const showBox = (b: Box, orElse?: Box) => {
    if (!wrap.current) return;
    const { x, y, zoom } = view();
    const m = 24;
    const f = free();
    if (orElse && (b.width * zoom > f.x1 - f.x0 - 2 * m || b.height * zoom > f.y1 - f.y0 - 2 * m)) b = orElse;
    // How far to move a span so it shows, its start first when it is
    // larger than the canvas, as a frame's head is.
    const v = reach({ x, y, zoom }, b, m);
    if (v.x !== x || v.y !== y) moveTo(v, 240);
  };
  // reach moves viewport v by the least pan that shows box b in the free
  // canvas, its start first when it is larger, and clear of the zoom
  // controls and the minimap: up when that keeps its top in, else sideways.
  const reach = (v: Viewport, b: Box, m = 24): Viewport => {
    const f = free();
    const into = (lo: number, len: number, a: number, z: number) => {
      const shown = Math.min(len, z - a - 2 * m);
      return lo < a + m ? a + m - lo : lo + shown > z - m ? z - m - lo - shown : 0;
    };
    let dx = into(b.x * v.zoom + v.x, b.width * v.zoom, f.x0, f.x1);
    let dy = into(b.y * v.zoom + v.y, b.height * v.zoom, f.y0, f.y1);
    const [l, t] = [b.x * v.zoom + v.x + dx, b.y * v.zoom + v.y + dy];
    const [r, bt] = [l + Math.min(b.width * v.zoom, f.x1 - f.x0), t + Math.min(b.height * v.zoom, f.y1 - f.y0)];
    const c = covers().find((c) => l < c.x1 && r > c.x0 && t < c.y1 && bt > c.y0);
    if (c) {
      if (t - (bt - c.y0 + m) >= f.y0 + m) dy -= bt - c.y0 + m;
      else dx += c.x0 > (f.x0 + f.x1) / 2 ? -(r - c.x0 + m) : c.x1 - l + m;
    }
    return { x: v.x + dx, y: v.y + dy, zoom: v.zoom };
  };
  // covers are the zoom controls' and the minimap's boxes, in canvas pixels,
  // by their layout offsets: a card focused past the canvas's edge scrolls
  // the map for a moment, which moves their boxes on screen.
  const covers = () =>
    [...wrap.current!.querySelectorAll<HTMLElement>('.react-flow__controls, .react-flow__minimap')].map((e) => {
      let [x, y] = [0, 0];
      for (let p: Element | null = e; p instanceof HTMLElement && p !== wrap.current; p = p.offsetParent) [x, y] = [x + p.offsetLeft, y + p.offsetTop];
      return { x0: x, y0: y, x1: x + e.offsetWidth, y1: y + e.offsetHeight };
    });

  // focus centres a selection in the free canvas at a readable scale: it
  // keeps the zoom when that is readable and shows the whole box, else
  // zooms to show it, between readable and 1:1. A box too large to show
  // whole at a readable scale gives way to orElse, such as a frame's head
  // or a link's label, so the camera never shrinks cards past reading.
  const focus = (b: Box, orElse?: Box) => {
    if (!wrap.current) return;
    const m = 32;
    const f = free();
    const fits = Math.min((f.x1 - f.x0 - 2 * m) / (b.width || 1), (f.y1 - f.y0 - 2 * m) / (b.height || 1));
    const z = scaleFor(fits, readable);
    if (fits < z && orElse) b = orElse;
    const at = { x: (f.x0 + f.x1) / 2 - (b.x + b.width / 2) * z, y: (f.y0 + f.y1) / 2 - (b.y + b.height / 2) * z, zoom: z };
    moveTo(reach(at, b), 450);
  };
  // scaleFor keeps the zoom when it is at least floor and the box fits,
  // else zooms to fit it, between floor and 1:1.
  const scaleFor = (fits: number, floor: number) => {
    const now = view().zoom;
    const z = now < floor ? Math.min(1, Math.max(floor, fits)) : Math.max(floor, Math.min(now, fits));
    return Math.max(z, minZoom);
  };
  // focusLink centres a link with its ends and label clear of the panel,
  // the minimap and the controls, at linkScale or larger; else its label
  // with its more telling end, else with its other end; else its label
  // with the end nearer it, as large as that fits. A link always shows
  // with one of its ends.
  const focusLink = (l: NonNullable<ReturnType<typeof linkBoxes>>) => {
    if (!wrap.current) return;
    const label = l.label ?? l.mid;
    const span = (bs: Box[]) => around(bs.flatMap((b) => [b, { x: b.x + b.width, y: b.y + b.height }]));
    const gap = (b: Box) => Math.hypot(b.x + b.width / 2 - (label.x + label.width / 2), b.y + b.height / 2 - (label.y + label.height / 2));
    const near = [...l.ends].sort((p, q) => gap(p) - gap(q))[0];
    const last: Box[] = near ? [label, near] : [label];
    const tries: Box[][] = [[label, ...l.ends], ...l.ends.map((e) => [label, e]), last];
    for (const [i, keep] of tries.entries()) {
      const v = frameIn(i ? span(keep) : l.whole, keep, i === tries.length - 1);
      if (v) return moveTo(v, 450);
    }
  };
  // frameIn centres box b at linkScale or larger: in the canvas clear of
  // the minimap and the controls (see area), else in the whole free canvas
  // when the boxes in keep stay clear of them there; with any, at whatever
  // scale fits, else nowhere.
  const frameIn = (b: Box, keep: Box[], any: boolean): Viewport | undefined => {
    const [w, h] = [b.width || 1, b.height || 1];
    const at = (a: { x0: number; y0: number; x1: number; y1: number }, z: number) => ({
      x: (a.x0 + a.x1) / 2 - (b.x + w / 2) * z,
      y: (a.y0 + a.y1) / 2 - (b.y + h / 2) * z,
      zoom: z,
    });
    const clear = (v: Viewport) =>
      !keep.some((k) => {
        const [x0, y0] = [k.x * v.zoom + v.x, k.y * v.zoom + v.y];
        const [x1, y1] = [x0 + k.width * v.zoom, y0 + k.height * v.zoom];
        return covers().some((c) => x0 < c.x1 + 8 && x1 > c.x0 - 8 && y0 < c.y1 + 8 && y1 > c.y0 - 8);
      });
    const a = area(w, h);
    const inA = Math.min((a.x1 - a.x0) / w, (a.y1 - a.y0) / h);
    if (inA >= linkScale) return at(a, scaleFor(inA, linkScale));
    const f = free();
    const g = { x0: f.x0 + 16, y0: f.y0 + 16, x1: f.x1 - 16, y1: f.y1 - 16 };
    const inG = Math.min((g.x1 - g.x0) / w, (g.y1 - g.y0) / h);
    const v = inG >= linkScale ? at(g, scaleFor(inG, linkScale)) : any ? at(g, Math.max(inG, minZoom)) : undefined;
    if (v && clear(v)) return v;
    return any ? at(a, Math.max(inA, minZoom)) : undefined;
  };
  // linkBoxes are the boxes a link shows by: its route with its label, just
  // the label, and the middle of the route by length, which a long link's
  // label can sit far from; with ends, the cards at its two ends too, an
  // open frame by its head, and those cards as ends, the more telling first:
  // the end outside the view's networks, else the target.
  const linkBoxes = (g: Gen, id: string, withEnds = false) => {
    const route = g.routes.get(id);
    if (!route) return undefined;
    const label = route.label && { x: route.label.x - 120, y: route.label.y - 16, width: 240, height: 32 };
    const m = halfway(route.points);
    const mid = { x: m.x - 120, y: m.y - 16, width: 240, height: 32 };
    const e = withEnds ? edges.find((x) => x.id === id) : undefined;
    const cards = e ? [e.source, e.target].map((id) => nodeBoxes(g, id)).flatMap((n) => (n ? [n.head ?? n.whole] : [])) : [];
    const pts = [
      ...route.points,
      ...[...(label ? [label] : []), ...cards].flatMap((b) => [b, { x: b.x + b.width, y: b.y + b.height }]),
    ];
    const away = (id: string) => ['external', 'stub'].includes(nodes.find((n) => n.id === id)?.type ?? '');
    const telling = e && (away(e.source) && !away(e.target) ? [e.source, e.target] : [e.target, e.source]);
    const ends = (telling ?? []).map((id) => nodeBoxes(g, id)).flatMap((n) => (n ? [n.head ?? n.whole] : []));
    return { whole: around(pts), label, mid, ends };
  };
  // nodeBoxes are a card's box and, for a frame, its head.
  const nodeBoxes = (g: Gen, id: string) => {
    const b = absolute(g, id);
    return b && { whole: b, head: g.frames.has(id) ? { ...b, height: 56 } : undefined };
  };

  // focusCard frames a card with the cards linked to it in the canvas clear
  // of the panel, the minimap and the controls: their bounding box,
  // centred as far as the minimap and controls allow, at the largest zoom
  // that shows them all, down to the floor: frameScale, or the scale the
  // whole map fits at when that is smaller, though not below linkScale.
  // When they can't all show there, the camera, at the floor, shows the
  // card whole and as many of them as it can, the nearer ones when it must
  // choose; with no links, the card is centred as focus does.
  const focusCard = (g: Gen, id: string, n: NonNullable<ReturnType<typeof nodeBoxes>>) => {
    if (!wrap.current) return;
    const scale = (b: Box, a = area(b.width || 1, b.height || 1)) =>
      Math.min((a.x1 - a.x0) / (b.width || 1), (a.y1 - a.y0) / (b.height || 1));
    const { xs, ys } = bounds(g);
    const map = around([{ x: Math.min(...xs), y: Math.min(...ys) }, { x: Math.max(...xs), y: Math.max(...ys) }]);
    const floor = Math.max(linkScale, Math.min(frameScale, scale(map, area(map.width || 1, map.height || 1, false))));
    const self = scale(n.whole) >= floor ? n.whole : (n.head ?? n.whole);
    const mid = { x: self.x + self.width / 2, y: self.y + self.height / 2 };
    const peers = [...new Set(edges.flatMap((e) => (e.source === id ? [e.target] : e.target === id ? [e.source] : [])))]
      .filter((p) => p !== id)
      .flatMap((p) => {
        const b = nodeBoxes(g, p);
        return b ? [b.head ?? b.whole] : [];
      });
    if (!peers.length) return focus(n.whole, n.head);
    const corners = (bs: Box[]) => bs.flatMap((b) => [b, { x: b.x + b.width, y: b.y + b.height }]);
    // Whether box b shows whole at viewport v, in the free canvas and clear
    // of the minimap and the controls, with a margin.
    const f = free();
    const m = 10;
    const cs = covers().map((c) => ({ x0: c.x0 - m / 2, y0: c.y0 - m / 2, x1: c.x1 + m / 2, y1: c.y1 + m / 2 }));
    const shows = (v: Viewport, b: Box) => {
      const [l, t, r, bt] = [b.x * v.zoom + v.x, b.y * v.zoom + v.y, (b.x + b.width) * v.zoom + v.x, (b.y + b.height) * v.zoom + v.y];
      return l >= f.x0 + m && r <= f.x1 - m && t >= f.y0 + m && bt <= f.y1 - m && !cs.some((c) => l < c.x1 && r > c.x0 && t < c.y1 && bt > c.y0);
    };
    // The places along one axis where a box's edge meets the canvas's or a
    // cover's, as camera offsets at zoom z, for each box in bs.
    const offsets = (bs: Box[], z: number, axis: 'x' | 'y') => {
      const len = axis === 'x' ? 'width' : 'height';
      const [lo, hi] = axis === 'x' ? [f.x0 + m, f.x1 - m] : [f.y0 + m, f.y1 - m];
      const stops = [lo, hi, ...cs.flatMap((c) => (axis === 'x' ? [c.x0, c.x1] : [c.y0, c.y1]))];
      return bs.flatMap((b) => stops.flatMap((s) => [s - b[axis] * z, s - (b[axis] + b[len]) * z]));
    };
    // place is the viewport at zoom z nearest to centring the box around bs
    // that shows every box in bs, if any.
    const place = (bs: Box[], z: number): Viewport | undefined => {
      const b = around(corners(bs));
      const c = { x: (f.x0 + f.x1) / 2 - (b.x + b.width / 2) * z, y: (f.y0 + f.y1) / 2 - (b.y + b.height / 2) * z };
      const box = [b];
      let best: { v: Viewport; d: number } | undefined;
      for (const x of [c.x, ...offsets(box, z, 'x')])
        for (const y of [c.y, ...offsets(box, z, 'y')]) {
          const v = { x, y, zoom: z };
          const d = Math.hypot(x - c.x, y - c.y);
          if ((!best || d < best.d) && bs.every((p) => shows(v, p))) best = { v, d };
        }
      return best?.v;
    };
    const all = [self, ...peers];
    const most = Math.min(1, scale(around(corners(all)), f));
    for (let z = Math.max(most, floor); z >= floor - 1e-9; z = z - 0.005 < floor && z > floor ? floor : z - 0.005) {
      const v = place(all, z);
      if (v) return moveTo(v, 450);
    }
    // At the floor, the place showing the card whole and the most linked
    // cards whole wins, then the one whose cards are nearest the card.
    const gap = (p: Box) => Math.hypot(p.x + p.width / 2 - mid.x, p.y + p.height / 2 - mid.y);
    let best = { v: undefined as Viewport | undefined, shown: [] as Box[], score: [-1, 0] };
    for (const x of offsets(all, floor, 'x'))
      for (const y of offsets(all, floor, 'y')) {
        const v = { x, y, zoom: floor };
        if (!shows(v, self)) continue;
        const shown = peers.filter((p) => shows(v, p));
        const score = [shown.length, -shown.reduce((s, p) => s + gap(p), 0)];
        if (score[0] > best.score[0] || (score[0] === best.score[0] && score[1] > best.score[1])) best = { v, shown, score };
      }
    if (!best.v) return focus(n.whole, n.head);
    moveTo(place([self, ...best.shown], floor) ?? best.v, 450);
  };

  // focusOn centres a card (see focusCard) or a link (see focusLink), and
  // reports whether this layout has it.
  const focusOn = (g: Gen, id: string) => {
    const n = nodeBoxes(g, id);
    if (n) return focusCard(g, id, n), true;
    const l = linkBoxes(g, id, true);
    if (l) return focusLink(l), true;
    return false;
  };
  // Every new selection of a card or link is centred, however it was made:
  // a click, a key, a panel's link, Back or Forward, or the tour. One the
  // layout doesn't hold yet waits for reveal. An expand or collapse holds
  // its anchor instead and moves no camera, even when it changes the
  // selection.
  const selKey = sel && `${sel.kind}:${sel.id}`;
  useEffect(() => {
    if (sel?.kind === 'node') setRove(sel.id);
  }, [selKey]);
  // A selection made from the panel takes focus once the map shows it: a
  // card's on the card, a link's on its panel's heading.
  useEffect(() => {
    if (!claim || !sel || !gen) return;
    if (sel.kind === 'node' && !gen.boxes.has(sel.id)) return;
    claim = false;
    requestAnimationFrame(() =>
      focusQuietly(sel.kind === 'node' ? cardEl(sel.id) : document.querySelector<HTMLElement>('.panel h2[tabindex]'), true),
    );
  }, [selKey, gen]);
  useEffect(() => {
    if (!sel || !gen || reveal.current || anchor.current) return;
    if (sel.kind !== 'node' && sel.kind !== 'edge') return;
    refit.current = false;
    // A layout on its way, as after Back reopens a host, would move the
    // card, so the selection waits for it.
    if (gen.shape !== shape || !focusOn(gen, sel.id)) reveal.current = { id: sel.id };
  }, [selKey]);
  // A selection picked from elsewhere, such as an alert or a panel's peer
  // outside the view, is centred once a layout has it.
  useEffect(() => {
    const r = reveal.current;
    if (!r || !gen || gen.shape !== shape || (!gen.boxes.has(r.id) && !gen.routes.has(r.id))) return;
    reveal.current = undefined;
    refit.current = false;
    focusOn(gen, r.id);
  }, [gen, sel]);

  // Focus tabbed into the map from outside it starts at its entry card,
  // wherever the browser would have started. Focus the code or a script
  // moves is left alone. A card, or a link with its label, that gets focus
  // other than from a press on the map, off screen or under the controls or
  // the minimap, is brought in by the least pan that shows it, or just the
  // label when the whole link can't show; React Flow's own pan misplaces
  // cards inside frames.
  const pressed = useRef(0);
  const onFocusIn = (ev: FocusEvent<HTMLDivElement>) => {
    const el = ev.target as HTMLElement;
    const keyboard = el.matches(':focus-visible');
    const from = ev.relatedTarget as HTMLElement | null;
    const inMap = (x: HTMLElement | null) => !!x && !!wrap.current?.contains(x) && !!x.closest('.react-flow__node, .react-flow__edge');
    const { entry } = cardEls();
    if (!quiet && performance.now() - tabbed < 100 && inMap(el) && !inMap(from) && entry && entry !== el) return entry.focus();
    const id = el.getAttribute('data-id');
    if (id && el.classList.contains('react-flow__node')) {
      lastCard = id;
      setRove(id);
    }
    if (gen && id && !still && (keyboard || performance.now() - pressed.current > 300)) {
      const link = el.classList.contains('react-flow__edge') ? linkBoxes(gen, id) : undefined;
      if (link) showBox(link.whole, link.label);
      else if (el.classList.contains('react-flow__node')) showBox(absolute(gen, id)!);
    }
    setFocusEdge(el.classList.contains('react-flow__edge') && keyboard ? id : null);
  };
  // The map is one tab stop, as a composite widget is: arrow keys move
  // between cards, Home and End go to the first and last in reading order,
  // and Tab, Shift+Tab or Escape (with no panel open) leave it. Enter on a
  // card or link opens its panel as a click does, and opens or closes an
  // organization; space opens or closes a card in place. + and - zoom
  // wherever focus is in the map.
  const onKeyDown = (ev: KeyboardEvent<HTMLDivElement>) => {
    const el = ev.target as HTMLElement;
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return;
    if (ev.key === '+' || ev.key === '=' || ev.key === '-') {
      ev.preventDefault();
      aim.current = undefined;
      return ev.key === '-' ? flow.zoomOut({ duration: 200 }) : flow.zoomIn({ duration: 200 });
    }
    const item = el.closest<HTMLElement>('.react-flow__node, .react-flow__edge');
    if (!item || !wrap.current) return;
    const { els, entry } = cardEls();
    // Tab goes on to an open panel before the zoom controls.
    const leave = (back: boolean) => {
      const panel = back ? undefined : wrap.current!.closest('.map')?.querySelector('.panel');
      const first = panel && [...panel.querySelectorAll<HTMLElement>('a[href], button, input, select, textarea, [tabindex]')].find(
        (s) => s.tabIndex >= 0 && !s.matches(':disabled') && s.getClientRects().length > 0,
      );
      const to = first || away(entry, back);
      if (!to) return;
      ev.preventDefault();
      to.focus();
    };
    if (ev.key === 'Tab') return leave(ev.shiftKey);
    if (ev.key === 'Escape') return void (!sel && leave(false));
    const id = item.getAttribute('data-id')!;
    const node = item.classList.contains('react-flow__node') ? nodes.find((n) => n.id === id) : undefined;
    if (ev.key.startsWith('Arrow') || ev.key === 'Home' || ev.key === 'End') {
      if (!gen) return;
      ev.preventDefault();
      const ids = [...els.keys()];
      const order = readingOrder(gen, direction).filter((x) => els.has(x));
      const to = ev.key === 'Home' ? order[0] : ev.key === 'End' ? order.at(-1) : node ? step(gen, id, ev.key, ids) : undefined;
      return void (to && els.get(to)!.focus());
    }
    if (el !== item || (ev.key !== 'Enter' && ev.key !== ' ')) return;
    ev.preventDefault();
    if (!node) return setSel({ kind: 'edge', id });
    if (synthetic(id)) return void (takesFocus(node) && onToggle(node));
    if (ev.key === ' ' && (canExpand(node) || expand.includes(node.node_id))) return onToggle(node);
    setSel({ kind: 'node', id });
  };

  return (
    <div
      ref={wrap}
      className={`canvas ${settling ? 'settling' : ''} ${big ? 'roomy' : ''}`}
      onKeyDown={onKeyDown}
      onFocus={onFocusIn}
      onPointerDownCapture={() => (pressed.current = performance.now())}
      onBlur={() => setFocusEdge(null)}
    >
      {!gen && <Empty>Laying out the map...</Empty>}
      <ReactFlow
        forceColorMode="dark"
        proOptions={{ hideAttribution: true }}
        nodes={keptNodes}
        edges={keptEdges}
        nodeTypes={nodeTypes}
        edgeTypes={edgeTypes}
        nodesDraggable={false}
        nodesConnectable={false}
        edgesFocusable
        deleteKeyCode={null}
        ariaLabelConfig={labelConfig}
        minZoom={minZoom}
        maxZoom={2}
        autoPanOnNodeFocus={false}
        zoomOnDoubleClick={false}
        onNodeClick={(_, n) =>
          // An organization's card has no panel: a click opens it.
          canExpand(n.data.node) && synthetic(n.id) ? onToggle(n.data.node) : setSel(synthetic(n.id) ? null : { kind: 'node', id: n.id })
        }
        onNodeDoubleClick={(_, n) => {
          // Opens as the toggle button does, so the first click's panel goes
          // away. It never closes: a frame's empty space is easy to hit.
          if (!canExpand(n.data.node)) return;
          onToggle(n.data.node, true);
        }}
        onEdgeClick={(_, e) => setSel({ kind: 'edge', id: e.id })}
        onPaneClick={() => setSel(null)}
        onMoveStart={(ev) => {
          if (ev) [refit.current, aim.current] = [false, undefined];
        }}
      >
        <Background gap={22} size={1.2} color="#2a2c31" />
        {columns && (
          <ViewportPortal>
            {columns.cols.map((c, i) => (
              <Fragment key={c.role}>
                <div className="col-head" style={{ transform: `translate(${c.x0}px, ${columns.top - colHead}px)`, width: c.x1 - c.x0 }}>
                  {roleNames[c.role]}
                </div>
                {i > 0 && (
                  <div
                    className="col-rule"
                    style={{
                      transform: `translate(${(columns.cols[i - 1].x1 + c.x0) / 2}px, ${columns.top - colHead}px)`,
                      height: columns.bottom - columns.top + colHead + 16,
                    }}
                  />
                )}
              </Fragment>
            ))}
          </ViewportPortal>
        )}
        <MiniMap
          position="bottom-left"
          width={minimap.width}
          height={minimap.height}
          pannable
          zoomable
          onClick={(_, p) => {
            refit.current = false;
            aim.current = undefined;
            flow.setCenter(p.x, p.y, { zoom: flow.getZoom(), duration: 320 });
          }}
          onNodeClick={(_, n) => {
            refit.current = false;
            aim.current = undefined;
            const b = gen && absolute(gen, n.id);
            if (b) flow.setCenter(b.x + b.width / 2, b.y + b.height / 2, { zoom: flow.getZoom(), duration: 320 });
          }}
          nodeBorderRadius={4}
          nodeColor={(n) => (n.type === 'frame' ? 'transparent' : '#33363d')}
          nodeStrokeColor={(n) => (n.type === 'frame' ? '#44474f' : 'transparent')}
          nodeStrokeWidth={2}
        />
        <Controls
          showInteractive={false}
          showFitView={false}
          position="bottom-right"
          onZoomIn={() => ([refit.current, aim.current] = [false, undefined])}
          onZoomOut={() => ([refit.current, aim.current] = [false, undefined])}
        >
          <ControlButton onClick={() => gen && fit(gen)} title="Fit view" aria-label="Fit view">
            <Maximize />
          </ControlButton>
        </Controls>
      </ReactFlow>
    </div>
  );
}
