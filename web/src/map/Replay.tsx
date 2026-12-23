import { useQuery } from '@tanstack/react-query';
import { Pause, Play, Radio } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import type { Topology } from '../api';
import { getTopologyFramesOptions } from '../api/@tanstack/react-query.gen';
import { errorText } from '../components/ui';
import type { TopologyQuery } from '../live';

export type ReplayWindow = { minutes: number; from: string; to: string };

export const replayWindow = (minutes: number): ReplayWindow => {
  const to = new Date(Math.floor(Date.now() / 60_000) * 60_000);
  return { minutes, from: new Date(to.getTime() - minutes * 60_000).toISOString(), to: to.toISOString() };
};

// useReplay loads past frames once and returns the map at the chosen frame:
// the window's structure with that frame's statuses and rates by view ID.
export function useReplay(q: TopologyQuery, win: ReplayWindow | null) {
  const frames = useQuery({
    ...getTopologyFramesOptions({ query: { ...q, from: win?.from ?? '', to: win?.to ?? '' } }),
    enabled: !!win,
  });
  const list = frames.data?.frames ?? [];
  const [index, setIndex] = useState(0);
  const [playing, setPlaying] = useState(false);
  useEffect(() => setIndex(Math.max(0, list.length - 1)), [list.length]);
  useEffect(() => {
    if (!playing) return;
    const t = setInterval(() => setIndex((i) => Math.min(i + 1, list.length - 1)), 400);
    return () => clearInterval(t);
  }, [playing, list.length]);
  useEffect(() => {
    if (playing && index >= list.length - 1) setPlaying(false);
  }, [playing, index, list.length]);

  const topology = useMemo((): Topology | undefined => {
    const base = frames.data?.topology;
    const f = list[index];
    if (!win || !base || !f) return undefined;
    const ns = new Map((f.nodes ?? []).map((n) => [n.id, n.status]));
    const es = new Map((f.edges ?? []).map((e) => [e.id, e]));
    return {
      ...base,
      alerts: f.alerts,
      nodes: (base.nodes ?? []).map((n) => ({ ...n, status: ns.get(n.id) ?? 'stale' })),
      edges: (base.edges ?? []).map((e) => {
        const fe = es.get(e.id);
        return fe ? { ...e, rate_bps: fe.rate_bps, connections: fe.connections, status: fe.status } : { ...e, rate_bps: 0, status: 'stale' };
      }),
    };
  }, [frames.data, list, index, win]);

  return { frames, list, index, setIndex, playing, setPlaying, topology };
}

export function ReplayBar({
  rp,
  win,
  setWin,
}: {
  rp: ReturnType<typeof useReplay>;
  win: ReplayWindow;
  setWin: (w: ReplayWindow | null) => void;
}) {
  const at = rp.list[rp.index]?.at;
  return (
    <div className="replay">
      <button
        className="btn icon-btn"
        title={rp.playing ? 'Pause' : 'Play'}
        disabled={rp.list.length < 2}
        onClick={() => {
          if (!rp.playing && rp.index >= rp.list.length - 1) rp.setIndex(0);
          rp.setPlaying(!rp.playing);
        }}
      >
        {rp.playing ? <Pause size={15} /> : <Play size={15} />}
      </button>
      <select value={win.minutes} onChange={(e) => setWin(replayWindow(Number(e.target.value)))}>
        <option value={15}>15 min</option>
        <option value={60}>1 hour</option>
        <option value={360}>6 hours</option>
      </select>
      <input
        type="range"
        min={0}
        max={Math.max(0, rp.list.length - 1)}
        value={rp.index}
        onChange={(e) => rp.setIndex(Number(e.target.value))}
        aria-label="Replay time"
      />
      <span className="when">
        {rp.frames.isPending
          ? 'Loading...'
          : rp.frames.error
            ? errorText(rp.frames.error)
            : at
              ? new Date(at).toLocaleTimeString()
              : 'No frames'}
      </span>
      <button className="btn primary icon-btn" onClick={() => setWin(null)}>
        <Radio size={15} /> Live
      </button>
    </div>
  );
}
