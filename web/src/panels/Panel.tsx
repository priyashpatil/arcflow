import { useForm } from '@tanstack/react-form';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowRight, ChevronRight, X } from 'lucide-react';
import { useEffect, useState, type ReactNode } from 'react';
import type { Alert, Edge, EdgeOverrides, Node, NodeDetail, NodeOverrides } from '../api';
import {
  getAlertOptions,
  getEdgeOptions,
  getEdgeQueryKey,
  getNodeOptions,
  getNodeQueryKey,
  patchEdgeOverridesMutation,
  patchNodeOverridesMutation,
} from '../api/@tanstack/react-query.gen';
import {
  Empty,
  ErrorBox,
  errorText,
  fmtRate,
  fmtSince,
  fmtTime,
  NodeIcon,
  plural,
  Sparkline,
  Status,
} from '../components/ui';
import { isUnix } from '../map/layout';
import { inside } from '../map/nodes';
import type { Lens } from '../prefs';

type Props = {
  node?: Node;
  edge?: Edge;
  alert?: Alert;
  nodes: Node[];
  canEdit: boolean;
  live: boolean; // false while replaying
  lens: Lens;
  onOpen: (n: Node) => void;
  onClose: () => void;
};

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
      ) : null}
    </aside>
  );
}

const severityClass = (s: string) => (s === 'critical' || s === 'error' ? 'down' : s === 'warning' ? 'degraded' : '');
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

function Section({ title, children }: { title: string; children: ReactNode }) {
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

function NodePanel({ node, nodes, canEdit, lens, onOpen }: Props & { node: Node }) {
  const detail = useQuery({ ...getNodeOptions({ path: { id: node.node_id } }), refetchOnMount: 'always' });
  const d = detail.data;
  const [alert, setAlert] = useState<Alert>();
  const name = (id: string) => nodes.find((n) => n.node_id === id)?.name ?? (id === node.node_id ? node.name : 'elsewhere');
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
            {node.type} <Status value={node.status} />
          </div>
        </div>
      </header>
      {node.child_count > 0 && node.type !== 'stub' && (
        <button className="btn primary wide" onClick={() => onOpen(node)}>
          Open {node.name} ({inside(node, lens)}) <ChevronRight size={15} />
        </button>
      )}
      {detail.error ? <ErrorBox error={detail.error} /> : !d ? <Empty>Loading...</Empty> : null}
      {d && (
        <>
          <Section title="Traffic, last hour">
            <Sparkline points={d.sparkline.rate_bps} />
          </Section>
          {canEdit && <NodeOverridesForm key={d.id + JSON.stringify(d.overrides)} detail={d} />}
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
            <Section title="Workloads">
              <ul className="list">{d.workloads!.map((w) => <li key={w.node_id}>{w.name}</li>)}</ul>
            </Section>
          )}
          {(d.edges?.length ?? 0) > 0 && (
            <Section title="Links">
              <ul className="list">
                {d.edges!.map((e) => (
                  <li key={e.id} className="link-row">
                    <span>
                      {name(e.from_node_id)} <ArrowRight size={12} /> {name(e.to_node_id)}
                    </span>
                    <small>
                      {e.proto}
                      {e.port != null && `/${e.port}`} ·{' '}
                      {e.proto === 'unix' ? plural(e.connections, 'connection') : fmtRate(e.rate_bps)}
                    </small>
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
                ...Object.entries(d.attributes ?? {}).map(([k, v]): [string, ReactNode] => [k, String(v)]),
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

// mergePatch sends only changed fields; a cleared field becomes null.
function mergePatch(before: Record<string, string | null | undefined>, after: Record<string, string>) {
  const out: Record<string, string | null> = {};
  for (const k of Object.keys(after)) {
    const v = after[k].trim();
    if (v !== (before[k] ?? '')) out[k] = v === '' ? null : v;
  }
  return out;
}

function NodeOverridesForm({ detail }: { detail: NodeDetail }) {
  const qc = useQueryClient();
  const o = detail.overrides;
  const save = useMutation({
    ...patchNodeOverridesMutation(),
    onSuccess: () => qc.invalidateQueries({ queryKey: getNodeQueryKey({ path: { id: detail.id } }) }),
  });
  const directional = detail.type === 'network' || detail.type === 'group';
  const form = useForm({
    defaultValues: { display_name: o.display_name ?? '', icon: o.icon ?? '', layout_direction: o.layout_direction ?? '' },
    onSubmit: async ({ value }) => {
      const body = mergePatch(o, directional ? value : { display_name: value.display_name, icon: value.icon });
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

// EdgePanel shows a map link, which may combine several stored edges: the
// totals and chart cover all of them; Discovered and Presentation the one
// picked.
function EdgePanel({ edge, nodes, canEdit, live }: Props & { edge: Edge }) {
  const ids = edge.edge_ids ?? [];
  const [pick, setPick] = useState(0);
  const id = ids[Math.min(pick, ids.length - 1)];
  // The server sums at most 100 more edges; past that the map's own totals,
  // already summed, stand.
  const rest = ids.filter((x) => x !== id).slice(0, 100);
  const partial = ids.length > rest.length + 1;
  const detail = useQuery({
    ...getEdgeOptions({ path: { id: id ?? '' }, ...(rest.length ? { query: { with: rest } } : {}) }),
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
  const pairs: { key: string; from: string; to: string; edges: string[]; rate: number; conns: number; unix: boolean }[] = [];
  for (const h of d?.host_pairs ?? []) {
    const key = `${h.from_host.node_id}>${h.to_host?.node_id ?? ''}`;
    let p = pairs.find((x) => x.key === key);
    if (!p) pairs.push((p = { key, from: h.from_host.name, to: h.to_host?.name ?? 'unknown', edges: [], rate: 0, conns: 0, unix: true }));
    p.edges.push(h.edge_id);
    p.rate += h.rate_bps;
    p.conns += h.connections;
    p.unix &&= (linkOf.get(h.edge_id)?.proto ?? d!.proto) === 'unix';
  }
  return (
    <>
      <header className="panel-head">
        <div>
          <h2>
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
          ...(unix ? [] : [['Traffic', fmtRate(rate)] as [string, ReactNode]]),
          ['Connections', unix ? conns : connCount(conns, rate)],
        ]}
      />
      {detail.error ? <ErrorBox error={detail.error} /> : id && !d ? <Empty>Loading...</Empty> : null}
      {d && (
        <>
          {!unix && (
            <Section title="Traffic, last hour">
              <Sparkline points={d.sparkline.rate_bps} now={live && !partial ? rate : undefined} />
              {partial && <p className="muted">The chart and lists cover 101 of the {ids.length} links.</p>}
            </Section>
          )}
          {links.length > 1 && (
            <Section title="Links">
              <ul className="list">
                {links.map((l) => (
                  <li key={l.id} className="link-row">
                    <span>
                      {l.from.name} <ArrowRight size={12} /> {l.to.name}
                    </span>
                    <small>
                      {l.proto}
                      {l.port != null && `/${l.port}`} · {linkAmount(l)}
                    </small>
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
                ['From', d.from.name],
                ['To', d.to.name],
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
                      <span>
                        {p.from} <ArrowRight size={12} /> {p.to}
                      </span>
                      <small>
                        {p.edges.length > 1
                          ? `${plural(p.edges.length, 'link')} · `
                          : links.length > 1 && l && `${l.proto}${l.port != null ? `/${l.port}` : ''} · `}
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
