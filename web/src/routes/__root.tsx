import type { QueryClient } from '@tanstack/react-query';
import { createRootRouteWithContext, Outlet } from '@tanstack/react-router';
import { whoAmIOptions } from '../api/@tanstack/react-query.gen';
import { ErrorBox } from '../components/ui';
import { MapView, type MapSearch } from '../map/Canvas';

const pick = <T extends string | number>(v: unknown, allowed: readonly T[]) =>
  allowed.includes(v as T) ? (v as T) : undefined;

// The map's settings live on the root, so they survive opening a page over it.
export const Route = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  validateSearch: (s: Record<string, unknown>): MapSearch => ({
    lens: pick(s.lens, ['architecture', 'service', 'host'] as const),
    depth: pick(Number(s.depth), [1, 2, 3] as const),
    dir: pick(s.dir, ['right', 'down', 'left', 'up'] as const),
    parent: typeof s.parent === 'string' ? s.parent : undefined,
    expand: typeof s.expand === 'string' && s.expand ? s.expand : undefined,
    orgs: typeof s.orgs === 'string' && s.orgs ? s.orgs : undefined,
    select: typeof s.select === 'string' && s.select ? s.select : undefined,
    replay: pick(Number(s.replay), [15, 60, 360] as const),
    to: typeof s.to === 'string' && !isNaN(Date.parse(s.to)) ? s.to : undefined,
    at: typeof s.at === 'string' && s.at ? s.at : undefined,
    tour: Number.isInteger(Number(s.tour)) && Number(s.tour) >= 3 && Number(s.tour) <= 600 ? Number(s.tour) : undefined,
    // ?kiosk with no value reads as an empty string.
    kiosk: s.kiosk === '' || s.kiosk === true || s.kiosk === 'true' ? true : undefined,
  }),
  beforeLoad: async ({ context }) => ({ me: await context.queryClient.ensureQueryData(whoAmIOptions()) }),
  component: Shell,
  errorComponent: ({ error }) => (
    <div className="page">
      <ErrorBox error={error} />
    </div>
  ),
});

// Shell: the map is always mounted; other pages render over it as sheets.
function Shell() {
  return (
    <div className="app">
      <MapView search={Route.useSearch()}>
        <Outlet />
      </MapView>
    </div>
  );
}
