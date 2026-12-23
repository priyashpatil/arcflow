import { createFileRoute } from '@tanstack/react-router';
import { MapView, type MapSearch } from '../map/Canvas';

const pick = <T extends string | number>(v: unknown, allowed: readonly T[]) =>
  allowed.includes(v as T) ? (v as T) : undefined;

export const Route = createFileRoute('/')({
  validateSearch: (s: Record<string, unknown>): MapSearch => ({
    lens: pick(s.lens, ['service', 'host'] as const),
    depth: pick(Number(s.depth), [1, 2, 3] as const),
    dir: pick(s.dir, ['right', 'down', 'left', 'up'] as const),
    parent: typeof s.parent === 'string' ? s.parent : undefined,
  }),
  component: () => <MapView search={Route.useSearch()} />,
});
