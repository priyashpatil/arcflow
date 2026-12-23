import type { QueryClient } from '@tanstack/react-query';
import { createRootRouteWithContext, Link, Outlet } from '@tanstack/react-router';
import { Database, Map as MapIcon, ScrollText, Settings, Sparkles } from 'lucide-react';
import { whoAmIOptions } from '../api/@tanstack/react-query.gen';
import { ErrorBox } from '../components/ui';

export const Route = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  beforeLoad: async ({ context }) => ({ me: await context.queryClient.ensureQueryData(whoAmIOptions()) }),
  component: Shell,
  errorComponent: ({ error }) => (
    <div className="page">
      <ErrorBox error={error} />
    </div>
  ),
});

function Shell() {
  const { me } = Route.useRouteContext();
  const links = [
    { to: '/', label: 'Map', icon: MapIcon },
    { to: '/nodes', label: 'New nodes', icon: Sparkles },
    ...(me.role === 'admin'
      ? [
          { to: '/datasources', label: 'Datasources', icon: Database },
          { to: '/audit', label: 'Audit log', icon: ScrollText },
        ]
      : []),
    { to: '/settings', label: 'Settings', icon: Settings },
  ] as const;
  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="brand">
          <span className="logo" />
          <b>ArcFlow</b>
        </div>
        <nav>
          {links.map(({ to, label, icon: Icon }) => (
            <Link key={to} to={to} activeOptions={{ exact: to === '/', includeSearch: false }} title={label}>
              <Icon size={18} strokeWidth={1.75} />
              <span>{label}</span>
            </Link>
          ))}
        </nav>
        <div className="me" title={me.subject}>
          <span className="avatar">{me.name.slice(0, 1).toUpperCase()}</span>
          <span>
            {me.name}
            <small>{me.role}</small>
          </span>
        </div>
      </aside>
      <main>
        <Outlet />
      </main>
    </div>
  );
}
