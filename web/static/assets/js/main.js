// MusicNest web app entry: auth bootstrap, shell, routes.

import { h, clear, icon, toast } from './ui.js';
import { get, post, setCsrf, setUnauthorizedHandler, ApiError, errorText } from './api.js';
import { state, emit, on, isAdmin, isAnonymous } from './store.js';
import { route, fallback, start, navigate, onRouteChange } from './router.js';
import * as theme from './theme.js';
import { startEvents, stopEvents } from './events.js';
import { mountPlayerBar } from './playerbar.js';
import * as player from './player.js';
import { initRadio } from './radio.js';
import { loginPage } from './pages/login.js';
import { searchPage } from './pages/search.js';
import { libraryPage } from './pages/library.js';
import { playlistsPage, playlistDetailPage } from './pages/playlists.js';
import { downloadsPage, refreshDownloadBadge } from './pages/downloads.js';
import { adminPage } from './pages/admin.js';
import { chartsPage, chartDetailPage } from './pages/charts.js';
import { radioPage } from './pages/station.js';

const ASSET = `/assets/${window.MN_VERSION}/`;
const app = document.getElementById('app');
let shell = null;   // { main, nav, themeBtn }
let pageCleanup = null;

theme.apply();

// ---------- auth ----------

async function loadSession() {
  try {
    const me = await get('/auth/me', null, { quiet401: true });
    state.me = me;
    setCsrf(me.csrf_token);
    return true;
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) return false;
    throw err;
  }
}

async function afterLogin() {
  try {
    const p = await get('/platforms');
    state.platforms = p.platforms || [];
    state.defaultPlatform = p.default_platform || state.platforms[0]?.name || '';
  } catch (err) {
    toast('读取平台列表失败：' + errorText(err), 'err');
  }
  buildShell();
  startEvents();
  initRadio();
  refreshDownloadBadge();
  emit('auth', state.me);
}

export async function logout() {
  try { await post('/auth/logout'); } catch { /* session may already be gone */ }
  setCsrf('');
  state.me = null;
  stopEvents();
  teardownShell();
  // WebAuthMode=admin: logging out returns to the open (anonymous) pages.
  if (await loadSession().catch(() => false) && isAnonymous()) {
    await afterLogin();
    navigate('/', { replace: true });
    return;
  }
  state.me = null;
  navigate('/login', { replace: true });
}

let redirecting = false;
setUnauthorizedHandler(() => {
  if (redirecting || location.pathname === '/login') return;
  redirecting = true;
  setCsrf('');
  state.me = null;
  stopEvents();
  teardownShell();
  const back = location.pathname + location.search;
  navigate('/login?next=' + encodeURIComponent(back), { replace: true }).finally(() => { redirecting = false; });
  toast('登录已过期，请重新登录');
});

// ---------- shell ----------

const NAV = [
  { href: '/', label: '搜索', match: (p) => p === '/' || p.startsWith('/search') },
  { href: '/library', label: '音乐库', match: (p) => p.startsWith('/library') },
  { href: '/playlists', label: '歌单', match: (p) => p.startsWith('/playlists') },
  { href: '/charts', label: '榜单', match: (p) => p.startsWith('/charts') },
  { href: '/radio', label: '电台', match: (p) => p.startsWith('/radio'), radio: true },
  { href: '/downloads', label: '下载', match: (p) => p.startsWith('/downloads'), badge: true },
  { href: '/admin/accounts', label: '管理', match: (p) => p.startsWith('/admin'), admin: true },
];

function buildShell() {
  if (shell) return;
  const nav = h('nav.nav', { 'aria-label': '主导航' });
  const themeBtn = h('button.ib.ghost', { type: 'button', onClick: () => { const m = theme.cycleMode(); toast('皮肤：' + theme.MODE_LABEL[m]); } });
  const logoutBtn = isAnonymous()
    ? h('a.btn.sm', { href: '/login?next=' + encodeURIComponent('/admin/accounts'), title: '管理员登录' }, icon('lock', 14), '登录')
    : h('button.ib.ghost', { type: 'button', 'aria-label': '退出登录', title: '退出登录', onClick: logout }, icon('logout'));
  const top = h('header.topbar.panel',
    h('a.brand', { href: '/' }, h('img', { src: ASSET + 'icon.svg', alt: '' }), 'MusicNest'),
    nav,
    h('div.top-actions', themeBtn, logoutBtn));
  const main = h('main.page', { id: 'main' });
  clear(app, top, main);
  shell = { main, nav, themeBtn };
  mountPlayerBar(app);
  renderNav(location.pathname);
  renderThemeBtn();
}

function teardownShell() {
  pageCleanup?.();
  pageCleanup = null;
  shell = null;
  document.querySelectorAll('.player, .sheet, .np').forEach((el) => el.remove());
  document.body.style.overflow = '';
}

function renderThemeBtn() {
  if (!shell) return;
  const m = theme.getMode();
  clear(shell.themeBtn, icon(theme.MODE_ICON[m]));
  const label = `皮肤：${theme.MODE_LABEL[m]}（点击切换）`;
  shell.themeBtn.setAttribute('aria-label', label);
  shell.themeBtn.title = label;
}
theme.onThemeChange(renderThemeBtn);

function renderNav(path) {
  if (!shell) return;
  clear(shell.nav, NAV.filter((n) => (!n.admin || isAdmin() || (isAnonymous() && state.me?.admin_login_available)) && (!n.radio || state.radioEnabled)).map((n) => {
    const cur = n.match(path);
    return h('a' + (cur ? '.cur' : ''), { href: n.href, 'aria-current': cur ? 'page' : null },
      n.admin ? icon('lock', 14) : null,
      n.label,
      n.badge && state.activeDownloads ? h('span.badge', ' · ' + state.activeDownloads) : null);
  }));
}
on('downloads:count', () => renderNav(location.pathname));
on('radio', () => renderNav(location.pathname));
onRouteChange((p) => renderNav(p));

// ---------- routing ----------

function page(render, { admin = false, narrow = false } = {}) {
  return async (ctx) => {
    if (!state.me) {
      const ok = await loadSession().catch(() => false);
      if (!ok) { navigate('/login?next=' + encodeURIComponent(ctx.path + location.search), { replace: true }); return; }
      await afterLogin();
    }
    buildShell();
    pageCleanup?.();
    pageCleanup = null;
    const main = shell.main;
    main.className = 'page' + (narrow ? ' narrow' : '');
    window.scrollTo(0, 0);
    if (admin && !isAdmin() && isAnonymous()) {
      navigate('/login?next=' + encodeURIComponent(ctx.path + location.search), { replace: true });
      return;
    }
    if (admin && !isAdmin()) {
      clear(main, h('div.tile.notice', h('h1.title', '没有权限'), h('p.lead', '该页面只对管理员开放。当前是 listener 会话。')));
      return;
    }
    clear(main);
    try {
      pageCleanup = (await render(main, ctx)) || null;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return;
      clear(main, h('div.tile.notice.danger', '页面加载失败：' + errorText(err)));
    }
  };
}

route('/login', async (ctx) => {
  // An anonymous visitor (WebAuthMode=admin) comes here to log in as admin.
  if ((state.me || await loadSession().catch(() => false)) && !isAnonymous()) {
    if (!shell) await afterLogin();
    navigate(safeNext(ctx.query.get('next')), { replace: true });
    return;
  }
  const anonymous = isAnonymous();
  teardownShell();
  loginPage(app, { anonymous }, async (me) => {
    state.me = me;
    setCsrf(me.csrf_token);
    teardownShell();
    await afterLogin();
    navigate(safeNext(ctx.query.get('next')), { replace: true });
  });
});
route('/', page(searchPage));
route('/search', page(searchPage));
route('/library', page(libraryPage));
route('/playlists', page(playlistsPage));
route('/playlists/:id', page(playlistDetailPage));
route('/charts', page(chartsPage));
route('/charts/:platform/:id', page(chartDetailPage));
route('/radio', page(radioPage));
route('/downloads', page(downloadsPage, { narrow: true }));
route('/admin', (ctx) => navigate('/admin/accounts', { replace: true }));
route('/admin/:tab', page(adminPage, { admin: true }));
fallback(page((main) => {
  clear(main, h('div.tile.notice', h('h1.title', '页面不存在'), h('p.lead', h('a.accent', { href: '/' }, '返回搜索 ›'))));
}));

function safeNext(next) {
  return next && next.startsWith('/') && !next.startsWith('//') && !next.startsWith('/login') ? next : '/';
}

// ---------- boot ----------

player.restore();
start();

if ('serviceWorker' in navigator && (location.protocol === 'https:' || location.hostname === 'localhost' || location.hostname === '127.0.0.1')) {
  // Service workers need a secure context: https, or localhost. Plain-http LAN
  // addresses (http://192.168.x.x) run fine without one.
  navigator.serviceWorker.register('/sw.js').catch((e) => console.warn('sw register failed', e));
}

window.addEventListener('unhandledrejection', (e) => {
  if (e.reason instanceof ApiError && e.reason.status === 401) e.preventDefault();
});
