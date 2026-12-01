// Tiny DOM helpers, icons, toasts and modals. No framework.

/** h('div.cls#id', {attrs/on*}, ...children) */
export function h(tag, props, ...children) {
  const m = /^([a-z0-9-]+)?((?:[.#][\w-]+)*)$/i.exec(tag) || [];
  const el = document.createElement(m[1] || 'div');
  for (const part of (m[2] || '').match(/[.#][\w-]+/g) || []) {
    if (part[0] === '.') el.classList.add(part.slice(1));
    else el.id = part.slice(1);
  }
  if (props && (typeof props !== 'object' || props instanceof Node || Array.isArray(props))) {
    children.unshift(props);
    props = null;
  }
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2).toLowerCase(), v);
    else if (k === 'class') el.className += (el.className ? ' ' : '') + v;
    else if (k === 'style' && typeof v === 'object') Object.assign(el.style, v);
    else if (k === 'dataset') Object.assign(el.dataset, v);
    else if (k in el && k !== 'list' && typeof v !== 'string') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  append(el, children);
  return el;
}

function append(el, children) {
  for (const c of children) {
    if (c == null || c === false) continue;
    if (Array.isArray(c)) append(el, c);
    else el.append(c instanceof Node ? c : String(c));
  }
}

export function clear(el, ...children) {
  el.replaceChildren();
  append(el, children);
  return el;
}

// ---- icons (inline stroke/fill SVG, aria-hidden) ----
const P = {
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  play: '<path d="M7 4.5v15l13-7.5z" fill="currentColor" stroke="none"/>',
  pause: '<path d="M7 5h4v14H7zM13 5h4v14h-4z" fill="currentColor" stroke="none"/>',
  prev: '<path d="M6 5h2v14H6zM20 5v14L9 12z" fill="currentColor" stroke="none"/>',
  next: '<path d="M16 5h2v14h-2zM4 5v14l11-7z" fill="currentColor" stroke="none"/>',
  search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>',
  lyrics: '<path d="M4 6h16M4 12h10M4 18h7"/>',
  queue: '<path d="M4 6h12M4 12h12M4 18h8M18 14v6l4-3z"/>',
  download: '<path d="M12 4v11M7 10l5 5 5-5M5 20h14"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  close: '<path d="M6 6l12 12M18 6 6 18"/>',
  down: '<path d="m6 9 6 6 6-6"/>',
  lock: '<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>',
  moon: '<path d="M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5z"/>',
  auto: '<circle cx="12" cy="12" r="8"/><path d="M12 4a8 8 0 0 1 0 16z" fill="currentColor"/>',
  logout: '<path d="M15 4h4v16h-4M10 8l-4 4 4 4M6 12h10"/>',
  shuffle: '<path d="M16 3h5v5M4 20 21 3M21 16v5h-5M15 15l6 6M4 4l5 5"/>',
  repeat: '<path d="M17 2l4 4-4 4M3 11V9a3 3 0 0 1 3-3h15M7 22l-4-4 4-4M21 13v2a3 3 0 0 1-3 3H3"/>',
  disc: '<circle cx="12" cy="12" r="9"/><circle cx="12" cy="12" r="2.5"/>',
  wave: '<path d="M2 12a10 10 0 0 1 20 0M6 12a6 6 0 0 1 12 0"/><circle cx="12" cy="12" r="1.5" fill="currentColor"/>',
  folder: '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>',
  trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/>',
  sync: '<path d="M20 11a8 8 0 0 0-14.3-4.9L4 8M4 4v4h4M4 13a8 8 0 0 0 14.3 4.9L20 16M20 20v-4h-4"/>',
  link: '<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/>',
  volume: '<path d="M4 9h4l5-4v14l-5-4H4z"/><path d="M16 9a4 4 0 0 1 0 6"/>',
  mute: '<path d="M4 9h4l5-4v14l-5-4H4z"/><path d="M17 9l5 6M22 9l-5 6"/>',
  heart: '<path d="M12 20s-7-4.4-7-10a4 4 0 0 1 7-2.6A4 4 0 0 1 19 10c0 5.6-7 10-7 10z"/>',
  thumbdown: '<path d="M10 15v4a3 3 0 0 0 3 3l4-9V2H5.7a2 2 0 0 0-2 1.7l-1.4 9A2 2 0 0 0 4.3 15zM17 2h3v11h-3"/>',
  more: '<circle cx="5" cy="12" r="1.6" fill="currentColor"/><circle cx="12" cy="12" r="1.6" fill="currentColor"/><circle cx="19" cy="12" r="1.6" fill="currentColor"/>',
};

export function icon(name, size = 18) {
  const span = document.createElement('span');
  span.style.display = 'inline-flex';
  span.setAttribute('aria-hidden', 'true');
  span.innerHTML = `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">${P[name] || ''}</svg>`;
  return span;
}

export function iconButton(name, label, onClick, cls = '') {
  return h('button.ib' + (cls ? '.' + cls.split(' ').join('.') : ''), { type: 'button', 'aria-label': label, title: label, onClick }, icon(name));
}

// ---- formatting ----
export function fmtTime(sec) {
  if (!isFinite(sec) || sec < 0) sec = 0;
  const m = Math.floor(sec / 60);
  const s = Math.floor(sec % 60);
  return `${m}:${String(s).padStart(2, '0')}`;
}
export const fmtMs = (ms) => (ms ? fmtTime(ms / 1000) : '');
export function fmtBytes(n) {
  if (!n) return '';
  const u = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${u[i]}`;
}
export function fmtDate(s) {
  if (!s) return '';
  const d = new Date(s);
  if (isNaN(d)) return s;
  const pad = (x) => String(x).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
export const QUALITY_LABEL = { standard: '标准', high: '高品', lossless: '无损', hires: 'Hi-Res' };
export const QUALITIES = ['standard', 'high', 'lossless', 'hires'];

export function artistNames(track) {
  return (track?.artists || []).map((a) => a.name).filter(Boolean).join(' / ');
}

/** Cover element: <img> with graceful fallback to a disc icon. */
export function cover(src, size = 56, cls = '') {
  const box = h('div.cover' + (cls ? '.' + cls : ''), { style: { width: size + 'px', height: size + 'px' } });
  if (src) {
    const img = h('img', { src, alt: '', loading: 'lazy', decoding: 'async', referrerPolicy: 'no-referrer' });
    img.addEventListener('error', () => { img.remove(); box.append(icon('disc', Math.round(size * 0.4))); });
    box.append(img);
  } else {
    box.append(icon('disc', Math.round(size * 0.4)));
  }
  return box;
}

// ---- toasts ----
let toastHost;
export function toast(msg, kind = '', ms = 0) {
  if (!toastHost) {
    toastHost = h('div.toasts', { role: 'status', 'aria-live': 'polite' });
    document.body.append(toastHost);
  }
  const t = h('div.toast.panel' + (kind ? '.' + kind : ''), msg);
  toastHost.append(t);
  setTimeout(() => t.remove(), ms || (kind === 'err' ? 6000 : 3200));
}

// ---- modal ----
/** Opens a modal; build(close) returns the body nodes. Resolves with close(value). */
export function modal(title, build) {
  return new Promise((resolve) => {
    const prev = document.activeElement;
    let done = false;
    const close = (value) => {
      if (done) return;
      done = true;
      scrim.remove();
      document.removeEventListener('keydown', onKey);
      prev?.focus?.();
      resolve(value);
    };
    const onKey = (e) => { if (e.key === 'Escape') close(undefined); };
    const box = h('div.modal.panel', { role: 'dialog', 'aria-modal': 'true', 'aria-label': title },
      h('h3', title), build(close));
    const scrim = h('div.scrim', { onClick: (e) => { if (e.target === scrim) close(undefined); } }, box);
    document.body.append(scrim);
    document.addEventListener('keydown', onKey);
    (box.querySelector('[autofocus]') || box.querySelector('input,textarea,select,.btn.primary,button'))?.focus();
  });
}

export async function confirmDialog(title, message, okLabel = '确定') {
  return modal(title, (close) => [
    h('p.muted', { style: { margin: 0, lineHeight: 1.5 } }, message),
    h('div.foot',
      h('button.btn', { type: 'button', onClick: () => close(false) }, '取消'),
      h('button.btn.primary', { type: 'button', onClick: () => close(true) }, okLabel)),
  ]);
}

export function promptDialog(title, { label = '', value = '', placeholder = '', multiline = false, okLabel = '确定', hint = '' } = {}) {
  return modal(title, (close) => {
    const input = multiline
      ? h('textarea.field', { placeholder, 'aria-label': label || title, autofocus: true, spellcheck: false, autocomplete: 'off' }, value)
      : h('input.field', { value, placeholder, 'aria-label': label || title, autofocus: true });
    const form = h('form.stack', { onSubmit: (e) => { e.preventDefault(); close(input.value); } },
      label ? h('label.muted', label) : null,
      input,
      hint ? h('div.muted', { style: { fontSize: '13px', lineHeight: 1.5 } }, hint) : null,
      h('div.foot',
        h('button.btn', { type: 'button', onClick: () => close(null) }, '取消'),
        h('button.btn.primary', { type: 'submit' }, okLabel)));
    return form;
  });
}

/** Debounce helper. */
export function debounce(fn, ms) {
  let t;
  return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); };
}
