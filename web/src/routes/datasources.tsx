import { useForm } from '@tanstack/react-form';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { createFileRoute, useNavigate } from '@tanstack/react-router';
import { Plus, X } from 'lucide-react';
import { useState } from 'react';
import { createPortal } from 'react-dom';
import type { Datasource, DatasourceForm, DatasourcePatch, SecretState, TestResult } from '../api';
import {
  createDatasourceMutation,
  deleteDatasourceMutation,
  getDatasourceOptions,
  listDatasourcesOptions,
  patchDatasourceMutation,
  testDatasourceFormMutation,
  testDatasourceMutation,
} from '../api/@tanstack/react-query.gen';
import { Empty, ErrorBox, errorText, fmtTime, Sheet } from '../components/ui';

export const Route = createFileRoute('/datasources')({
  beforeLoad: ({ context }) => {
    if (context.me.role !== 'admin') throw { status: 403, detail: 'Datasources need the admin role.' };
  },
  validateSearch: (s: Record<string, unknown>): { edit?: string } => ({
    edit: typeof s.edit === 'string' ? s.edit : undefined,
  }),
  component: DatasourcesPage,
});

const invalidateAll = (qc: ReturnType<typeof useQueryClient>) =>
  qc.invalidateQueries({ predicate: (q) => /atasource/.test((q.queryKey[0] as { _id?: string })._id ?? '') });

function DatasourcesPage() {
  return (
    <Sheet>
      <DatasourcesPageBody />
    </Sheet>
  );
}

function DatasourcesPageBody() {
  const { edit } = Route.useSearch();
  const navigate = useNavigate({ from: '/datasources' });
  const list = useQuery({ ...listDatasourcesOptions({ query: { limit: 100 } }), staleTime: 0 });
  const items = list.data?.items ?? [];
  const editing = edit && edit !== 'new' ? items.find((d) => d.id === edit) : undefined;
  return (
    <div className="page">
      <header className="page-head row">
        <div>
          <h1>Datasources</h1>
          <p>The Prometheus or VictoriaMetrics servers ArcFlow reads the topology from.</p>
        </div>
        <button className="btn primary" onClick={() => navigate({ search: (s) => ({ ...s, edit: 'new' }) })}>
          <Plus size={15} /> Add datasource
        </button>
      </header>
      {list.error ? (
        <ErrorBox error={list.error} />
      ) : list.data && !items.length ? (
        <Empty>No datasources yet. Add one to start discovering.</Empty>
      ) : (
        <div className="cards">
          {items.map((d) => (
            <DatasourceCard key={d.id} ds={d} onEdit={() => navigate({ search: (s) => ({ ...s, edit: d.id }) })} />
          ))}
        </div>
      )}
      {/* On body, so the drawer covers the top bar instead of sliding under it. */}
      {(edit === 'new' || editing) &&
        createPortal(
          <div className="drawer-backdrop" onClick={() => navigate({ search: (s) => ({ ...s, edit: undefined }) })}>
            <aside className="drawer" onClick={(e) => e.stopPropagation()}>
              <button className="close" onClick={() => navigate({ search: (s) => ({ ...s, edit: undefined }) })} title="Close">
                <X size={18} />
              </button>
              <h2>{editing ? `${editing.provisioned ? '' : 'Edit '}${editing.name}` : 'Add datasource'}</h2>
              <DatasourceEditor key={edit} ds={editing} onDone={() => navigate({ search: (s) => ({ ...s, edit: undefined }) })} />
            </aside>
          </div>,
          document.body,
        )}
    </div>
  );
}

function DatasourceCard({ ds, onEdit }: { ds: Datasource; onEdit: () => void }) {
  const detail = useQuery({ ...getDatasourceOptions({ path: { id: ds.id } }), staleTime: 0 });
  const st = detail.data?.status;
  const health = !ds.enabled ? 'stale' : st?.last_error ? 'down' : st?.last_success ? 'healthy' : 'stale';
  return (
    <div className="ds-card">
      <div className="ds-head">
        <i className={`dot ${health}`} />
        <b>{ds.name}</b>
        <span className="pill">{ds.kind}</span>
        {!ds.enabled && <span className="pill">disabled</span>}
        {ds.provisioned && <span className="pill">config file</span>}
        <button className="btn" onClick={onEdit}>
          {ds.provisioned ? 'View' : 'Edit'}
        </button>
      </div>
      <code className="url">{ds.url}</code>
      {st ? (
        <div className="ds-stats">
          <span>
            <b>{st.hosts}</b> hosts
          </span>
          <span>
            <b>{st.workloads}</b> workloads
          </span>
          <span>
            <b>{st.connections}</b> connections
          </span>
          <span>last poll {fmtTime(st.last_success)}</span>
        </div>
      ) : detail.error ? (
        <ErrorBox error={detail.error} />
      ) : null}
      {st?.last_error && (
        <div className="error">
          {st.last_error} ({fmtTime(st.last_error_at)})
        </div>
      )}
      {(st?.skipped_hosts?.length ?? 0) > 0 && <small>Skipped hosts: {st!.skipped_hosts!.join(', ')}</small>}
    </div>
  );
}

const secrets = ['password', 'bearer_token', 'tls_client_key'] as const;
type SecretName = (typeof secrets)[number];

const headersText = (h?: Record<string, unknown>) =>
  Object.entries(h ?? {})
    .map(([k, v]) => `${k}: ${v}`)
    .join('\n');
const parseHeaders = (t: string) =>
  Object.fromEntries(
    t
      .split('\n')
      .map((l) => l.split(/:(.*)/s).map((x) => x.trim()))
      .filter(([k]) => k),
  ) as Record<string, string>;

function DatasourceEditor({ ds, onDone }: { ds?: Datasource; onDone: () => void }) {
  const qc = useQueryClient();
  const create = useMutation(createDatasourceMutation());
  const patch = useMutation(patchDatasourceMutation());
  const del = useMutation(deleteDatasourceMutation());
  const testForm = useMutation(testDatasourceFormMutation());
  const testSaved = useMutation(testDatasourceMutation());
  const [clear, setClear] = useState<Record<SecretName, boolean>>({ password: false, bearer_token: false, tls_client_key: false });

  const form = useForm({
    defaultValues: {
      name: ds?.name ?? '',
      kind: ds?.kind ?? ('prometheus' as Datasource['kind']),
      url: ds?.url ?? '',
      auth_type: ds?.auth_type ?? ('none' as Datasource['auth_type']),
      basic_username: ds?.basic_username ?? '',
      password: '',
      bearer_token: '',
      headers: headersText(ds?.headers),
      selector: ds?.selector ?? '',
      alert_selector: ds?.alert_selector ?? '',
      alerts_url: ds?.alerts_url ?? '',
      tls_ca_pem: ds?.tls_ca_pem ?? '',
      tls_client_cert_pem: ds?.tls_client_cert_pem ?? '',
      tls_client_key: '',
      tls_skip_verify: ds?.tls_skip_verify ?? false,
      poll_interval_seconds: ds?.poll_interval_seconds ?? 30,
      enabled: ds?.enabled ?? true,
    },
    onSubmit: async ({ value }) => {
      if (!ds) {
        await create.mutateAsync({ body: toForm(value) });
      } else {
        const body: DatasourcePatch = {};
        const b = body as Record<string, unknown>;
        const plain = { ...toForm(value), headers: parseHeaders(value.headers) } as Record<string, unknown>;
        for (const k of ['name', 'kind', 'url', 'auth_type', 'basic_username', 'selector', 'alert_selector', 'alerts_url', 'tls_ca_pem', 'tls_client_cert_pem', 'tls_skip_verify', 'poll_interval_seconds', 'enabled'] as const) {
          if ((plain[k] ?? null) !== ((ds as Record<string, unknown>)[k] ?? null)) b[k] = plain[k] ?? null;
        }
        if (JSON.stringify(plain.headers) !== JSON.stringify(ds.headers ?? {})) b.headers = plain.headers;
        for (const s of secrets) {
          if (clear[s]) b[s] = null;
          else if (value[s]) b[s] = value[s];
        }
        await patch.mutateAsync({ path: { id: ds.id }, body });
      }
      await invalidateAll(qc);
      onDone();
    },
  });

  const toForm = (v: typeof form.state.values): DatasourceForm => ({
    name: v.name,
    kind: v.kind,
    url: v.url,
    auth_type: v.auth_type,
    basic_username: v.basic_username || null,
    headers: parseHeaders(v.headers),
    selector: v.selector.trim(),
    alert_selector: v.alert_selector.trim() || null,
    alerts_url: v.alerts_url.trim() || null,
    tls_ca_pem: v.tls_ca_pem || null,
    tls_client_cert_pem: v.tls_client_cert_pem || null,
    tls_skip_verify: v.tls_skip_verify,
    poll_interval_seconds: Number(v.poll_interval_seconds),
    enabled: v.enabled,
    ...(v.password ? { password: v.password } : {}),
    ...(v.bearer_token ? { bearer_token: v.bearer_token } : {}),
    ...(v.tls_client_key ? { tls_client_key: v.tls_client_key } : {}),
  });

  const test = ds ? testSaved : testForm;
  const runTest = () =>
    ds ? testSaved.mutate({ path: { id: ds.id } }) : testForm.mutate({ body: toForm(form.state.values) });
  const saveError = create.error ?? patch.error ?? del.error;
  const managed = ds?.provisioned ?? false;

  const secret = (name: SecretName, label: string) => {
    const state = ds?.[name] as SecretState | undefined;
    return (
      <form.Field name={name}>
        {(f) => (
          <label>
            <span className="label-row">
              {label}
              <span className={`pill ${state?.set && !clear[name] ? 'healthy' : ''}`}>
                {clear[name] ? 'will be removed' : state?.set ? `set ${fmtTime(state.updated_at)}` : 'not set'}
              </span>
              {state?.set && !managed && (
                <button type="button" className="link" onClick={() => setClear((c) => ({ ...c, [name]: !c[name] }))}>
                  {clear[name] ? 'Keep' : 'Clear'}
                </button>
              )}
            </span>
            {name === 'tls_client_key' ? (
              <textarea name={f.name}
                rows={3}
                value={f.state.value}
                disabled={clear[name]}
                placeholder={managed ? '' : state?.set ? 'Leave empty to keep the current key' : 'PEM'}
                onChange={(e) => f.handleChange(e.target.value)}
              />
            ) : (
              <input name={f.name}
                type="password"
                autoComplete="new-password"
                value={f.state.value}
                disabled={clear[name]}
                placeholder={managed || !state?.set ? '' : 'Leave empty to keep the current value'}
                onChange={(e) => f.handleChange(e.target.value)}
              />
            )}
          </label>
        )}
      </form.Field>
    );
  };

  return (
    <form
      className="form"
      onSubmit={(e) => {
        e.preventDefault();
        form.handleSubmit();
      }}
    >
      {managed && <div className="banner">Set by the datasources file. Change it there and restart ArcFlow.</div>}
      <fieldset disabled={managed}>
        <form.Field name="name" validators={{ onSubmit: ({ value }) => (!value.trim() ? 'Required' : undefined) }}>
          {(f) => (
            <label>
              Name
              <input name={f.name} value={f.state.value} onChange={(e) => f.handleChange(e.target.value)} />
              {f.state.meta.errors.length > 0 && <small className="field-error">{f.state.meta.errors.join(', ')}</small>}
            </label>
          )}
        </form.Field>
        <div className="two">
          <form.Field name="kind">
            {(f) => (
              <label>
                Kind
                <select name={f.name} value={f.state.value} onChange={(e) => f.handleChange(e.target.value as Datasource['kind'])}>
                  <option value="prometheus">Prometheus</option>
                  <option value="victoriametrics">VictoriaMetrics</option>
                </select>
              </label>
            )}
          </form.Field>
          <form.Field name="poll_interval_seconds">
            {(f) => (
              <label>
                Poll every (seconds)
                <input name={f.name} type="number" min={5} value={f.state.value} onChange={(e) => f.handleChange(Number(e.target.value))} />
              </label>
            )}
          </form.Field>
        </div>
        <form.Field
          name="url"
          validators={{ onSubmit: ({ value }) => (!/^https?:\/\//.test(value) ? 'An http:// or https:// URL' : undefined) }}
        >
          {(f) => (
            <label>
              URL
              <input name={f.name} value={f.state.value} placeholder="http://prometheus:9090" onChange={(e) => f.handleChange(e.target.value)} />
              {f.state.meta.errors.length > 0 && <small className="field-error">{f.state.meta.errors.join(', ')}</small>}
            </label>
          )}
        </form.Field>
        <form.Field name="auth_type">
          {(f) => (
            <label>
              Authentication
              <select name={f.name} value={f.state.value} onChange={(e) => f.handleChange(e.target.value as Datasource['auth_type'])}>
                <option value="none">None</option>
                <option value="basic">Basic</option>
                <option value="bearer">Bearer token</option>
              </select>
            </label>
          )}
        </form.Field>
        <form.Subscribe selector={(s) => s.values.auth_type}>
          {(auth) => (
            <>
              {auth === 'basic' && (
                <>
                  <form.Field name="basic_username">
                    {(f) => (
                      <label>
                        Username
                        <input name={f.name} value={f.state.value} onChange={(e) => f.handleChange(e.target.value)} />
                      </label>
                    )}
                  </form.Field>
                  {secret('password', 'Password')}
                </>
              )}
              {auth === 'bearer' && secret('bearer_token', 'Bearer token')}
            </>
          )}
        </form.Subscribe>
        <form.Field name="headers">
          {(f) => (
            <label>
              Extra headers (one "Name: value" per line, not secret)
              <textarea name={f.name} rows={2} value={f.state.value} placeholder="X-Scope-OrgID: tenant-1" onChange={(e) => f.handleChange(e.target.value)} />
            </label>
          )}
        </form.Field>
        <form.Field name="selector">
          {(f) => (
            <label>
              Series selector (optional; only matching series shape the map)
              <input name={f.name} value={f.state.value} placeholder='job="arcflow-exporter"' onChange={(e) => f.handleChange(e.target.value)} />
            </label>
          )}
        </form.Field>
        <form.Field name="alert_selector">
          {(f) => (
            <label>
              Alert selector (optional; only matching alerts show on the map)
              <input name={f.name} value={f.state.value} placeholder='alertname!="Watchdog"' onChange={(e) => f.handleChange(e.target.value)} />
            </label>
          )}
        </form.Field>
        <form.Field
          name="alerts_url"
          validators={{
            onSubmit: ({ value }) => (value.trim() && !/^https?:\/\//.test(value.trim()) ? 'An http:// or https:// URL' : undefined),
          }}
        >
          {(f) => (
            <label>
              Alerts API URL (optional; where alert annotations come from, such as vmalert; empty uses the URL above)
              <input name={f.name} value={f.state.value} placeholder="http://vmalert:8880" onChange={(e) => f.handleChange(e.target.value)} />
              {f.state.meta.errors.length > 0 && <small className="field-error">{f.state.meta.errors.join(', ')}</small>}
            </label>
          )}
        </form.Field>
        <details>
          <summary>TLS</summary>
          <form.Field name="tls_ca_pem">
            {(f) => (
              <label>
                CA certificate (PEM)
                <textarea name={f.name} rows={3} value={f.state.value} onChange={(e) => f.handleChange(e.target.value)} />
              </label>
            )}
          </form.Field>
          <form.Field name="tls_client_cert_pem">
            {(f) => (
              <label>
                Client certificate (PEM)
                <textarea name={f.name} rows={3} value={f.state.value} onChange={(e) => f.handleChange(e.target.value)} />
              </label>
            )}
          </form.Field>
          {secret('tls_client_key', 'Client key')}
          <form.Field name="tls_skip_verify">
            {(f) => (
              <label className="check">
                <input name={f.name} type="checkbox" checked={f.state.value} onChange={(e) => f.handleChange(e.target.checked)} />
                Skip certificate verification
              </label>
            )}
          </form.Field>
        </details>
        <form.Field name="enabled">
          {(f) => (
            <label className="check">
              <input name={f.name} type="checkbox" checked={f.state.value} onChange={(e) => f.handleChange(e.target.checked)} />
              Enabled
            </label>
          )}
        </form.Field>
      </fieldset>

      <div className="test-box">
        <button type="button" className="btn" onClick={runTest} disabled={test.isPending}>
          {test.isPending ? 'Testing...' : ds ? 'Test saved connection' : 'Test connection'}
        </button>
        {test.error && <ErrorBox error={test.error} />}
        {test.data && <TestOutcome r={test.data} />}
      </div>

      {saveError && <ErrorBox error={saveError} />}
      {!managed && (
        <form.Subscribe selector={(s) => s.isSubmitting}>
          {(busy) => (
            <div className="actions">
              <button className="btn primary" type="submit" disabled={busy}>
                {busy ? 'Saving...' : ds ? 'Save changes' : 'Add datasource'}
              </button>
              {ds && (
                <button
                  type="button"
                  className="btn danger"
                  disabled={del.isPending}
                  onClick={async () => {
                    if (!confirm(`Delete ${ds.name} and its secrets?`)) return;
                    await del.mutateAsync({ path: { id: ds.id } });
                    await invalidateAll(qc);
                    onDone();
                  }}
                >
                  Delete
                </button>
              )}
            </div>
          )}
        </form.Subscribe>
      )}
    </form>
  );
}

function TestOutcome({ r }: { r: TestResult }) {
  if (!r.ok) return <div className="error">Connection failed: {errorText(r.error)}</div>;
  const ex = Object.entries(r.exporters ?? {});
  return (
    <div className="success">
      Connected. {r.targets} scrape targets;{' '}
      {ex.length ? ex.map(([v, n]) => `${n} ArcFlow exporters on ${v}`).join(', ') : 'no ArcFlow exporters found'}.
    </div>
  );
}
