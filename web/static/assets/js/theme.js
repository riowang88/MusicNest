// Skins: follow prefers-color-scheme unless the user picked one.
// Stored raw (not JSON) under mn.theme so index.html can apply it pre-paint.

const KEY = 'mn.theme';
const media = window.matchMedia('(prefers-color-scheme: light)');
const listeners = new Set();

export function getMode() {
  try {
    const v = localStorage.getItem(KEY);
    return v === 'dark' || v === 'light' ? v : 'auto';
  } catch { return 'auto'; }
}

export function effectiveTheme() {
  const m = getMode();
  if (m !== 'auto') return m;
  return media.matches ? 'light' : 'dark';
}

export function setMode(mode) {
  try {
    if (mode === 'auto') localStorage.removeItem(KEY);
    else localStorage.setItem(KEY, mode);
  } catch { /* ignore */ }
  apply();
}

/** auto → dark → light → auto */
export function cycleMode() {
  const order = ['auto', 'dark', 'light'];
  setMode(order[(order.indexOf(getMode()) + 1) % order.length]);
  return getMode();
}

export function onThemeChange(fn) { listeners.add(fn); return () => listeners.delete(fn); }

export function apply() {
  const m = getMode();
  if (m === 'auto') delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = m;
  const meta = document.getElementById('theme-color');
  if (meta) meta.content = effectiveTheme() === 'light' ? '#DDE5EE' : '#070B12';
  for (const fn of listeners) fn(m);
}

media.addEventListener?.('change', apply);

export const MODE_LABEL = { auto: '跟随系统', dark: '黑肤', light: '白肤' };
export const MODE_ICON = { auto: 'auto', dark: 'moon', light: 'sun' };
