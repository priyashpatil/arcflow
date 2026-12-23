import { useEffect, useState, type ReactNode } from 'react';
import { hasAuthParams, useAuth } from 'react-oidc-context';
import { client } from './api/client.gen';

// The current access token, read by the API client and the SSE stream.
let token: string | undefined;
let reauth = () => {};
let logout = () => {};

export const accessToken = () => token;
export const signinAgain = () => reauth();
export const signout = () => logout();

// The server reads list parameters as one comma-separated value.
client.setConfig({ querySerializer: { array: { explode: false, style: 'form' } } });
client.interceptors.request.use((req) => {
  if (token) req.headers.set('Authorization', `Bearer ${token}`);
  return req;
});
client.interceptors.response.use((res) => {
  if (res.status === 401) reauth();
  return res;
});

const lastSignin = 'arcflow.signin';
const signedOut = 'arcflow.signed-out';

// returnPath is where to land after sign-in: this page, without the
// parameters of a sign-in callback.
function returnPath() {
  const u = new URL(location.href);
  for (const p of ['code', 'state', 'error', 'error_description', 'iss', 'session_state']) u.searchParams.delete(p);
  return u.pathname + u.search;
}

// AuthGate signs the user in with OIDC (PKCE) before rendering the app.
export function AuthGate({ children }: { children: ReactNode }) {
  const auth = useAuth();
  const [rejected, setRejected] = useState(false);
  token = auth.user?.access_token;
  const signin = () => {
    sessionStorage.removeItem(signedOut);
    sessionStorage.setItem(lastSignin, String(Date.now()));
    void auth.signinRedirect({ state: returnPath() });
  };
  // A token the server rejects right after signing in would otherwise send
  // the browser back and forth to the identity provider.
  reauth = () => {
    if (Date.now() - Number(sessionStorage.getItem(lastSignin)) < 60_000) setRejected(true);
    else signin();
  };

  logout = () => {
    sessionStorage.setItem(signedOut, '1');
    void auth.signoutRedirect({ post_logout_redirect_uri: location.origin + '/' });
  };

  const needsSignin =
    !sessionStorage.getItem(signedOut) &&
    !hasAuthParams() && !auth.isAuthenticated && !auth.activeNavigator && !auth.isLoading && !auth.error;
  useEffect(() => {
    if (needsSignin) signin();
  }, [needsSignin]);

  if (auth.error || rejected) {
    return (
      <div className="splash">
        <h1>Sign-in failed</h1>
        <p>{auth.error?.message ?? 'ArcFlow did not accept the token from your identity provider.'}</p>
        <button className="btn primary" onClick={signin}>
          Try again
        </button>
      </div>
    );
  }
  if (!auth.isAuthenticated && sessionStorage.getItem(signedOut)) {
    return (
      <div className="splash">
        <h1>Signed out</h1>
        <button className="btn primary" onClick={signin}>
          Sign in
        </button>
      </div>
    );
  }
  if (!auth.isAuthenticated) return <div className="splash">Signing in...</div>;
  return children;
}
