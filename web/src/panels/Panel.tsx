import { useForm } from '@tanstack/react-form';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import { ArrowDownLeft, ArrowRight, ArrowUpRight, ChevronRight, X } from 'lucide-react';
import { useEffect, useState, type ReactNode } from 'react';
import type { Alert, Edge, EdgeLink, EdgeOverrides, MapAlert, Node, NodeDetail, NodeOverrides } from '../api';
import {
  getAlertOptions,
  getEdgeOptions,
  getEdgeQueryKey,
  getNodeOptions,
  getNodeQueryKey,
  listAlertsOptions,
  patchEdgeOverridesMutation,
  patchNodeOverridesMutation,
} from '../api/@tanstack/react-query.gen';
import {
  Empty,
  ErrorBox,
  errorText,
  fmtClock,
  fmtRate,
  fmtSince,
  fmtTime,
  NodeIcon,
  plural,
  severityClass,
  shortName,
  Sparkline,
  Status,
  typeName,
} from '../components/ui';
import type { Selection } from '../map/Canvas';
import type { ReplayWindow } from '../map/Replay';
import { isUnix, zoneName } from '../map/layout';
import { inside } from '../map/nodes';
import type { Lens } from '../prefs';

type Props = {
  node?: Node;
  edge?: Edge;
  alert?: Alert;
  // alerts: the view's firing alerts, listed when no node, link, or alert is.
  alerts?: MapAlert[];
  onPickAlert?: (a: MapAlert) => void;
  nodes: Node[];
  edges: Edge[];
  // onSelect selects a node or link on the map and opens its panel;
  // onOpen goes to a stored node the view doesn't show.
  onSelect: (s: Selection) => void;
  onOpen: (nodeId: string) => void;
  canEdit: boolean;
  live: boolean; // false while replaying
  // replay: the replayed window, and the frame shown.
  replay?: ReplayWindow & { at?: string };
  lens: Lens;
  onClose: () => void;
};

// spark picks a detail chart: the last hour, or while replaying the hour or
// window to the replay's end, with the frame shown marked and named in the
// heading, so the heading follows the slider.
function spark(replay: Props['replay']): { title: ReactNode; query: { range?: string; to?: string }; mark?: string } {
  if (!replay) return { title: 'Traffic, last hour', query: {} };
  const minutes = Math.max(60, replay.minutes);
  const span = `${minutes > 60 ? `${minutes / 60} hours` : 'hour'} to ${fmtClock(replay.to)}`;
  return {
    title: replay.at ? (
      <>
        Traffic at {fmtClock(replay.at, { seconds: true })} <small>in the {span}</small>
      </>
    ) : (
      `Traffic, ${span}`
    ),
    query: { range: `${minutes}m`, to: replay.to },
    mark: replay.at,
  };
}

export function DetailPanel(p: Props) {
  // Escape closes the panel, unless it is closing a menu or sheet first, or
  // the reader is typing in a field.
  const { onClose } = p;
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const typing = (e.target as Element).closest?.('input, textarea, select');
      if (e.key === 'Escape' && !typing && !document.querySelector('.menu, .sheet')) onClose();
    };
    addEventListener('keydown', onKey);
    return () => removeEventListener('keydown', onKey);
  }, [onClose]);
  return (
    <aside className="panel">
      <button className="close" onClick={p.onClose} title="Close">
        <X size={18} />
      </button>
      {p.node ? (
        <NodePanel {...p} node={p.node} />
      ) : p.edge ? (
        <EdgePanel {...p} edge={p.edge} />
      ) : p.alert ? (
        <AlertPanel alert={p.alert} />
      ) : p.alerts ? (
        <AlertsPanel alerts={p.alerts} onPick={p.onPickAlert!} />
      ) : null}
    </aside>
  );
}

const isHttp = (u: string) => /^https?:\/\//i.test(u);

// AlertPanel shows a firing alert from the live state at once, and its
// annotations once the alerts API answers.
function AlertPanel({ alert }: { alert: Alert }) {
  const detail = useQuery(getAlertOptions({ path: { id: alert.id } }));
  const d = detail.data;
  const notes = d?.annotations ?? {};
  const known = ['summary', 'description', 'runbook_url'];
  return (
    <>
      <header className="panel-head">
        <div>
          <h2>{alert.name}</h2>
          <div className="sub">
            alert <span className={`pill ${severityClass(alert.severity)}`}>{alert.severity}</span>
          </div>
        </div>
      </header>
      {notes.summary && <p className="alert-summary">{notes.summary}</p>}
      {notes.description && <p className="alert-text">{notes.description}</p>}
      <Rows
        rows={[
          ['Severity', alert.severity],
          [
            'Active since',
            alert.active_since ? <span title={fmtSince(alert.active_since)}>{fmtTime(alert.active_since)}</span> : '-',
          ],
          ['Datasource', alert.datasource],
          ...(alert.network ? [['Network', alert.network] as [string, ReactNode]] : []),
          ...(notes.runbook_url && isHttp(notes.runbook_url)
            ? [
                [
                  'Runbook',
                  <a href={notes.runbook_url} target="_blank" rel="noopener noreferrer">
                    {notes.runbook_url}
                  </a>,
                ] as [string, ReactNode],
              ]
            : []),
          ...Object.entries(notes)
            .filter(([k]) => !known.includes(k))
            .map(([k, v]): [string, ReactNode] => [k, v]),
        ]}
      />
      {detail.isPending ? (
        <p className="muted">Loading annotations...</p>
      ) : detail.error ? (
        <p className="muted">
          {(detail.error as { status?: number }).status === 404 ? 'This alert is no longer firing.' : errorText(detail.error)}
        </p>
      ) : d?.annotations_error ? (
        <p className="muted">No annotations: {d.annotations_error}.</p>
      ) : null}
      <Section title="Labels">
        <Rows rows={Object.entries(alert.labels).map(([k, v]): [string, ReactNode] => [k, <code>{v}</code>])} />
      </Section>
    </>
  );
}

// AlertsPanel lists the view's firing alerts, most severe first, with their
// summaries once the alerts API answers; it asks again when an alert it has
// no answer for starts firing.
function AlertsPanel({ alerts, onPick }: { alerts: MapAlert[]; onPick: (a: MapAlert) => void }) {
  const list = useQuery(listAlertsOptions());
  const notes = new Map((list.data?.items ?? []).map((d) => [d.id, d.annotations]));
  const unknown = alerts.filter((a) => !notes.has(a.id)).map((a) => a.id).join(',');
  const { refetch, isFetching } = list;
  useEffect(() => {
    if (unknown && !isFetching) refetch();
  }, [unknown]);
  return (
    <>
      <header className="panel-head">
        <div>
          <h2>Firing alerts</h2>
          <div className="sub">{plural(alerts.length, 'alert')} in this view</div>
        </div>
      </header>
      {alerts.length === 0 && <Empty>No firing alerts in this view.</Empty>}
      <ul className="list alert-list">
        {alerts.map((a) => {
          const n = notes.get(a.id);
          return (
            <li key={a.id}>
              <button className="alert-row" onClick={() => onPick(a)}>
                <span className={`pill ${severityClass(a.severity)}`}>{a.severity}</span>
                <span className="text">
                  <b>{a.name}</b>
                  {(n?.summary || n?.description) && <span className="summary">{n.summary || n.description}</span>}
                  <small>
                    {a.node_name ?? 'Not on a node'}
                    {a.active_since && <span title={fmtTime(a.active_since)}> · for {fmtSince(a.active_since)}</span>}
                  </small>
                </span>
                <ChevronRight size={15} />
              </button>
            </li>
          );
        })}
      </ul>
    </>
  );
}

function Section({ title, children }: { title: ReactNode; children: ReactNode }) {
  return (
    <section>
      <h3>{title}</h3>
      {children}
    </section>
  );
}

function Rows({ rows }: { rows: [string, ReactNode][] }) {
  return (
    <dl className="rows">
      {rows.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function NodePanel({ node, nodes, edges, canEdit, lens, onSelect, onOpen, replay }: Props & { node: Node }) {
  const chart = spark(replay);
  // An architecture card that stands for several stored nodes, as a group
  // with its services or one service on several hosts, lists all of them.
  const others = lens === 'architecture' ? (node.members ?? []).filter((m) => m !== node.node_id).slice(0, 100) : [];
  const detail = useQuery({
    ...getNodeOptions({ path: { id: node.node_id }, query: { lens, ...chart.query, ...(others.length && { with: others }) } }),
    // Fresh on each opening, unless just fetched, as by going to a peer.
    refetchOnMount: (q) => (Date.now() - q.state.dataUpdatedAt > 2000 ? 'always' : false),
  });
  const d = detail.data;
  const [alert, setAlert] = useState<Alert>();
  if (alert) {
    return (
      <>
        <button className="link back" onClick={() => setAlert(undefined)}>
          Back to {node.name}
        </button>
        <AlertPanel alert={alert} />
      </>
    );
  }
  return (
    <>
      <header className="panel-head">
        <span className="icon">
          <NodeIcon node={node} size={28} />
        </span>
        <div>
          <h2>{node.name}</h2>
          <div className="sub">
            {typeName(node)} <Status value={node.status} />
            {node.status === 'stale' && d && <span className="muted"> · last seen {fmtTime(d.last_seen_at)}</span>}
            {node.attributes?.last_run && <span className="muted"> · scheduled, last run {fmtTime(node.attributes.last_run)}</span>}
          </div>
        </div>
      </header>
      {node.attributes?.match === 'likely' && (
        <p className="muted">
          A guess: this network holds only {node.attributes.provider}'s published IP ranges, but no range holds all of it.
        </p>
      )}
      {node.attributes?.match === 'dns' && (
        <p className="muted">
          Named from the DNS lookups of the hosts that reach it
          {node.attributes.proxied_by
            ? `; behind ${node.attributes.proxied_by}'s proxy, which hides where it is hosted`
            : node.attributes.served_by
              ? `; served by ${node.attributes.served_by}`
              : node.attributes.hosted_on
                ? `; hosted on ${node.attributes.hosted_on}`
                : ''}
          .
        </p>
      )}
      {node.child_count > 0 && node.type !== 'stub' && (
        <Link
          to="/"
          search={(s) => ({ ...s, parent: node.node_id, expand: undefined, orgs: undefined, select: undefined })}
          className="btn primary wide"
        >
          Open {node.name} ({inside(node, lens)}) <ChevronRight size={15} />
        </Link>
      )}
      {detail.error ? <ErrorBox error={detail.error} /> : !d ? <Empty>Loading...</Empty> : null}
      {d && (
        <>
          {d.type === 'host' && (d.attributes?.zone || (d.endpoints?.length ?? 0) > 0) && (
            <Section title="Network">
              <Rows
                rows={[
                  ...(d.attributes?.zone ? [['Zone', zoneName(d.attributes.zone)] as [string, ReactNode]] : []),
                  ...(d.endpoints?.length
                    ? [
                        [
                          'Addresses',
                          <ul className="list">
                            {d.endpoints.map((e) => (
                              <li key={e}>
                                <code>{e.slice(e.indexOf('/') + 1)}</code>
                              </li>
                            ))}
                          </ul>,
                        ] as [string, ReactNode],
                      ]
                    : []),
                ]}
              />
            </Section>
          )}
          <Section title={chart.title}>
            <Sparkline points={d.sparkline.rate_bps} mark={chart.mark} />
          </Section>
          {canEdit && <NodeOverridesForm key={d.id + JSON.stringify(d.overrides)} detail={d} lens={lens} />}
          {(d.alerts?.length ?? 0) > 0 && (
            <Section title="Firing alerts">
              <ul className="list">
                {d.alerts!.map((a) => (
                  <li key={a.id} className="alert">
                    <button className="link" onClick={() => setAlert(a)}>
                      <b>{a.name}</b>
                    </button>{' '}
                    <span className={`pill ${severityClass(a.severity)}`}>{a.severity}</span>
                  </li>
                ))}
              </ul>
            </Section>
          )}
          {(d.hosts?.length ?? 0) > 0 && (
            <Section title="Runs on">
              <ul className="list">{d.hosts!.map((h) => <li key={h.node_id}>{h.name}</li>)}</ul>
            </Section>
          )}
          {(d.workloads?.length ?? 0) > 0 && (
            <Section title={d.type === 'host' ? 'Workloads' : 'Services'}>
              <ul className="list">{d.workloads!.map((w) => <li key={w.node_id}>{d.type === 'host' ? w.name : refName(w)}</li>)}</ul>
            </Section>
          )}
          {(d.edges?.length ?? 0) > 0 && (
            <Section title="Links">
              <LinkGroups
                own={new Set([node.node_id, ...others, ...(d.workloads ?? []).map((w) => w.node_id)])}
                links={d.edges!}
                nodes={nodes}
                edges={edges}
                onSelect={onSelect}
                onOpen={onOpen}
              />
            </Section>
          )}
          {!!d.attributes?.names && (
            <Section title="Reached as">
              <ul className="list">
                {String(d.attributes.names)
                  .split(', ')
                  .map((n) => (
                    <li key={n}>
                      <code>{n}</code>
                    </li>
                  ))}
              </ul>
            </Section>
          )}
          {d.key.endsWith('/public') && (d.endpoints?.length ?? 0) > 0 && (
            <Section title="Addresses without a name">
              <ul className="list">
                {d.endpoints!.map((e) => (
                  <li key={e}>
                    <code>{e.slice(e.indexOf('/') + 1)}</code>
                  </li>
                ))}
              </ul>
            </Section>
          )}
          <Section title="Discovered">
            <Rows
              rows={[
                ['Name', d.name],
                ['Key', <code>{d.key}</code>],
                ...Object.entries(d.attributes ?? {})
                  .filter(([k]) => d.type !== 'host' || k !== 'zone')
                  .map(([k, v]): [string, ReactNode] => [k, String(v)]),
                ...(d.endpoints?.length ? [['Endpoints', d.endpoints.join(', ')] as [string, ReactNode]] : []),
                ['First seen', fmtTime(d.first_seen_at)],
                ['Last seen', fmtTime(d.last_seen_at)],
                ...(d.archived_at ? [['Archived', fmtTime(d.archived_at)] as [string, ReactNode]] : []),
              ]}
            />
          </Section>
        </>
      )}
    </>
  );
}

// LinkGroups lists a node's links by direction, then by the card at the
// other end, or the node when it is off the map, each peer with its total
// and a chip per port. A host's own links include its workloads', and those
// it forwards, between two other ends, list apart. A peer on the map
// selects it, and one off it opens the way to it; a chip selects the map
// link that carries it.
function LinkGroups(p: {
  own: Set<string>;
  links: EdgeLink[];
  nodes: Node[];
  edges: Edge[];
  onSelect: (s: Selection) => void;
  onOpen: (nodeId: string) => void;
}) {
  const onMap = (id: string) => p.nodes.find((n) => (n.node_id === id || n.members?.includes(id)) && n.type !== 'stub');
  const carrier = (id: string) => p.edges.find((e) => e.edge_ids?.includes(id));
  // An end on the map stands as its card, and one off it as its name, so
  // the same link from each host of a card, or from each instance of a
  // container, lists once.
  const card = (r: EdgeLink['to']) => {
    const n = onMap(r.node_id) ?? (r.stand_in ? onMap(r.stand_in) : undefined);
    const name = n ? shortName(n.name) : refName(r, shortName(r.name));
    return { id: n ? n.id : `name:${name}`, name };
  };
  const groups = (['out', 'in', 'fwd'] as const).map((dir) => {
    const peers = new Map<string, { key: string; id: string; name: string; links: EdgeLink[]; rate: number; conns: number; unix: boolean }>();
    for (const l of p.links) {
      const [self, other] = dir === 'in' ? [l.to, l.from] : [l.from, l.to];
      const through = !p.own.has(l.from.node_id) && !p.own.has(l.to.node_id);
      if (dir === 'fwd' ? !through : !p.own.has(self.node_id) || p.own.has(other.node_id)) continue;
      const [from, to] = [card(l.from), card(other)];
      const key = dir === 'fwd' ? `${from.id}>${to.id}` : `${to.id}${l.through?.length ? '>' + l.through.join() : ''}`;
      const via = dir === 'out' && l.through?.length ? ` via ${l.through.join(', ')}` : '';
      const name = dir === 'fwd' ? `${from.name} to ${to.name}` : `${to.name}${via}`;
      const peer = peers.get(key) ?? { key, id: other.node_id, name, links: [], rate: 0, conns: 0, unix: true };
      peer.links.push(l);
      peer.rate += l.rate_bps;
      peer.conns += l.connections;
      peer.unix &&= l.proto === 'unix';
      peers.set(key, peer);
    }
    return { dir, peers: [...peers.values()].sort((a, b) => b.rate - a.rate || b.conns - a.conns || a.name.localeCompare(b.name)) };
  });
  return (
    <>
      {groups.map(
        (g) =>
          g.peers.length > 0 && (
            <div key={g.dir} className="link-group">
              <h4>
                {{ out: 'Outbound', in: 'Inbound', fwd: 'Forwarded' }[g.dir]} <small>{plural(g.peers.length, 'peer')}</small>
              </h4>
              <ul className="peers">
                {g.peers.map((peer) => {
                  const n = onMap(peer.id);
                  const cs = ports(peer.links);
                  const Icon = { out: ArrowUpRight, in: ArrowDownLeft, fwd: ArrowRight }[g.dir];
                  return (
                    <li key={peer.key} className="peer">
                      <div className="peer-head">
                        <Icon size={14} aria-label={g.dir === 'in' ? 'from' : 'to'} />
                        <button
                          className="link name"
                          title={`${peer.name}: ${n ? 'show it on the map' : 'open the way to it on the map'}`}
                          onClick={() => (n ? p.onSelect({ kind: 'node', id: n.id }) : p.onOpen(peer.id))}
                        >
                          {peer.name}
                        </button>
                        <small>{linkAmount({ proto: peer.unix ? 'unix' : 'tcp', rate_bps: peer.rate, connections: peer.conns })}</small>
                      </div>
                      <div className="chips">
                        {cs.map((c) => {
                          const e = c.links.map((l) => carrier(l.id)).find(Boolean);
                          const text = `${c.port}${cs.length > 1 ? ` · ${linkAmount(c)}` : ''}`;
                          return e ? (
                            <button key={c.port} className="link-chip" title="Show this link" onClick={() => p.onSelect({ kind: 'edge', id: e.id })}>
                              {text}
                            </button>
                          ) : (
                            <span key={c.port} className="link-chip">
                              {text}
                            </span>
                          );
                        })}
                      </div>
                    </li>
                  );
                })}
              </ul>
            </div>
          ),
      )}
    </>
  );
}

// mergePatch sends only changed fields; a cleared field becomes null.
function mergePatch(before: Record<string, string | null | undefined>, after: Record<string, string>) {
  const out: Record<string, string | null> = {};
  for (const k of Object.keys(after)) {
    const v = after[k].trim();
    if (v !== (before[k] ?? '')) out[k] = v === '' ? null : v;
  }
  return out;
}

// The architecture lens's columns, which a card's role override picks.
const roleOptions = { entry: 'Entry', edge: 'Edge', apps: 'Apps', data: 'Data', external: 'External' };

function NodeOverridesForm({ detail, lens }: { detail: NodeDetail; lens: Lens }) {
  const qc = useQueryClient();
  const o = detail.overrides;
  const save = useMutation({
    ...patchNodeOverridesMutation(),
    onSuccess: () => qc.invalidateQueries({ queryKey: getNodeQueryKey({ path: { id: detail.id } }) }),
  });
  const directional = detail.type === 'network' || detail.type === 'group';
  const column = lens === 'architecture' && detail.type !== 'network';
  const form = useForm({
    defaultValues: { display_name: o.display_name ?? '', icon: o.icon ?? '', layout_direction: o.layout_direction ?? '', role: o.role ?? '' },
    onSubmit: async ({ value }) => {
      const body = mergePatch(o, {
        display_name: value.display_name,
        icon: value.icon,
        ...(directional ? { layout_direction: value.layout_direction } : {}),
        ...(column ? { role: value.role } : {}),
      });
      if (Object.keys(body).length) await save.mutateAsync({ path: { id: detail.id }, body: body as NodeOverrides });
    },
  });
  return (
    <Section title="Presentation">
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          form.handleSubmit();
        }}
      >
        <form.Field name="display_name">
          {(f) => (
            <label htmlFor="node-display-name">
              Display name
              <input
                id="node-display-name"
                name={f.name}
                value={f.state.value}
                placeholder={detail.name}
                onChange={(e) => f.handleChange(e.target.value)}
              />
            </label>
          )}
        </form.Field>
        <form.Field name="icon">
          {(f) => (
            <label htmlFor="node-icon">
              Icon
              <input
                id="node-icon"
                name={f.name}
                value={f.state.value}
                placeholder="dashboard-icons name, such as postgres, or https:// URL"
                onChange={(e) => f.handleChange(e.target.value)}
              />
            </label>
          )}
        </form.Field>
        {directional && (
          <form.Field name="layout_direction">
            {(f) => (
              <label htmlFor="node-layout-direction">
                Layout direction
                <select
                  id="node-layout-direction"
                  name={f.name}
                  value={f.state.value}
                  onChange={(e) => f.handleChange(e.target.value)}
                >
                  <option value="">Server default</option>
                  <option value="right">Left to right</option>
                  <option value="down">Top to bottom</option>
                  <option value="left">Right to left</option>
                  <option value="up">Bottom to top</option>
                </select>
              </label>
            )}
          </form.Field>
        )}
        {column && (
          <form.Field name="role">
            {(f) => (
              <label htmlFor="node-role">
                Column
                <select id="node-role" name={f.name} value={f.state.value} onChange={(e) => f.handleChange(e.target.value)}>
                  <option value="">Automatic</option>
                  {Object.entries(roleOptions).map(([v, name]) => (
                    <option key={v} value={v}>
                      {name}
                    </option>
                  ))}
                </select>
              </label>
            )}
          </form.Field>
        )}
        {save.error && <ErrorBox error={save.error} />}
        <form.Subscribe selector={(s) => [s.isDirty, s.isSubmitting] as const}>
          {([dirty, busy]) => (
            <div className="actions">
              <button className="btn primary" type="submit" disabled={!dirty || busy}>
                {busy ? 'Saving...' : 'Save'}
              </button>
            </div>
          )}
        </form.Subscribe>
      </form>
    </Section>
  );
}

// connCount is a connection count for a panel: none open while bytes flow
// means connections too short-lived to catch at a sample.
const connCount = (n: number, rate: number) => (n === 0 && rate > 0 ? 'short-lived connections' : n);
const linkAmount = (l: { proto: string; rate_bps: number; connections: number }) =>
  l.proto === 'unix' ? plural(l.connections, 'connection') : fmtRate(l.rate_bps);
// ports sums a peer's links by protocol and port, busiest first: links from
// several of a host's workloads to one port make one chip.
const ports = (links: EdgeLink[]) => {
  const out = new Map<string, { port: string; proto: string; links: EdgeLink[]; rate_bps: number; connections: number }>();
  for (const l of links) {
    const port = `${l.proto}${l.port != null ? `/${l.port}` : ''}`;
    const c = out.get(port) ?? { port, proto: l.proto, links: [], rate_bps: 0, connections: 0 };
    c.links.push(l);
    c.rate_bps += l.rate_bps;
    c.connections += l.connections;
    out.set(port, c);
  }
  for (const c of out.values()) c.links.sort((a, b) => b.rate_bps - a.rate_bps || b.connections - a.connections);
  return [...out.values()];
};
// refName is a node's name with its host, when it is a workload on one.
const refName = (r: { name: string; host?: string }, name = r.name) => (r.host ? `${name} on ${r.host}` : name);

// EdgePanel shows a map link, which may combine several stored edges: the
// totals and chart cover all of them; Discovered and Presentation the one
// picked.
function EdgePanel({ edge, nodes, canEdit, live, replay }: Props & { edge: Edge }) {
  const ids = edge.edge_ids ?? [];
  const [pick, setPick] = useState(0);
  const id = ids[Math.min(pick, ids.length - 1)];
  // The server sums at most 100 more edges; past that the map's own totals,
  // already summed, stand.
  const rest = ids.filter((x) => x !== id).slice(0, 100);
  const partial = ids.length > rest.length + 1;
  const chart = spark(replay);
  const detail = useQuery({
    ...getEdgeOptions({ path: { id: id ?? '' }, query: { ...chart.query, ...(rest.length ? { with: rest } : {}) } }),
    enabled: !!id,
    refetchOnMount: 'always',
  });
  const d = detail.data;
  const nameOf = (vid: string) => nodes.find((n) => n.id === vid)?.name ?? vid;
  const unix = isUnix(edge);
  // The totals are the map's, from the same poll as the link's label.
  const [rate, conns] = [edge.rate_bps, edge.connections];
  const links = d?.links ?? [];
  const linkOf = new Map(links.map((l) => [l.id, l]));
  // Links between the same two hosts make one row, summed.
  const pairs: { key: string; from: string; to: string; edges: string[]; via: Set<string>; rate: number; conns: number; unix: boolean }[] = [];
  for (const h of d?.host_pairs ?? []) {
    const key = `${h.from_host.node_id}>${h.to_host?.node_id ?? ''}`;
    let p = pairs.find((x) => x.key === key);
    if (!p) pairs.push((p = { key, from: h.from_host.name, to: h.to_host?.name ?? 'unknown', edges: [], via: new Set(), rate: 0, conns: 0, unix: true }));
    p.edges.push(h.edge_id);
    for (const v of h.via ?? []) p.via.add(v);
    p.rate += h.rate_bps;
    p.conns += h.connections;
    p.unix &&= (linkOf.get(h.edge_id)?.proto ?? d!.proto) === 'unix';
  }
  return (
    <>
      <header className="panel-head">
        <div>
          <h2 tabIndex={-1}>
            {nameOf(edge.source)} <ArrowRight size={16} /> {nameOf(edge.target)}
          </h2>
          <div className="sub">
            {edge.aggregate && ids.length > 1 ? `${ids.length} links combined` : 'link'} <Status value={edge.status} />
          </div>
        </div>
      </header>
      <Rows
        rows={[
          ['Ports', (edge.ports ?? []).join(', ') || '-'],
          ...(edge.via?.length ? [['Via', edge.via.join(', ')] as [string, ReactNode]] : []),
          ...(unix ? [] : [['Traffic', fmtRate(rate)] as [string, ReactNode]]),
          ['Connections', unix ? conns : connCount(conns, rate)],
        ]}
      />
      {detail.error ? <ErrorBox error={detail.error} /> : id && !d ? <Empty>Loading...</Empty> : null}
      {d && (
        <>
          {!unix && (
            <Section title={chart.title}>
              <Sparkline points={d.sparkline.rate_bps} now={live && !partial ? rate : undefined} mark={chart.mark} />
              {partial && <p className="muted">The chart and lists cover 101 of the {ids.length} links.</p>}
            </Section>
          )}
          {links.length > 1 && (
            <Section title="Links">
              <ul className="list">
                {links.map((l) => (
                  <li key={l.id}>
                    <button
                      className={`link-row pick ${l.id === id ? 'on' : ''}`}
                      title={`${l.from.name} to ${l.to.name}: details for this link`}
                      aria-pressed={l.id === id}
                      onClick={() => setPick(Math.max(0, ids.indexOf(l.id)))}
                    >
                      <span>
                        {shortName(l.from.name, 26)} <ArrowRight size={12} /> {shortName(l.to.name, 26)}
                      </span>
                      <small>
                        {l.proto}
                        {l.port != null && `/${l.port}`} · {linkAmount(l)}
                      </small>
                    </button>
                  </li>
                ))}
              </ul>
            </Section>
          )}
          {ids.length > 1 && (
            <label className="field-inline">
              Details for link
              <select name="edge-link" value={pick} onChange={(e) => setPick(Number(e.target.value))}>
                {ids.map((x, i) => (
                  <option key={x} value={i}>
                    {i + 1} of {ids.length}
                  </option>
                ))}
              </select>
            </label>
          )}
          {canEdit && <EdgeOverridesForm key={d.id + JSON.stringify(d.overrides)} id={d.id} overrides={d.overrides} />}
          <Section title={ids.length > 1 ? 'Discovered, this link' : 'Discovered'}>
            <Rows
              rows={[
                [edge.forwarded ? 'Forwarded for' : 'From', refName(d.from)],
                ['To', refName(d.to)],
                ['Protocol', `${d.proto}${d.port != null ? `/${d.port}` : ''}`],
                d.proto === 'unix'
                  ? ['Connections', d.connections]
                  : ['Traffic', fmtRate(d.rate_bps)],
                ['First seen', fmtTime(d.first_seen_at)],
                ['Last seen', fmtTime(d.last_seen_at)],
              ]}
            />
          </Section>
          {pairs.length > 0 && (
            <Section title="Between hosts">
              <ul className="list">
                {pairs.map((p) => {
                  const l = p.edges.length === 1 ? linkOf.get(p.edges[0]) : undefined;
                  return (
                    <li key={p.key} className="link-row">
                      <span title={`${p.from} to ${p.to}`}>
                        {shortName(p.from, 26)} <ArrowRight size={12} /> {shortName(p.to, 26)}
                      </span>
                      <small>
                        {p.edges.length > 1
                          ? `${plural(p.edges.length, 'link')} · `
                          : links.length > 1 && l && `${l.proto}${l.port != null ? `/${l.port}` : ''} · `}
                        {p.via.size > 0 && `via ${[...p.via].sort().join(', ')} · `}
                        {linkAmount({ proto: p.unix ? 'unix' : 'tcp', rate_bps: p.rate, connections: p.conns })}
                      </small>
                    </li>
                  );
                })}
              </ul>
            </Section>
          )}
        </>
      )}
    </>
  );
}

function EdgeOverridesForm({ id, overrides }: { id: string; overrides: EdgeOverrides }) {
  const qc = useQueryClient();
  const save = useMutation({
    ...patchEdgeOverridesMutation(),
    onSuccess: () => qc.invalidateQueries({ queryKey: getEdgeQueryKey({ path: { id } }) }),
  });
  const form = useForm({
    defaultValues: { display_name: overrides.display_name ?? '' },
    onSubmit: async ({ value }) => {
      const body = mergePatch(overrides, value);
      if (Object.keys(body).length) await save.mutateAsync({ path: { id }, body });
    },
  });
  return (
    <Section title="Presentation">
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          form.handleSubmit();
        }}
      >
        <form.Field name="display_name">
          {(f) => (
            <label htmlFor="edge-display-name">
              Display name
              <input
                id="edge-display-name"
                name={f.name}
                value={f.state.value}
                placeholder="Shown on the link"
                onChange={(e) => f.handleChange(e.target.value)}
              />
            </label>
          )}
        </form.Field>
        {save.error && <ErrorBox error={save.error} />}
        <form.Subscribe selector={(s) => [s.isDirty, s.isSubmitting] as const}>
          {([dirty, busy]) => (
            <div className="actions">
              <button className="btn primary" type="submit" disabled={!dirty || busy}>
                {busy ? 'Saving...' : 'Save'}
              </button>
            </div>
          )}
        </form.Subscribe>
      </form>
    </Section>
  );
}
