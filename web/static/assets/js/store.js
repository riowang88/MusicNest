// Global app state with a minimal pub/sub.

const listeners = new Map();

export const state = {
  me: null,            // { role, auth, csrf_token, expires_at }
  platforms: [],       // from /api/platforms
  defaultPlatform: '',
  activeDownloads: 0,  // queued + running, for the nav badge
};

export function on(event, fn) {
  if (!listeners.has(event)) listeners.set(event, new Set());
  listeners.get(event).add(fn);
  return () => listeners.get(event)?.delete(fn);
}

export function emit(event, payload) {
  for (const fn of listeners.get(event) || []) {
    try { fn(payload); } catch (e) { console.error(e); }
  }
}

export const isAdmin = () => state.me?.role === 'admin';
/** Visitor without login (server WebAuthMode=admin). */
export const isAnonymous = () => state.me?.auth === 'anonymous';

export function platformName(name) {
  const p = state.platforms.find((x) => x.name === name);
  return p?.display_name || name;
}

export function platformInfo(name) {
  return state.platforms.find((x) => x.name === name) || null;
}

// localStorage wrapper that never throws (private mode, blocked storage).
export const prefs = {
  get(key, fallback) {
    try {
      const v = localStorage.getItem('mn.' + key);
      return v == null ? fallback : JSON.parse(v);
    } catch { return fallback; }
  },
  set(key, value) {
    try { localStorage.setItem('mn.' + key, JSON.stringify(value)); } catch { /* ignore */ }
  },
};
