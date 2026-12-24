import '@fontsource-variable/inter';
import '@xyflow/react/dist/style.css';
import './styles.css';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createRouter, defaultStringifySearch, RouterProvider } from '@tanstack/react-router';
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { AuthProvider } from 'react-oidc-context';
import { getConfig } from './api';
import { getConfigQueryKey } from './api/@tanstack/react-query.gen';
import { AuthGate } from './auth';
import { ErrorBox, setTimeZones } from './components/ui';
import { canonicalSearch } from './map/Canvas';
import { loadPrefs } from './prefs';
import { routeTree } from './routeTree.gen';

// Live data comes only over SSE, so nothing refetches on its own.
const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: Infinity,
      refetchOnWindowFocus: false,
      refetchOnReconnect: false,
      retry: (n, err) => n < 1 && !(typeof err === 'object' && err && 'status' in err && Number(err.status) < 500),
    },
  },
});

const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: false,
  // kiosk is a bare flag, ?kiosk, not kiosk=true.
  stringifySearch: (s) => {
    const { kiosk, ...rest } = canonicalSearch(s);
    const q = defaultStringifySearch(rest);
    return kiosk ? `${q || '?'}${q ? '&' : ''}kiosk` : q;
  },
  defaultErrorComponent: ({ error }) => (
    <div className="page">
      <ErrorBox error={error} />
    </div>
  ),
});

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router;
  }
}

const root = createRoot(document.getElementById('root')!);

getConfig({ throwOnError: true }).then(({ data: cfg }) => {
  queryClient.setQueryData(getConfigQueryKey(), cfg);
  setTimeZones(cfg.time_zone, loadPrefs().timeZone);
  root.render(
      <StrictMode>
        <AuthProvider
          authority={cfg.oidc.issuer}
          client_id={cfg.oidc.client_id}
          redirect_uri={location.origin + '/'}
          scope={(cfg.oidc.scopes ?? ['openid']).join(' ')}
          revokeTokensOnSignout
          onSigninCallback={(user) => {
            const s = user?.state;
            const to = typeof s === 'string' && s.startsWith('/') && !s.startsWith('//') ? s : '/';
            history.replaceState(null, '', to);
            router.history.replace(to);
          }}
        >
          <QueryClientProvider client={queryClient}>
            <AuthGate>
              <RouterProvider router={router} />
            </AuthGate>
          </QueryClientProvider>
        </AuthProvider>
      </StrictMode>,
    );
  },
  () => root.render(<div className="splash">Cannot reach the ArcFlow server.</div>),
);
