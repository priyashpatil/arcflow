import { useForm } from '@tanstack/react-form';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowRight, ChevronRight, X } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import type { Edge, EdgeOverrides, Node, NodeDetail, NodeOverrides } from '../api';
import {
  getEdgeOptions,
  getEdgeQueryKey,
  getNodeOptions,
  getNodeQueryKey,
  patchEdgeOverridesMutation,
  patchNodeOverridesMutation,
} from '../api/@tanstack/react-query.gen';
import { Empty, ErrorBox, fmtRate, fmtTime, NodeIcon, Sparkline, Status } from '../components/ui';

type Props = {
  node?: Node;
  edge?: Edge;
  nodes: Node[];
  canEdit: boolean;
  onOpen: (n: Node) => void;
  onClose: () => void;
};

export function DetailPanel(p: Props) {
  return (
    <aside className="panel">
      <button className="close" onClick={p.onClose} title="Close">
        <X size={18} />
      </button>
      {p.node ? <NodePanel {...p} node={p.node} /> : p.edge ? <EdgePanel {...p} edge={p.edge} /> : null}
    </aside>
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

function NodePanel({ node, nodes, canEdit, onOpen }: Props & { node: Node }) {
  const detail = useQuery(getNodeOptions({ path: { id: node.node_id } }));
  const d = detail.data;
  const name = (id: string) => nodes.find((n) => n.node_id === id)?.name ?? (id === node.node_id ? node.name : 'elsewhere');
  return (
    <>
      <header className="panel-head">
        <span className="icon">
          <NodeIcon url={node.icon_url} type={node.type} size={28} />
        </span>
        <div>
          <h2>{node.name}</h2>
          <div className="sub">
            {node.type} <Status value={node.status} />
          </div>
        </div>
      </header>
      {node.collapsed && node.child_count > 0 && node.type !== 'stub' && (
        <button className="btn primary wide" onClick={() => onOpen(node)}>
          Open {node.name} ({node.child_count} inside) <ChevronRight size={15} />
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
                {d.alerts!.map((a, i) => (
                  <li key={i} className="alert">
                    <b>{a.name}</b> <span className="pill down">{a.severity}</span>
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
                      {e.port != null && `/${e.port}`} · {fmtRate(e.rate_bps)}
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
            <label>
              Display name
              <input value={f.state.value} placeholder={detail.name} onChange={(e) => f.handleChange(e.target.value)} />
            </label>
          )}
        </form.Field>
        <form.Field name="icon">
          {(f) => (
            <label>
              Icon
              <input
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
              <label>
                Layout direction
                <select value={f.state.value} onChange={(e) => f.handleChange(e.target.value)}>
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

function EdgePanel({ edge, nodes, canEdit }: Props & { edge: Edge }) {
  const ids = edge.edge_ids ?? [];
  const [pick, setPick] = useState(0);
  const id = ids[Math.min(pick, ids.length - 1)];
  const detail = useQuery({ ...getEdgeOptions({ path: { id: id ?? '' } }), enabled: !!id });
  const d = detail.data;
  const nameOf = (vid: string) => nodes.find((n) => n.id === vid)?.name ?? vid;
  return (
    <>
      <header className="panel-head">
        <div>
          <h2>
            {nameOf(edge.source)} <ArrowRight size={16} /> {nameOf(edge.target)}
          </h2>
          <div className="sub">
            {edge.aggregate ? `${ids.length} links combined` : 'link'} <Status value={edge.status} />
          </div>
        </div>
      </header>
      <Rows
        rows={[
          ['Ports', (edge.ports ?? []).join(', ') || '-'],
          ['Traffic', fmtRate(edge.rate_bps)],
          ['Connections', edge.connections],
        ]}
      />
      {ids.length > 1 && (
        <label className="field-inline">
          Link
          <select value={pick} onChange={(e) => setPick(Number(e.target.value))}>
            {ids.map((x, i) => (
              <option key={x} value={i}>
                {i + 1} of {ids.length}
              </option>
            ))}
          </select>
        </label>
      )}
      {detail.error ? <ErrorBox error={detail.error} /> : id && !d ? <Empty>Loading...</Empty> : null}
      {d && (
        <>
          <Section title="Traffic, last hour">
            <Sparkline points={d.sparkline.rate_bps} />
          </Section>
          {canEdit && <EdgeOverridesForm key={d.id + JSON.stringify(d.overrides)} id={d.id} overrides={d.overrides} />}
          <Section title="Discovered">
            <Rows
              rows={[
                ['From', d.from.name],
                ['To', d.to.name],
                ['Protocol', `${d.proto}${d.port != null ? `/${d.port}` : ''}`],
                ['Traffic', fmtRate(d.rate_bps)],
                ['First seen', fmtTime(d.first_seen_at)],
                ['Last seen', fmtTime(d.last_seen_at)],
              ]}
            />
          </Section>
          {(d.host_pairs?.length ?? 0) > 0 && (
            <Section title="Between hosts">
              <ul className="list">
                {d.host_pairs!.map((h, i) => (
                  <li key={i} className="link-row">
                    <span>
                      {h.from_host.name} <ArrowRight size={12} /> {h.to_host.name}
                    </span>
                    <small>{fmtRate(h.rate_bps)}</small>
                  </li>
                ))}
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
            <label>
              Display name
              <input value={f.state.value} placeholder="Shown on the link" onChange={(e) => f.handleChange(e.target.value)} />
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
