import { useEffect, type ReactNode } from 'react';
import { hasAuthParams, useAuth } from 'react-oidc-context';
import { client } from './api/client.gen';

// The current access token, read by the API client and the SSE stream.
let token: string | undefined;
let reauth = () => {};

export const accessToken = () => token;
export const signinAgain = () => reauth();

client.interceptors.request.use((req) => {
  if (token) req.headers.set('Authorization', `Bearer ${token}`);
  return req;
});
client.interceptors.response.use((res) => {
  if (res.status === 401) reauth();
  return res;
});

// AuthGate signs the user in with OIDC (PKCE) before rendering the app.
export function AuthGate({ children }: { children: ReactNode }) {
  const auth = useAuth();
  token = auth.user?.access_token;
  reauth = () => void auth.signinRedirect({ state: location.pathname + location.search });

  const needsSignin =
    !hasAuthParams() && !auth.isAuthenticated && !auth.activeNavigator && !auth.isLoading && !auth.error;
  useEffect(() => {
    if (needsSignin) reauth();
  }, [needsSignin]);

  if (auth.error) {
    return (
      <div className="splash">
        <h1>Sign-in failed</h1>
        <p>{auth.error.message}</p>
        <button className="btn primary" onClick={reauth}>
          Try again
        </button>
      </div>
    );
  }
  if (!auth.isAuthenticated) return <div className="splash">Signing in...</div>;
  return children;
}
