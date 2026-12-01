// Charts: platform tabs → chart cards → chart detail (play / radio / save / download).

import { h, clear, icon, cover, toast, confirmDialog } from '../ui.js';
import { get, post, errorText } from '../api.js';
import { state, prefs, platformName } from '../store.js';
import { navigate } from '../router.js';
import { startRadio } from '../radio.js';
import * as P from '../player.js';
import { downloadMany } from '../download.js';
import { onlineTrackRow, pageError } from './common.js';

const PAGE = 100;
// Rough size of one downloaded track, only for the confirmation estimate.
const EST_MB_PER_TRACK = 10;

export function chartsPage(main) {
  let platforms = [];
  let current = prefs.get('chartPlatform', '');
  const tabs = h('div.ptabs', { role: 'tablist', 'aria-label': '榜单平台' });
  const body = h('section', { style: { marginTop: '16px' } });
  clear(main,
    h('div.page-head', h('div', h('h1.title', '榜单'), h('p.lead', '各平台的官方排行榜，每天更新。点开榜单可以全部播放、开电台、存为歌单或整榜下载。'))),
    tabs, body);

  function renderTabs() {
    clear(tabs, platforms.map((p) => h('button.ptab' + (p.name === current ? '.cur' : ''), {
      type: 'button', role: 'tab', 'aria-selected': p.name === current ? 'true' : 'false',
      onClick: () => { if (p.name !== current) { current = p.name; prefs.set('chartPlatform', current); load(); } },
    }, p.display_name || platformName(p.name))));
  }

  async function load() {
    clear(body, h('div.empty', '加载中…'));
    try {
      const data = await get('/charts', current ? { platform: current } : null);
      platforms = data.platforms || [];
      current = data.platform;
      renderTabs();
      const groups = data.groups || [];
      if (!groups.length) { clear(body, h('div.tile.notice', '这个平台暂时没有榜单。')); return; }
      clear(body, groups.map((g) => h('div.chart-group',
        h('h2.chart-group-title', g.name || '榜单'),
        h('div.grid.chart-grid', g.charts.map((c) => chartCard(current, c))))));
    } catch (err) {
      if (err.status === 404 && current) { current = ''; prefs.set('chartPlatform', ''); load(); return; }
      if (err.status !== 401) clear(body, h('div.tile.notice', h('span.danger', `读取榜单失败：${errorText(err)}`)));
    }
  }

  load();
}

function chartCard(platform, c) {
  const top = (c.top || []).slice(0, 3);
  return h('a.tile.card.chart-card', { href: `/charts/${encodeURIComponent(platform)}/${encodeURIComponent(c.id)}` },
    h('div.chart-card-head', cover(c.cover_url, 64), h('div.chart-card-title', c.title)),
    top.length
      ? h('ol.chart-top', top.map((t) => h('li.ellipsis', `${t.title}${t.artist ? ' · ' + t.artist : ''}`)))
      : (c.intro ? h('div.muted.clamp.chart-intro', c.intro) : null),
    h('div.row', c.track_count ? h('span.tag', `${c.track_count} 首`) : null, c.updated ? h('span.tag', c.updated) : null));
}

export function chartDetailPage(main, { params }) {
  const platform = params.platform;
  const id = params.id;
  let chart = null;
  let rows = [];          // [{ rank, track, in_library }]
  let loading = false;
  const list = h('div.stack');
  const more = h('div', { style: { marginTop: '12px' } });

  const tracks = () => rows.map((r) => r.track);
  const hasMore = () => chart && rows.length < chart.total;

  async function fetchPage(offset) {
    const data = await get(`/charts/${encodeURIComponent(platform)}/${encodeURIComponent(id)}`, { offset, limit: PAGE });
    if (!chart) chart = data;
    chart.total = data.total;
    const seen = new Set(rows.map((r) => r.track.id));
    const fresh = (data.tracks || []).filter((t) => !seen.has(t.track.id));
    rows.push(...fresh);
    return fresh.length;
  }

  async function loadMore() {
    if (loading || !hasMore()) return;
    loading = true;
    renderMore();
    try {
      if (!await fetchPage(rows.length)) chart.total = rows.length; // platform stopped early
      renderRows();
    } catch (err) {
      toast(`加载失败：${errorText(err)}`, 'err');
    } finally {
      loading = false;
      renderMore();
    }
  }

  function renderRows() {
    const all = tracks();
    clear(list, rows.map((r) => onlineTrackRow(r.track, {
      list: all,
      showPlatform: false,
      extraTags: [
        h('span.tag.rank' + (r.rank <= 3 ? '.cur' : ''), `#${r.rank}`),
        r.in_library ? h('span.tag.good', '已在音乐库') : null,
      ],
    })));
  }

  function renderMore() {
    clear(more, hasMore()
      ? h('button.btn', { type: 'button', disabled: loading, onClick: loadMore }, loading ? '加载中…' : `加载更多（已显示 ${rows.length} / ${chart.total}）`)
      : (rows.length ? h('div.muted', `共 ${rows.length} 首`) : null));
  }

  function render() {
    clear(main,
      h('div', h('a.accent', { href: '/charts' }, '‹ 全部榜单')),
      h('div.page-head.chart-head',
        h('div.chart-head-main',
          cover(chart.cover_url, 120),
          h('div', { style: { minWidth: 0 } },
            h('h1.title', chart.title || '榜单'),
            h('p.lead', `${platformName(platform)} · ${chart.total} 首`),
            chart.intro ? h('p.muted.clamp', { style: { margin: '6px 0 0', maxWidth: '760px', whiteSpace: 'pre-line' }, title: chart.intro }, chart.intro) : null)),
        h('div.row',
          h('button.btn.primary', { type: 'button', disabled: !rows.length, onClick: playAll }, icon('play', 16), '全部播放'),
          state.radioEnabled ? h('button.btn', { type: 'button', onClick: radio }, icon('wave', 16), '以此榜开电台') : null,
          h('button.btn', { type: 'button', disabled: !chart.url, onClick: saveAsPlaylist }, icon('plus', 16), '存为歌单'),
          h('button.btn.acc', { type: 'button', disabled: !rows.length, onClick: downloadAll }, icon('download', 16), '下载整个榜单'))),
      list, more);
    renderRows();
    renderMore();
  }

  function playAll() {
    const items = tracks().map(P.fromTrack);
    if (!items.length) return;
    P.playList(items, 0);
    toast(`开始播放 ${items.length} 首${hasMore() ? `（榜单共 ${chart.total} 首，加载更多后可继续加入）` : ''}`);
  }

  function radio() {
    startRadio({ type: 'chart', platform, id: String(id), title: chart.title }, chart.title);
    navigate('/radio');
  }

  async function saveAsPlaylist() {
    try {
      toast('正在存为歌单…');
      const data = await post('/playlists/import', { url: chart.url, name: `${platformName(platform)} · ${chart.title}` });
      if (data.incomplete) toast(`榜单共 ${data.source_track_count ?? '?'} 首，只存了 ${(data.items || []).length} 首，可稍后同步`, 'err');
      navigate(`/playlists/${(data.playlist || data).id}`);
    } catch (err) {
      toast(`存为歌单失败：${errorText(err)}`, 'err');
    }
  }

  async function downloadAll() {
    try {
      while (hasMore()) {
        toast(`正在读取完整榜单（${rows.length} / ${chart.total}）…`);
        if (!await fetchPage(rows.length)) { chart.total = rows.length; break; }
      }
    } catch (err) {
      toast(`读取完整榜单失败：${errorText(err)}`, 'err');
      return;
    }
    renderRows();
    renderMore();
    const missing = rows.filter((r) => !r.in_library);
    const have = rows.length - missing.length;
    if (!missing.length) { toast('榜单里的歌都已经在音乐库了'); return; }
    const gb = (missing.length * EST_MB_PER_TRACK / 1024).toFixed(1);
    const ok = await confirmDialog('下载整个榜单',
      `将下载 ${missing.length} 首${have ? `，已在音乐库的 ${have} 首会跳过` : ''}。按每首约 ${EST_MB_PER_TRACK} MB 估算，约占 ${gb} GB（实际大小取决于音质）。付费或无版权的歌可能下载失败。`,
      `下载 ${missing.length} 首`);
    if (!ok) return;
    await downloadMany(missing.map((r) => ({ platform: r.track.platform, id: r.track.id, title: r.track.title })));
  }

  (async () => {
    clear(main, h('div.empty', '加载中…'));
    try {
      await fetchPage(0);
      render();
    } catch (err) {
      if (err.status === 404) clear(main, h('div.tile.notice', '榜单不存在。 ', h('a.accent', { href: '/charts' }, '返回榜单 ›')));
      else if (err.status !== 401) clear(main, pageError(err, '榜单'));
    }
  })();
}
