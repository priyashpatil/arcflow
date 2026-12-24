import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { createFileRoute, Link } from '@tanstack/react-router';
import { useMemo, useState } from 'react';
import type { ListNodesData, NodeRow } from '../api';
import { listNodesOptions } from '../api/@tanstack/react-query.gen';
import { columnHelper, DataTable } from '../components/table';
import { Empty, ErrorBox, fmtTime, Pager, Sheet, TypeIcon, usePager } from '../components/ui';

export const Route = createFileRoute('/nodes')({ component: NodesPage });

const col = columnHelper<NodeRow>();
const columns = col.columns([
  col.accessor('name', {
    header: 'Name',
    cell: (c) => (
      <span className="name-cell">
        <TypeIcon type={c.row.original.type} size={16} />
        <Link to="/" search={(s) => ({ ...s, parent: c.row.original.parent_id ?? undefined, expand: undefined, orgs: undefined })}>
          {c.getValue()}
        </Link>
      </span>
    ),
  }),
  col.accessor('type', { header: 'Type' }),
  col.accessor('key', { header: 'Key', cell: (c) => <code>{c.getValue()}</code> }),
  col.accessor('first_seen_at', { header: 'First seen', cell: (c) => fmtTime(c.getValue()) }),
  col.accessor('last_seen_at', { header: 'Last seen', cell: (c) => fmtTime(c.getValue()) }),
  col.accessor('archived_at', { header: 'Archived', cell: (c) => (c.getValue() ? fmtTime(c.getValue()) : '') }),
]);

const windows = { any: 0, hour: 3600e3, day: 86400e3, week: 7 * 86400e3 };
const types = ['network', 'group', 'host', 'workload', 'device', 'external'] as const;

function NodesPage() {
  return (
    <Sheet>
      <NodesPageBody />
    </Sheet>
  );
}

function NodesPageBody() {
  const [type, setType] = useState<string>('');
  const [since, setSince] = useState<keyof typeof windows>('day');
  const [archived, setArchived] = useState(false);
  const [match, setMatch] = useState('');
  const pager = usePager();
  // The "since" moment is fixed when the filter changes, so the key stays stable.
  const after = useMemo(() => (since === 'any' ? undefined : new Date(Date.now() - windows[since]).toISOString()), [since]);
  const query: ListNodesData['query'] = {
    limit: 50,
    cursor: pager.cursor,
    type: (type || undefined) as NonNullable<ListNodesData['query']>['type'],
    first_seen_after: after,
    archived,
    match: match || undefined,
  };
  const list = useQuery({ ...listNodesOptions({ query }), placeholderData: keepPreviousData, staleTime: 0 });
  const filter = <T,>(set: (v: T) => void) => (v: T) => {
    set(v);
    pager.reset();
  };

  return (
    <div className="page">
      <header className="page-head">
        <h1>New nodes</h1>
        <p>What discovery has found. Names link to where each node sits on the map.</p>
      </header>
      <div className="filters">
        <input name="match" placeholder="Search name or key" value={match} onChange={(e) => filter(setMatch)(e.target.value)} />
        <select name="type" value={type} onChange={(e) => filter(setType)(e.target.value)}>
          <option value="">All types</option>
          {types.map((t) => (
            <option key={t}>{t}</option>
          ))}
        </select>
        <select name="since" value={since} onChange={(e) => filter(setSince)(e.target.value as keyof typeof windows)}>
          <option value="hour">First seen in the last hour</option>
          <option value="day">First seen in the last day</option>
          <option value="week">First seen in the last week</option>
          <option value="any">Any time</option>
        </select>
        <label className="check">
          <input name="archived" type="checkbox" checked={archived} onChange={(e) => filter(setArchived)(e.target.checked)} />
          Archived
        </label>
      </div>
      {list.error ? (
        <ErrorBox error={list.error} />
      ) : list.data && !list.data.items?.length ? (
        <Empty>No nodes match these filters.</Empty>
      ) : (
        <DataTable columns={columns} data={list.data?.items} />
      )}
      <Pager pager={pager} nextCursor={list.data?.next_cursor} />
    </div>
  );
}
