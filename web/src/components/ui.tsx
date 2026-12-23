import { Box, Cloud, Database, Globe, Layers, Network, Router, Server, Share2 } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import type { SparkPoint } from '../api';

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

export function TypeIcon({ type, size = 18 }: { type: string; size?: number }) {
  const Icon = (typeIcons as Record<string, typeof Box>)[type] ?? (type === 'database' ? Database : Globe);
  return <Icon size={size} strokeWidth={1.75} />;
}

// NodeIcon shows the node's icon URL through <img> only, falling back to a
// generic shape by type when it is missing or fails to load.
export function NodeIcon({ url, type, size = 20 }: { url?: string | null; type: string; size?: number }) {
  const [failed, setFailed] = useState<string | null>(null);
  if (!url || failed === url) return <TypeIcon type={type} size={size} />;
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
  if (v < 1) return '0 B/s';
  const units = ['B/s', 'kB/s', 'MB/s', 'GB/s'];
  const i = Math.min(units.length - 1, Math.floor(Math.log10(v) / 3));
  const n = v / 1000 ** i;
  return `${n >= 100 ? n.toFixed(0) : n.toFixed(1).replace(/\.0$/, '')} ${units[i]}`;
}

export function fmtTime(s: string | null | undefined): string {
  if (!s) return '-';
  return new Date(s).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}

export function Sparkline({ points }: { points?: SparkPoint[] | null }) {
  const pts = points ?? [];
  if (pts.length < 2) return <Empty>No traffic history</Empty>;
  const max = Math.max(...pts.map((p) => p.v), 1);
  const w = 300;
  const h = 56;
  const d = pts.map((p, i) => `${(i / (pts.length - 1)) * w},${h - (p.v / max) * (h - 4) - 2}`).join(' L');
  return (
    <div className="spark">
      <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none">
        <path d={`M0,${h} L${d} L${w},${h} Z`} className="area" />
        <path d={`M${d}`} className="line" />
      </svg>
      <div className="spark-legend">
        <span>peak {fmtRate(max)}</span>
        <span>now {fmtRate(pts[pts.length - 1].v)}</span>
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
