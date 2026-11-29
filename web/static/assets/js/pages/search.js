// Search: one tab per platform (each searched on its own, shown as it
// arrives), multi-select with batch play / add / download, search history in
// localStorage, and the last result kept in memory so leaving the page and
// coming back does not search again. Also link resolve and playlist import.

import { h, clear, icon, toast, QUALITIES, QUALITY_LABEL } from '../ui.js';
import { get, post, errorText, ApiError } from '../api.js';
import { state, prefs, platformName, isAdmin } from '../store.js';
import { navigate } from '../router.js';
import * as P from '../player.js';
import { onlineTrackRow, errorNotice, addToPlaylistDialog } from './common.js';
import { targetSettingChips, targetSetting, downloadMany } from '../download.js';

const LINK_RE = /^(https?:\/\/|[a-z]+:\/\/)|(\.com|\.cn|\.net|\.tv)\//i;
const SEARCH_LIMIT = 30;
const HISTORY_KEY = 'searchHistory';
const HISTORY_MAX = 20;

// Survives page changes (module scope), not reloads.
let last = null; // { q, names, tabs: Map(name → TabState), active, userPicked, scrollY }

/** TabState: { status: 'loading'|'ok'|'error', tracks, error, selected: Set(trackId) } */

export function searchHistory() {
  const v = prefs.get(HISTORY_KEY, []);
  return Array.isArray(v) ? v.filter((x) => typeof x === 'string' && x.trim()).slice(0, HISTORY_MAX) : [];
}

export function rememberSearch(q) {
  q = q.trim();
  if (!q) return;
  const rest = searchHistory().filter((x) => x.toLowerCase() !== q.toLowerCase());
  prefs.set(HISTORY_KEY, [q, ...rest].slice(0, HISTORY_MAX));
}

function searchablePlatforms() {
  const list = state.platforms.filter((p) => p.search);
  // Default platform first, then the rest in list order (server sorts by name).
  const def = state.defaultPlatform;
  return [...list.filter((p) => p.name === def), ...list.filter((p) => p.name !== def)];
}

/** Error → short tab badge and kind. */
function classifyError(err) {
  const code = err?.code || '';
  const msg = String(err?.message || '');
  if (code === 'platform_auth_required') return { badge: '未登录', kind: 'login' };
  if (/deadline exceeded|timeout|timed out/i.test(msg)) return { badge: '超时', kind: 'timeout' };
  if (code === 'platform_rate_limited') return { badge: '限流', kind: 'error' };
  return { badge: '出错', kind: 'error' };
}

export function searchPage(main, { query }) {
  const searchable = searchablePlatforms();
  let selectedPlatforms = new Set((query.get('p') || prefs.get('searchPlatforms', []).join(',')).split(',').filter((n) => searchable.some((p) => p.name === n)));
  let quality = prefs.get('dlQuality', 'lossless');
  let ctl = null;

  const urlQ = query.get('q') || '';
  // Coming back to "/" without ?q= shows the last search again.
  const restoreFromCache = last && (urlQ === '' || urlQ === last.q);
  const input = h('input.field', { id: 'q', type: 'search', enterkeyhint: 'search', autocomplete: 'off', value: urlQ || (restoreFromCache ? last.q : ''), placeholder: '搜索歌曲、歌手，或粘贴歌曲链接' });
  const results = h('section.stack.results', { 'aria-live': 'polite' });
  const historyRow = h('div.hist', { role: 'group', 'aria-label': '最近搜索' });
  const platformChips = h('div.chips', { role: 'group', 'aria-label': '搜索平台' });
  const qualityChips = h('div.chips', { role: 'group', 'aria-label': '下载音质' });
  const optsSummary = h('span');

  // ---------- options (platforms, quality, target) ----------

  function platformsToSearch() {
    return searchable.filter((p) => selectedPlatforms.size === 0 || selectedPlatforms.has(p.name)).map((p) => p.name);
  }

  function renderSummary() {
    const plats = selectedPlatforms.size === 0 ? '全部平台' : `${selectedPlatforms.size} 个平台`;
    const tgt = { ask: '每次询问', library: 'NAS 音乐库', browser: '本地设备' }[targetSetting()];
    clear(optsSummary, `${plats} · ${QUALITY_LABEL[quality] || quality} · 下载到 ${tgt}`);
  }

  function renderPlatformChips() {
    clear(platformChips,
      h('button.chip', { type: 'button', 'aria-pressed': String(selectedPlatforms.size === 0), onClick: () => { selectedPlatforms.clear(); savePlatforms(); } }, '全部平台'),
      searchable.map((p) => h('button.chip', {
        type: 'button', 'aria-pressed': String(selectedPlatforms.has(p.name)),
        title: p.online_play === 'download_required' ? '该平台需先下载再播放' : '',
        onClick: () => { selectedPlatforms.has(p.name) ? selectedPlatforms.delete(p.name) : selectedPlatforms.add(p.name); savePlatforms(); },
      }, p.display_name || p.name)));
  }
  function savePlatforms() {
    prefs.set('searchPlatforms', [...selectedPlatforms]);
    renderPlatformChips();
    renderSummary();
    if (input.value.trim()) run();
  }
  /** Stop searching one platform by default (from its error panel). */
  function dropPlatform(name) {
    if (selectedPlatforms.size === 0) selectedPlatforms = new Set(searchable.map((p) => p.name));
    selectedPlatforms.delete(name);
    if (selectedPlatforms.size === 0) selectedPlatforms = new Set(searchable.map((p) => p.name).filter((n) => n !== name));
    toast(`以后不再搜索 ${platformName(name)}（可在「搜索选项」里改回）`);
    savePlatforms();
  }
  function renderQualityChips() {
    clear(qualityChips,
      h('span.muted.opt-label', '下载音质'),
      QUALITIES.map((q) => h('button.chip', { type: 'button', 'aria-pressed': String(q === quality), onClick: () => { quality = q; prefs.set('dlQuality', q); renderQualityChips(); renderSummary(); } }, QUALITY_LABEL[q])));
  }

  // ---------- history ----------

  function renderHistory() {
    const items = searchHistory();
    if (!items.length) { clear(historyRow); historyRow.hidden = true; return; }
    historyRow.hidden = false;
    clear(historyRow,
      h('span.hist-label', icon('clock', 15), '最近搜索'),
      items.slice(0, 10).map((q) => h('button.hist-item', { type: 'button', onClick: () => { input.value = q; run(); } }, q)),
      h('button.hist-clear', { type: 'button', onClick: () => { prefs.set(HISTORY_KEY, []); renderHistory(); } }, '清除'),
      h('span.hist-note', '只保存在本浏览器'));
  }

  // ---------- search ----------

  async function run({ push = true } = {}) {
    const q = input.value.trim();
    if (!q) { clear(results); last = null; return; }
    if (push) {
      const qs = new URLSearchParams({ q });
      if (selectedPlatforms.size) qs.set('p', [...selectedPlatforms].join(','));
      history.replaceState({}, '', '/?' + qs.toString());
    }
    ctl?.abort();
    ctl = new AbortController();
    const signal = ctl.signal;
    if (LINK_RE.test(q)) {
      last = null;
      clear(results, h('div.empty', '正在解析链接…'));
      try { await resolveLink(q, signal); } catch (err) {
        if (err.name === 'AbortError') return;
        clear(results, errorNotice(err));
      }
      return;
    }
    rememberSearch(q);
    renderHistory();
    const names = platformsToSearch();
    if (!names.length) { clear(results, h('div.empty', '没有可搜索的平台')); return; }
    last = { q, names, tabs: new Map(names.map((n) => [n, { status: 'loading', tracks: [], error: null, selected: new Set() }])), active: names[0], userPicked: false, scrollY: 0 };
    renderResults();
    const cur = last;
    names.forEach((name) => searchOne(cur, name, signal));
  }

  async function searchOne(cur, name, signal) {
    const tab = cur.tabs.get(name);
    tab.status = 'loading';
    tab.error = null;
    if (last === cur) renderResults();
    try {
      const data = await get('/search', { q: cur.q, platform: name, limit: SEARCH_LIMIT }, { signal });
      const g = (data.results || []).find((x) => x.platform === name) || { tracks: [] };
      if (g.error) {
        tab.status = 'error';
        tab.error = new ApiError(0, g.error.code, g.error.message);
      } else {
        tab.status = 'ok';
        tab.tracks = g.tracks || [];
      }
    } catch (err) {
      if (err.name === 'AbortError') return;
      tab.status = 'error';
      tab.error = err;
    }
    tab.selected = new Set();
    // Until the user picks a tab, move off an empty or failed first tab to
    // the first platform (in order) that has results.
    if (!cur.userPicked) {
      const active = cur.tabs.get(cur.active);
      if (active.status !== 'loading' && !(active.status === 'ok' && active.tracks.length)) {
        const firstWith = cur.names.find((n) => { const t = cur.tabs.get(n); return t.status === 'ok' && t.tracks.length; });
        if (firstWith) cur.active = firstWith;
      }
    }
    if (last === cur) renderResults();
  }

  // ---------- rendering ----------

  function tabBadge(t) {
    if (t.status === 'loading') return { text: '…', cls: '' };
    if (t.status === 'error') { const c = classifyError(t.error); return { text: c.badge, cls: c.kind === 'login' ? '.warn' : '.bad' }; }
    return { text: String(t.tracks.length), cls: '' };
  }

  function renderResults() {
    if (!last) return;
    const cur = last;
    const tabs = h('div.ptabs', { role: 'tablist', 'aria-label': '搜索平台' },
      cur.names.map((name) => {
        const t = cur.tabs.get(name);
        const b = tabBadge(t);
        const on = name === cur.active;
        const empty = t.status === 'ok' && !t.tracks.length;
        return h('button.ptab' + (on ? '.cur' : '') + (empty ? '.empty' : ''), {
          type: 'button', role: 'tab', 'aria-selected': String(on), id: 'tab-' + name,
          onClick: () => { cur.active = name; cur.userPicked = true; renderResults(); },
        }, platformName(name), h('span.ptab-n' + b.cls, b.text));
      }));
    const t = cur.tabs.get(cur.active);
    clear(results, tabs, h('div', { role: 'tabpanel', 'aria-labelledby': 'tab-' + cur.active }, tabPanel(cur, cur.active, t)));
    // The strip is rebuilt on every update; keep the active tab in view
    // (horizontally only, so results arriving never scroll the page).
    const curEl = tabs.querySelector('.ptab.cur');
    if (curEl && tabs.scrollWidth > tabs.clientWidth) {
      tabs.scrollLeft = Math.max(0, curEl.offsetLeft - tabs.offsetLeft - (tabs.clientWidth - curEl.offsetWidth) / 2);
    }
  }

  function tabPanel(cur, name, t) {
    if (t.status === 'loading') return h('div.empty', `正在搜索 ${platformName(name)}…（每个平台单独返回，先到先显示）`);
    if (t.status === 'error') return errorPanel(cur, name, t);
    if (!t.tracks.length) return h('div.empty', `${platformName(name)} 没有找到「${cur.q}」`);

    const toolbar = h('div.seltool.panel');
    const rows = h('div.stack.tight');
    const renderToolbar = () => {
      const n = t.selected.size;
      const all = n > 0 && n === t.tracks.length;
      const chosen = () => t.tracks.filter((x) => t.selected.has(String(x.id)));
      const allBox = h('input', { type: 'checkbox', id: 'sel-all', checked: all, onChange: () => {
        if (all) t.selected.clear(); else t.tracks.forEach((x) => t.selected.add(String(x.id)));
        renderRows(); renderToolbar();
      } });
      allBox.indeterminate = n > 0 && !all;
      clear(toolbar,
        h('label.selall', { for: 'sel-all' }, allBox, '全选'),
        h('span.selcount' + (n ? '.on' : ''), n ? `已选 ${n} 首` : `共 ${t.tracks.length} 首`),
        h('span.grow'),
        h('button.btn.sm', { type: 'button', disabled: !n, onClick: () => playTracks(chosen()) }, icon('play', 15), '播放所选'),
        h('button.btn.sm', { type: 'button', disabled: !n, onClick: () => {
          const list = chosen();
          addToPlaylistDialog(list.map((x) => ({ platform: x.platform, track_id: String(x.id) })), `${list.length} 首`);
        } }, '加入歌单'),
        h('button.btn.sm.primary', { type: 'button', disabled: !n, onClick: () => {
          downloadMany(chosen().map((x) => ({ platform: x.platform, id: x.id, title: x.title })), { quality });
        } }, icon('download', 15), n ? `下载所选 ${n} 首` : '下载所选'));
    };
    const renderRows = () => {
      clear(rows, t.tracks.map((tr) => onlineTrackRow(tr, {
        list: t.tracks, showPlatform: false,
        select: { checked: t.selected.has(String(tr.id)), onChange: (on) => { on ? t.selected.add(String(tr.id)) : t.selected.delete(String(tr.id)); renderToolbar(); } },
      })));
    };
    renderToolbar();
    renderRows();
    return [toolbar, rows];
  }

  function errorPanel(cur, name, t) {
    const c = classifyError(t.error);
    const pname = platformName(name);
    const retry = h('button.btn.primary', { type: 'button', onClick: () => searchOne(cur, name, ctl?.signal) }, '重试');
    const drop = h('button.btn', { type: 'button', onClick: () => dropPlatform(name) }, '不再搜索这个平台');
    const raw = h('div.mono.err-raw', t.error?.message || '');
    if (c.kind === 'login') {
      return h('div.tile.notice.errpanel',
        h('div.err-title', `${pname} 需要登录后才能搜索`),
        h('div.muted', isAdmin() ? '在「管理 › 平台账号」导入该平台的 Cookie 或扫码登录后即可搜索和下载。' : '需要管理员在「管理 › 平台账号」导入该平台账号。'),
        h('div.row', isAdmin() ? h('a.btn.primary', { href: '/admin/accounts' }, '去平台账号') : retry, drop));
    }
    if (c.kind === 'timeout') {
      return h('div.tile.notice.errpanel',
        h('div.err-title', `${pname} 搜索超时`),
        h('div.muted', `服务器连不上 ${pname} 的接口，常见原因是当前网络到该平台不通。管理员可在「管理 › 平台账号 › ${pname} › 网络」把 API 路由设为代理，再用「测试连接」确认。其他平台的结果不受影响。`),
        raw,
        h('div.row', retry, isAdmin() ? h('a.btn', { href: '/admin/accounts' }, '去设置代理') : null, drop));
    }
    return h('div.tile.notice.errpanel',
      h('div.err-title', `${pname} 搜索出错`),
      h('div.muted', errorText(t.error)),
      h('div.row', retry, drop));
  }

  function playTracks(tracks) {
    const items = tracks.filter((x) => state.platforms.find((p) => p.name === x.platform)?.online_play !== 'download_required').map(P.fromTrack);
    if (!items.length) { toast('这些曲目需要先下载才能播放', 'err'); return; }
    if (items.length < tracks.length) toast(`${tracks.length - items.length} 首需要先下载，已跳过`);
    P.playList(items, 0);
  }

  async function resolveLink(q, signal) {
    try {
      const data = await get('/resolve', { q }, { signal });
      const track = data.track || { platform: data.platform, id: data.track_id, title: `${platformName(data.platform)} ${data.track_id}`, artists: [] };
      clear(results,
        h('div.result-head', h('h2.sub', '链接解析结果')),
        onlineTrackRow(track));
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        clear(results, h('div.tile.notice',
          h('div', { style: { fontSize: '17px', fontWeight: 700 } }, '这不是单曲链接'),
          h('div.muted', { style: { margin: '6px 0 14px' } }, '如果是歌单或专辑链接，可以导入为本地歌单。'),
          h('button.btn.acc', { type: 'button', onClick: () => importPlaylist(q) }, '导入为歌单')));
        return;
      }
      throw err;
    }
  }

  const link = h('input.field', { id: 'import-url', placeholder: 'https://music.163.com/playlist?id=…', style: { maxWidth: '440px', flex: '1 1 260px' } });
  async function importPlaylist(url) {
    url = (url || '').trim();
    if (!url) { link.focus(); return; }
    try {
      toast('正在导入歌单…');
      const data = await post('/playlists/import', { url, name: null });
      const pl = data.playlist || data;
      const n = pl.item_count ?? (data.items || []).length;
      toast(data.incomplete
        ? `已导入「${pl.name}」${n} 首，平台共 ${data.source_track_count ?? '?'} 首，未拉全（可稍后同步）`
        : `已导入「${pl.name}」· ${n} 首`, data.incomplete ? 'err' : '');
      navigate(`/playlists/${pl.id}`);
    } catch (err) {
      toast(`导入失败：${errorText(err)}`, 'err');
    }
  }

  const form = h('form.searchbox', { role: 'search', onSubmit: (e) => { e.preventDefault(); run(); } },
    h('label.sr', { for: 'q' }, '搜索歌曲、歌手或粘贴链接'),
    input,
    h('span.icon', icon('search', 20)),
    h('button.btn.primary', { type: 'submit' }, '搜索'));

  const targetChips = targetSettingChips();
  targetChips.addEventListener('click', () => setTimeout(renderSummary));
  const options = h('details.search-opts',
    h('summary', h('span.muted', '搜索选项：'), optsSummary),
    h('div.search-opts-body', platformChips, qualityChips, targetChips));

  clear(main,
    h('section.hero.compact',
      h('h1', '搜索，下载，播放。'),
      form, historyRow, options),
    results,
    h('div.tile', { style: { marginTop: '28px', padding: '26px', display: 'flex', gap: '20px', alignItems: 'center', flexWrap: 'wrap' } },
      h('div', { style: { flex: '1 1 320px', minWidth: 0 } },
        h('div', { style: { fontSize: '20px', fontWeight: 700 } }, '粘贴歌单或专辑链接'),
        h('div.muted', { style: { marginTop: '6px', lineHeight: 1.5 } }, '导入为本地歌单。未下载的歌曲在线播放，也可以一键整单下载。')),
      h('form.row', { style: { flex: '1 1 420px' }, onSubmit: (e) => { e.preventDefault(); importPlaylist(link.value); } },
        h('label.sr', { for: 'import-url' }, '歌单链接'), link,
        h('button.btn.acc', { type: 'submit' }, '导入'))),
  );
  renderPlatformChips();
  renderQualityChips();
  renderSummary();
  renderHistory();

  if (restoreFromCache) {
    if (!urlQ) {
      const qs = new URLSearchParams({ q: last.q });
      if (selectedPlatforms.size) qs.set('p', [...selectedPlatforms].join(','));
      history.replaceState({}, '', '/?' + qs.toString());
    }
    renderResults();
    // Searches still running when the page was left were aborted: redo those.
    const cur = last;
    ctl = new AbortController();
    for (const [name, t] of cur.tabs) if (t.status === 'loading') searchOne(cur, name, ctl.signal);
    const y = cur.scrollY;
    requestAnimationFrame(() => window.scrollTo(0, y));
  } else if (input.value) {
    run({ push: false });
  } else {
    input.focus();
  }

  return () => {
    ctl?.abort();
    if (last) last.scrollY = window.scrollY;
  };
}
