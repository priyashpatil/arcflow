import { useNavigate } from '@tanstack/react-router';
import { ArrowLeftRight, Box, Cloud, Cog, Database, Gauge, Globe, Layers, Network, Router, Server, Share2, Users, X } from 'lucide-react';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import type { Node, SparkPoint } from '../api';

export type Health = 'healthy' | 'degraded' | 'down' | 'stale';

// errorText turns a thrown API error (problem+json body) into one line.
export function errorText(err: unknown): string {
  if (err && typeof err === 'object') {
    const e = err as { status?: number; detail?: string; title?: string; message?: string; errors?: { message?: string }[] };
    if (e.status === 403) return `You do not have access to this. ${e.detail ?? ''}`.trim();
    const more = e.errors?.map((x) => x.message).filter(Boolean).join('; ');
    return [e.detail || e.title || e.message || JSON.stringify(err), more].filter(Boolean).join(': ');
  }
  return String(err || 'Something went wrong');
}

export function ErrorBox({ error }: { error: unknown }) {
  return <div className="error">{errorText(error)}</div>;
}

// Sheet shows a page over the live map; closing it returns to the map as it
// was, since the map's settings live in the root's search.
export function Sheet({ children, narrow }: { children: ReactNode; narrow?: boolean }) {
  const navigate = useNavigate();
  const close = () => navigate({ to: '/', search: (s) => s });
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && !document.querySelector('.drawer') && close();
    addEventListener('keydown', onKey);
    return () => removeEventListener('keydown', onKey);
  });
  return (
    <div className="sheet-backdrop" onClick={close}>
      <aside className={`sheet ${narrow ? 'narrow' : ''}`} onClick={(e) => e.stopPropagation()}>
        <button className="close" onClick={close} title="Back to the map">
          <X size={18} />
        </button>
        {children}
      </aside>
    </div>
  );
}

// Menu is a button with a dropdown that closes on an outside click or
// Escape; that Escape does nothing else, such as closing a panel.
export function Menu(props: {
  title: string;
  button: ReactNode;
  buttonClass: string;
  menuClass?: string;
  children: (close: () => void) => ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const down = (e: PointerEvent) => !ref.current?.contains(e.target as Element) && setOpen(false);
    const key = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.stopPropagation();
      setOpen(false);
    };
    addEventListener('pointerdown', down);
    addEventListener('keydown', key, true);
    return () => {
      removeEventListener('pointerdown', down);
      removeEventListener('keydown', key, true);
    };
  }, [open]);
  return (
    <div className="menu-anchor" ref={ref}>
      <button className={props.buttonClass} title={props.title} aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        {props.button}
      </button>
      {open && <div className={`menu ${props.menuClass ?? ''}`}>{props.children(() => setOpen(false))}</div>}
    </div>
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty">{children}</div>;
}

export function Status({ value }: { value: string }) {
  return (
    <span className={`status ${value}`}>
      <i />
      {value}
    </span>
  );
}

const typeIcons = {
  network: Network,
  group: Layers,
  host: Server,
  workload: Box,
  device: Router,
  external: Cloud,
  stub: Share2,
} as const;

// A workload's category picks a more fitting shape than the plain box.
const categoryIcons = { database: Database, proxy: ArrowLeftRight, exporter: Gauge, system: Cog } as const;

export function TypeIcon({ type, category, size = 18 }: { type: string; category?: Node['category']; size?: number }) {
  const Icon =
    (category && categoryIcons[category]) ??
    (typeIcons as Record<string, typeof Box>)[type] ??
    (type === 'database' ? Database : Globe);
  return <Icon size={size} strokeWidth={1.75} />;
}

// typeName is a node's type as the map names it: clients are externals.
export const typeName = (n: Pick<Node, 'type' | 'attributes'>) => (n.attributes?.clients ? 'clients' : n.type);

// NodeIcon shows the node's icon URL through <img> only, falling back to a
// generic shape by category or type when it is missing or fails to load. A
// named outside service without one gets a tile with its organization's
// first letter, in a colour from the name; the cloud is for the Internet.
export function NodeIcon({
  node,
  size = 20,
}: {
  node: Pick<Node, 'icon_url' | 'type' | 'category' | 'attributes'>;
  size?: number;
}) {
  const [failed, setFailed] = useState<string | null>(null);
  const url = node.icon_url;
  const org = node.type === 'external' ? (node.attributes?.org ?? '') : '';
  if (!url || failed === url) {
    if (node.attributes?.clients) return <Users size={size} strokeWidth={1.75} />;
    if (!org || org === 'Internet') return <TypeIcon type={node.type} category={node.category} size={size} />;
    let h = 0;
    for (const c of org) h = (h * 31 + c.charCodeAt(0)) % 360;
    return (
      <span
        className="monogram"
        aria-hidden
        style={{ width: size, height: size, fontSize: size * 0.6, background: `hsl(${h} 42% 30%)`, color: `hsl(${h} 80% 88%)` }}
      >
        {org.replace(/^www\./, '').charAt(0).toUpperCase()}
      </span>
    );
  }
  return (
    <img
      src={url}
      width={size}
      height={size}
      alt=""
      referrerPolicy="no-referrer"
      draggable={false}
      onError={() => setFailed(url)}
    />
  );
}

export function fmtRate(bps: number | null | undefined): string {
  const v = bps ?? 0;
  if (v <= 0) return '0 B/s';
  if (v < 1) return '<1 B/s';
  const units = ['B/s', 'kB/s', 'MB/s', 'GB/s'];
  const i = Math.min(units.length - 1, Math.floor(Math.log10(v) / 3));
  const n = v / 1000 ** i;
  return `${n >= 100 ? n.toFixed(0) : n.toFixed(1).replace(/\.0$/, '')} ${units[i]}`;
}

// severityClass colours an alert severity label as a status: critical as
// down, warning as degraded, others plain.
export const severityClass = (s?: string) => (s === 'critical' || s === 'error' ? 'down' : s === 'warning' ? 'degraded' : '');

export const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;

// midTrim keeps a long name's start and end, which tell similar names apart.
export function midTrim(s: string, max: number) {
  if (s.length <= max) return s;
  const head = Math.ceil((max - 1) / 2);
  return `${s.slice(0, head)}…${s.slice(s.length - (max - 1 - head))}`;
}

// shortName shortens a long name for a list: a long hex hash in it, such as
// a deploy's commit, keeps its first 7 characters, and then the name keeps
// its start and end within max.
export const shortName = (s: string, max = 44) => midTrim(s.replace(/([0-9a-f]{7})[0-9a-f]{9,}/gi, '$1…'), max);

// fmtSince says how long ago s was, such as "2 h 5 min".
export function fmtSince(s: string, now = Date.now()): string {
  const min = Math.max(0, Math.floor((now - new Date(s).getTime()) / 60_000));
  if (min < 1) return 'less than a minute';
  if (min < 60) return `${min} min`;
  const h = Math.floor(min / 60);
  if (h < 24) return `${h} h${min % 60 ? ` ${min % 60} min` : ''}`;
  return `${Math.floor(h / 24)} d${h % 24 ? ` ${h % 24} h` : ''}`;
}

// Times show in the zone picked in Settings, else the server's
// ARCFLOW_TIMEZONE, else the browser's own; zone undefined is the browser's.
let serverZone: string | undefined;
let zone: string | undefined;

const known = (z?: string | null) => {
  if (!z) return undefined;
  try {
    new Intl.DateTimeFormat(undefined, { timeZone: z });
    return z;
  } catch {
    return undefined;
  }
};

// setTimeZones sets the server's zone and this browser's pick: '' for the
// server's, 'browser' for the browser's own, or an IANA name.
export function setTimeZones(server: string | null | undefined, picked: string) {
  serverZone = known(server);
  zone = picked === 'browser' ? undefined : (known(picked) ?? serverZone);
}

export const browserZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone;
export const serverTimeZone = () => serverZone;

export function fmtTime(s: string | null | undefined): string {
  if (!s) return '-';
  return new Date(s).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short', timeZone: zone });
}

// fmtClock is a time of day shown on its own, with its zone's short name,
// such as "7:55 PM GMT+5:30"; seconds and date add those, day the date
// without the year, and bare leaves out the zone.
export function fmtClock(s: string, opts: { seconds?: boolean; date?: boolean; day?: boolean; bare?: boolean } = {}): string {
  return new Date(s).toLocaleString(undefined, {
    ...(opts.date ? { year: 'numeric', month: 'short', day: 'numeric' } : opts.day ? { month: 'short', day: 'numeric' } : {}),
    hour: 'numeric',
    minute: '2-digit',
    ...(opts.seconds ? { second: '2-digit' } : {}),
    ...(opts.bare ? {} : { timeZoneName: 'short' }),
    timeZone: zone,
  });
}

// Sparkline charts whole steps; now, the live rate, extends the line to the
// present so its end matches the figure shown beside it. mark draws a line
// at a time, such as a replayed frame's, with the value there.
export function Sparkline({ points, now, mark }: { points?: SparkPoint[] | null; now?: number; mark?: string }) {
  const pts = [...(points ?? [])];
  if (pts.length && now != null) pts.push({ t: new Date().toISOString(), v: now });
  if (pts.length < 2) return <Empty>No traffic history</Empty>;
  const max = Math.max(...pts.map((p) => p.v), 1);
  const w = 300;
  const h = 56;
  const d = pts.map((p, i) => `${(i / (pts.length - 1)) * w},${h - (p.v / max) * (h - 4) - 2}`).join(' L');
  const [t0, t1] = [Date.parse(pts[0].t), Date.parse(pts[pts.length - 1].t)];
  const m = mark ? Date.parse(mark) : NaN;
  const mx = m >= t0 && m <= t1 && t1 > t0 ? ((m - t0) / (t1 - t0)) * w : undefined;
  const at = mx != null ? pts.findLast((p) => Date.parse(p.t) <= m) : undefined;
  const shown = at ?? pts[pts.length - 1];
  return (
    <div className="spark">
      <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none">
        <path d={`M0,${h} L${d} L${w},${h} Z`} className="area" />
        <path d={`M${d}`} className="line" />
        {mx != null && <line x1={mx} x2={mx} y1={0} y2={h} className="mark" />}
      </svg>
      <div className="spark-legend">
        <span>peak {fmtRate(max)}</span>
        <span>
          {mark && at ? fmtClock(mark, { seconds: true }) : fmtClock(shown.t)} {fmtRate(shown.v)}
        </span>
      </div>
    </div>
  );
}

// Pager walks keyset pages: it keeps the cursors seen so far for "Previous".
export function usePager() {
  const [stack, setStack] = useState<(string | undefined)[]>([undefined]);
  return {
    cursor: stack[stack.length - 1],
    page: stack.length,
    next: (c: string) => setStack((s) => [...s, c]),
    prev: () => setStack((s) => (s.length > 1 ? s.slice(0, -1) : s)),
    reset: () => setStack([undefined]),
  };
}

export function Pager({ pager, nextCursor }: { pager: ReturnType<typeof usePager>; nextCursor?: string | null }) {
  return (
    <div className="pager">
      <button className="btn" disabled={pager.page === 1} onClick={pager.prev}>
        Previous
      </button>
      <span>Page {pager.page}</span>
      <button className="btn" disabled={!nextCursor} onClick={() => nextCursor && pager.next(nextCursor)}>
        Next
      </button>
    </div>
  );
}
