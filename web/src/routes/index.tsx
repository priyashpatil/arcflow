import { createFileRoute } from '@tanstack/react-router';

// The map itself renders in the root shell; "/" is the map with no page over it.
export const Route = createFileRoute('/')({ component: () => null });
