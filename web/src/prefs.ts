// View preferences kept in the browser; the URL overrides them.
export type Direction = 'right' | 'down' | 'left' | 'up';
export type Lens = 'architecture' | 'service' | 'host';
// hideSystem hides OS services and processes linked only over Unix sockets.
// timeZone is '' for the server's, 'browser' for the browser's own, or an
// IANA name.
export type Prefs = { direction: Direction | 'auto'; depth: 1 | 2 | 3; lens: Lens; hideSystem: boolean; timeZone: string };

const key = 'arcflow.prefs';
export const defaults: Prefs = { direction: 'auto', depth: 1, lens: 'architecture', hideSystem: true, timeZone: '' };

// Prefs saved before version 2 held the then default lens, service, with
// every other change: it is dropped so they get the new default.
export function loadPrefs(): Prefs {
  try {
    const saved = JSON.parse(localStorage.getItem(key) ?? '{}');
    if (!saved.v && saved.lens === 'service') delete saved.lens;
    delete saved.v;
    return { ...defaults, ...saved };
  } catch {
    return defaults;
  }
}

export function savePrefs(p: Prefs) {
  localStorage.setItem(key, JSON.stringify({ ...p, v: 2 }));
}
