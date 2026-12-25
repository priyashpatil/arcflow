import { skipToken, useQuery, useQueryClient } from '@tanstack/react-query';
import { createEventSource } from 'eventsource-client';
import { useEffect, useRef, useState } from 'react';
import { useAuth } from 'react-oidc-context';
import { getTopologyQueryKey } from './api/@tanstack/react-query.gen';
import type { Patch, Topology } from './api';
import { signinAgain } from './auth';
import type { Lens } from './prefs';

// expand is sorted, so the same set is the same cache entry.
export type TopologyQuery = { lens: Lens; parent?: string; depth: number; expand?: string[] };

// The server sends a heartbeat every 15 s; this much silence means the
// stream stalled.
const silenceMs = 40_000;
const lost = { title: 'Connection lost; reconnecting' };

function upsert<T extends { id: string }>(list: T[] | null, changes: { upsert: T[] | null; remove: string[] | null }) {
  const gone = new Set(changes.remove ?? []);
  const next = new Map((list ?? []).filter((x) => !gone.has(x.id)).map((x) => [x.id, x]));
  for (const x of changes.upsert ?? []) next.set(x.id, x);
  return [...next.values()];
}

// useLiveTopology keeps the /topology cache entry for a view current from
// the SSE stream: a snapshot replaces it, a patch is merged into it. error
// is set while the view is not live.
export function useLiveTopology(q: TopologyQuery, enabled: boolean) {
  const qc = useQueryClient();
  const token = useAuth().user?.access_token;
  // An error belongs to the view it happened in, so a new view starts clean.
  const [failure, setFailure] = useState<{ view: string; error: unknown }>();
  const [epoch, setEpoch] = useState(0);
  const key = getTopologyQueryKey({ query: q });
  const keyText = JSON.stringify(key);
  const opened = useRef('');

  useEffect(() => {
    if (!enabled || !token) return;
    // A new view's first snapshot is from the poll the open panel already
    // shows, so only later snapshots, after a reconnect, refetch it.
    let fresh = opened.current !== keyText;
    opened.current = keyText;
    const setError = (e: unknown) =>
      setFailure((cur) => {
        const error = typeof e === 'function' ? e(cur?.view === keyText ? cur.error : undefined) : e;
        return error === undefined ? undefined : { view: keyText, error };
      });
    const params = new URLSearchParams({ lens: q.lens, depth: String(q.depth) });
    if (q.parent) params.set('parent', q.parent);
    if (q.expand?.length) params.set('expand', q.expand.join(','));
    // An open node or link panel refetches when the map changes, so its
    // traffic is from the same poll as the map. Events that arrive together
    // make one refetch, and a refetch already running is kept, not replaced.
    // A panel fetched in the last 2 s is current already, and one replaying
    // a window that ends at a set time never changes.
    let refresh: ReturnType<typeof setTimeout> | undefined;
    const refreshDetails = () => {
      clearTimeout(refresh);
      refresh = setTimeout(() =>
        qc.invalidateQueries(
          {
            predicate: (query) => {
              const k = query.queryKey[0] as { _id?: string; query?: { to?: string } };
              return ['getNode', 'getEdge'].includes(k._id ?? '') && !k.query?.to && Date.now() - query.state.dataUpdatedAt > 2000;
            },
          },
          { cancelRefetch: false },
        ),
      200);
    };
    let watchdog: ReturnType<typeof setTimeout> | undefined;
    const alive = () => {
      clearTimeout(watchdog);
      watchdog = setTimeout(() => {
        setError(lost);
        es.close();
        setEpoch((n) => n + 1);
      }, silenceMs);
    };
    const es = createEventSource({
      url: `/api/v1alpha1/topology/events?${params}`,
      headers: { Authorization: `Bearer ${token}` },
      fetch: async (url, init) => {
        const res = await fetch(url, init);
        if (!res.ok) {
          setError(await res.clone().json().catch(() => ({ status: res.status, title: res.statusText })));
          if (res.status < 500) {
            // Retrying cannot fix a client error.
            clearTimeout(watchdog);
            es.close();
          }
          if (res.status === 401) signinAgain();
        }
        return res;
      },
      onDisconnect: () => setError((e: unknown) => e ?? lost),
      onScheduleReconnect: () => setError((e: unknown) => e ?? lost),
      onMessage: ({ event, data }) => {
        alive();
        if (event === 'snapshot') {
          qc.setQueryData<Topology>(key, JSON.parse(data));
          setError(undefined);
          if (!fresh) refreshDetails();
          fresh = false;
        } else if (event === 'patch') {
          const p: Patch = JSON.parse(data);
          const cur = qc.getQueryData<Topology>(key);
          if (!cur || cur.revision !== p.previous_revision) {
            // Missed a patch: reconnect for a fresh snapshot.
            es.close();
            setEpoch((n) => n + 1);
            return;
          }
          qc.setQueryData<Topology>(key, {
            ...cur,
            revision: p.revision,
            nodes: upsert(cur.nodes, p.nodes),
            edges: upsert(cur.edges, p.edges),
          });
          if (p.nodes.upsert?.length || p.nodes.remove?.length) qc.invalidateQueries({ queryKey: [{ _id: 'listNodes' }] });
          refreshDetails();
        }
      },
    });
    alive();
    return () => {
      clearTimeout(watchdog);
      clearTimeout(refresh);
      es.close();
    };
  }, [keyText, enabled, token, epoch]); // keyText stands for q and key

  const query = useQuery({ queryKey: key, queryFn: skipToken, staleTime: Infinity });
  return { data: query.data as Topology | undefined, error: failure?.view === keyText ? failure.error : undefined };
}
