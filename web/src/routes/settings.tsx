import { useQuery } from '@tanstack/react-query';
import { createFileRoute } from '@tanstack/react-router';
import { useState } from 'react';
import { useAuth } from 'react-oidc-context';
import { getConfigOptions } from '../api/@tanstack/react-query.gen';
import { signout } from '../auth';
import { browserZone, fmtTime, serverTimeZone, setTimeZones, Sheet } from '../components/ui';
import { loadPrefs, savePrefs, type Prefs } from '../prefs';

export const Route = createFileRoute('/settings')({ component: SettingsPage });

function SettingsPage() {
  return (
    <Sheet narrow>
      <SettingsPageBody />
    </Sheet>
  );
}

function SettingsPageBody() {
  const { me } = Route.useRouteContext();
  const cfg = useQuery(getConfigOptions());
  const auth = useAuth();
  const [prefs, setPrefs] = useState(loadPrefs);
  const update = (p: Partial<Prefs>) => {
    const next = { ...prefs, ...p };
    setTimeZones(cfg.data?.time_zone, next.timeZone);
    setPrefs(next);
    savePrefs(next);
  };
  const server = serverTimeZone();
  const zones = ['UTC', ...Intl.supportedValuesOf('timeZone').filter((z) => z !== 'UTC')];
  return (
    <div className="page narrow">
      <header className="page-head">
        <h1>Settings</h1>
      </header>
      <section className="box">
        <h2>Map defaults</h2>
        <p className="muted">Kept in this browser. A link with its own view settings still opens as shared.</p>
        <div className="form">
          <label>
            Flow direction
            <select name="direction" value={prefs.direction} onChange={(e) => update({ direction: e.target.value as Prefs['direction'] })}>
              <option value="auto">From each network (default)</option>
              <option value="right">Left to right</option>
              <option value="down">Top to bottom</option>
              <option value="left">Right to left</option>
              <option value="up">Bottom to top</option>
            </select>
          </label>
          <label>
            Depth
            <select name="depth" value={prefs.depth} onChange={(e) => update({ depth: Number(e.target.value) as Prefs['depth'] })}>
              <option value={1}>1 level</option>
              <option value={2}>2 levels</option>
              <option value={3}>3 levels</option>
            </select>
          </label>
          <label>
            Lens
            <select name="lens" value={prefs.lens} onChange={(e) => update({ lens: e.target.value as Prefs['lens'] })}>
              <option value="architecture">Architecture</option>
              <option value="service">Traffic</option>
              <option value="host">Hosts</option>
            </select>
          </label>
          <label>
            Time zone
            <select name="time-zone" value={prefs.timeZone} onChange={(e) => update({ timeZone: e.target.value })}>
              <option value="">{server ? `Server default (${server})` : `This browser's (${browserZone()})`}</option>
              {server && <option value="browser">This browser's ({browserZone()})</option>}
              {zones.map((z) => (
                <option key={z} value={z}>
                  {z.replaceAll('_', ' ')}
                </option>
              ))}
            </select>
          </label>
        </div>
      </section>
      <section className="box">
        <h2>Signed in</h2>
        <dl className="rows">
          <div>
            <dt>Name</dt>
            <dd>{auth.user?.profile.name ?? auth.user?.profile.preferred_username ?? auth.user?.profile.email ?? me.name ?? me.subject}</dd>
          </div>
          <div>
            <dt>Subject</dt>
            <dd>
              <code>{me.subject}</code>
            </dd>
          </div>
          <div>
            <dt>Role</dt>
            <dd>{me.role}</dd>
          </div>
          <div>
            <dt>Session until</dt>
            <dd>{fmtTime(me.expires_at)}</dd>
          </div>
        </dl>
        <button className="btn" onClick={signout}>
          Sign out
        </button>
      </section>
      <section className="box">
        <h2>About</h2>
        <dl className="rows">
          <div>
            <dt>Version</dt>
            <dd>{cfg.data?.version ?? '-'}</dd>
          </div>
          <div>
            <dt>Icons from</dt>
            <dd>
              <code>{cfg.data?.icon_base ?? '-'}</code>
            </dd>
          </div>
        </dl>
      </section>
    </div>
  );
}
