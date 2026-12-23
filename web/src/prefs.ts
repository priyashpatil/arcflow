// View preferences kept in the browser; the URL overrides them.
export type Direction = 'right' | 'down' | 'left' | 'up';
export type Lens = 'service' | 'host';
export type Prefs = { direction: Direction | 'auto'; depth: 1 | 2 | 3; lens: Lens };

const key = 'arcflow.prefs';
const defaults: Prefs = { direction: 'auto', depth: 1, lens: 'service' };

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
