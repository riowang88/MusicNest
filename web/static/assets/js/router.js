// History-API router. Routes are matched in order; params come from :name.

const routes = [];
let notFound = null;
let current = null;
let onChange = () => {};

export function route(pattern, handler) {
  const keys = [];
  const re = new RegExp('^' + pattern.replace(/\/:(\w+)/g, (_, k) => { keys.push(k); return '/([^/]+)'; }) + '/?$');
  routes.push({ re, keys, handler, pattern });
}

export function fallback(handler) { notFound = handler; }
export function onRouteChange(fn) { onChange = fn; }
export function currentPath() { return location.pathname; }

export function navigate(path, { replace = false } = {}) {
  if (path === location.pathname + location.search && !replace) return resolve();
  history[replace ? 'replaceState' : 'pushState']({}, '', path);
  return resolve();
}

export function resolve() {
  const path = location.pathname;
  const query = new URLSearchParams(location.search);
  for (const r of routes) {
    const m = r.re.exec(path);
    if (m) {
      const params = {};
      r.keys.forEach((k, i) => { params[k] = decodeURIComponent(m[i + 1]); });
      current = r.pattern;
      onChange(path);
      return r.handler({ params, query, path });
    }
  }
  current = null;
  onChange(path);
  return notFound?.({ path, query });
}

export function start() {
  window.addEventListener('popstate', resolve);
  document.addEventListener('click', (e) => {
    const a = e.target.closest?.('a[href]');
    if (!a || a.target || a.hasAttribute('download') || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    const url = new URL(a.href, location.href);
    if (url.origin !== location.origin || url.pathname.startsWith('/api/')) return;
    e.preventDefault();
    navigate(url.pathname + url.search);
  });
  return resolve();
}
