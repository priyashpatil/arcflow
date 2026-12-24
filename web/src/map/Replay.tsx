import { useQuery } from '@tanstack/react-query';
import { Pause, Play, Radio } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import type { Topology } from '../api';
import { getTopologyFramesOptions } from '../api/@tanstack/react-query.gen';
import { errorText, fmtClock } from '../components/ui';
import type { TopologyQuery } from '../live';

export type ReplayWindow = { minutes: number; from: string; to: string };

// iso writes a time to the second, as frame times are.
export const iso = (d: Date) => d.toISOString().replace(/\.\d{3}Z$/, 'Z');

// replayWindow is the window of minutes ending at to, by default the
// current minute.
export const replayWindow = (minutes: number, to?: string): ReplayWindow => {
  const end = to ? new Date(to) : new Date(Math.floor(Date.now() / 60_000) * 60_000);
  return { minutes, from: iso(new Date(end.getTime() - minutes * 60_000)), to: iso(end) };
};

// useReplay loads past frames once and returns the map at the chosen frame:
// the window's structure with that frame's statuses and rates by view ID.
// at, the chosen frame's time, lives in the URL; while playing, the frame
// stays local and is written back on pause.
export function useReplay(q: TopologyQuery, win: ReplayWindow | null, at: string | undefined, setAt: (at?: string) => void) {
  const frames = useQuery({
    ...getTopologyFramesOptions({ query: { ...q, from: win?.from ?? '', to: win?.to ?? '' } }),
    enabled: !!win,
  });
  const list = frames.data?.frames ?? [];
  const found = at ? list.findIndex((f) => f.at === at) : -1;
  const [play, setPlay] = useState<number | null>(null);
  const index = play ?? (found >= 0 ? found : Math.max(0, list.length - 1));
  const playing = play != null;
  const setIndex = (i: number) => (playing ? setPlay(i) : setAt(list[i]?.at));
  const setPlaying = (on: boolean) => {
    if (on) setPlay(index >= list.length - 1 ? 0 : index);
    else {
      setAt(list[index]?.at);
      setPlay(null);
    }
  };
  useEffect(() => {
    if (play == null) return;
    if (play >= list.length - 1) {
      setAt(list[list.length - 1]?.at);
      setPlay(null);
      return;
    }
    const t = setTimeout(() => setPlay(play + 1), 400);
    return () => clearTimeout(t);
  }, [play, list.length]);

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
  setWin: (minutes: number | null) => void;
}) {
  const at = rp.list[rp.index]?.at;
  return (
    <div className="replay">
      <button
        className="btn icon-btn"
        title={rp.playing ? 'Pause' : 'Play'}
        disabled={rp.list.length < 2}
        onClick={() => rp.setPlaying(!rp.playing)}
      >
        {rp.playing ? <Pause size={15} /> : <Play size={15} />}
      </button>
      <select
        name="replay-range"
        value={win.minutes}
        onChange={(e) => setWin(Number(e.target.value))}
        aria-label="Replay range"
        title="Replay range"
      >
        <option value={15}>15 min</option>
        <option value={60}>1 hour</option>
        <option value={360}>6 hours</option>
      </select>
      <input
        type="range"
        name="replay-time"
        min={0}
        max={Math.max(0, rp.list.length - 1)}
        value={rp.index}
        onChange={(e) => rp.setIndex(Number(e.target.value))}
        aria-label="Replay time"
        aria-valuetext={at ? fmtClock(at, { seconds: true, date: true }) : 'No frames'}
      />
      <span className="when">
        {rp.frames.isPending
          ? 'Loading...'
          : rp.frames.error
            ? errorText(rp.frames.error)
            : at
              ? fmtClock(at, { seconds: true })
              : 'No frames'}
      </span>
      <button className="btn primary icon-btn" onClick={() => setWin(null)}>
        <Radio size={15} /> Live
      </button>
    </div>
  );
}
