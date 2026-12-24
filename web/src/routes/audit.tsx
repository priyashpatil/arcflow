import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { createFileRoute } from '@tanstack/react-router';
import { useState } from 'react';
import type { AuditEvent } from '../api';
import { listAuditEventsOptions } from '../api/@tanstack/react-query.gen';
import { columnHelper, DataTable } from '../components/table';
import { Empty, ErrorBox, fmtTime, Pager, Sheet, usePager } from '../components/ui';

export const Route = createFileRoute('/audit')({
  beforeLoad: ({ context }) => {
    if (context.me.role !== 'admin') throw { status: 403, detail: 'The audit log needs the admin role.' };
  },
  component: AuditPage,
});

const col = columnHelper<AuditEvent>();
const columns = col.columns([
  col.accessor('at', { header: 'When', cell: (c) => fmtTime(c.getValue()) }),
  col.accessor('actor_name', { header: 'Who', cell: (c) => c.getValue() || c.row.original.actor_type }),
  col.accessor('action', { header: 'Action', cell: (c) => <code>{c.getValue()}</code> }),
  col.accessor('target_type', {
    header: 'Target',
    cell: (c) => (c.getValue() ? `${c.getValue()} ${c.row.original.target_id?.slice(-8) ?? ''}` : '-'),
  }),
  col.accessor('details', {
    header: 'Details',
    cell: (c) => <code className="details">{JSON.stringify(c.getValue())}</code>,
  }),
  col.accessor('ip', { header: 'IP', cell: (c) => c.getValue() ?? '' }),
]);

function AuditPage() {
  return (
    <Sheet>
      <AuditPageBody />
    </Sheet>
  );
}

function AuditPageBody() {
  const [action, setAction] = useState('');
  const pager = usePager();
  const list = useQuery({
    ...listAuditEventsOptions({ query: { limit: 50, cursor: pager.cursor, action: action || undefined } }),
    placeholderData: keepPreviousData,
    staleTime: 0, // refetched on each visit; nothing pushes audit events
  });
  return (
    <div className="page">
      <header className="page-head">
        <h1>Audit log</h1>
        <p>Every change to datasources, secrets, and overrides, newest first.</p>
      </header>
      <div className="filters">
        <input name="action"
          placeholder="Action, such as datasource.create"
          value={action}
          onChange={(e) => {
            setAction(e.target.value);
            pager.reset();
          }}
        />
      </div>
      {list.error ? (
        <ErrorBox error={list.error} />
      ) : list.data && !list.data.items?.length ? (
        <Empty>No events.</Empty>
      ) : (
        <DataTable columns={columns} data={list.data?.items} />
      )}
      <Pager pager={pager} nextCursor={list.data?.next_cursor} />
    </div>
  );
}
