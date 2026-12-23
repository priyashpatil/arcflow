// View preferences kept in the browser; the URL overrides them.
export type Direction = 'right' | 'down' | 'left' | 'up';
export type Lens = 'service' | 'host';
// hideSystem hides OS services and processes linked only over Unix sockets.
// timeZone is '' for the server's, 'browser' for the browser's own, or an
// IANA name.
export type Prefs = { direction: Direction | 'auto'; depth: 1 | 2 | 3; lens: Lens; hideSystem: boolean; timeZone: string };

const key = 'arcflow.prefs';
const defaults: Prefs = { direction: 'auto', depth: 1, lens: 'service', hideSystem: true, timeZone: '' };

export function loadPrefs(): Prefs {
  try {
    return { ...defaults, ...JSON.parse(localStorage.getItem(key) ?? '{}') };
  } catch {
    return defaults;
  }
}

export function savePrefs(p: Prefs) {
  localStorage.setItem(key, JSON.stringify(p));
}
