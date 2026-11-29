// Search (multi-platform), quality picker, link resolve, playlist import.

import { h, clear, icon, toast, QUALITIES, QUALITY_LABEL } from '../ui.js';
import { get, post, errorText, ApiError } from '../api.js';
import { state, prefs, platformName } from '../store.js';
import { navigate } from '../router.js';
import * as P from '../player.js';
import { onlineTrackRow, errorNotice } from './common.js';
import { targetSettingChips } from '../download.js';

const LINK_RE = /^(https?:\/\/|[a-z]+:\/\/)|(\.com|\.cn|\.net|\.tv)\//i;

export function searchPage(main, { query }) {
  const searchable = state.platforms.filter((p) => p.search);
  let selected = new Set((query.get('p') || prefs.get('searchPlatforms', []).join(',')).split(',').filter((n) => searchable.some((p) => p.name === n)));
  let quality = prefs.get('dlQuality', 'lossless');
  let ctl = null;

  const input = h('input.field', { id: 'q', type: 'search', enterkeyhint: 'search', autocomplete: 'off', value: query.get('q') || '', placeholder: '搜索歌曲、歌手，或粘贴歌曲链接' });
  const results = h('section.stack', { 'aria-live': 'polite' });
  const platformChips = h('div.chips', { role: 'group', 'aria-label': '搜索平台' });
  const qualityChips = h('div.chips', { role: 'group', 'aria-label': '下载音质' });

  function renderPlatformChips() {
    clear(platformChips,
      h('button.chip', { type: 'button', 'aria-pressed': String(selected.size === 0), onClick: () => { selected.clear(); savePlatforms(); } }, '全部平台'),
      searchable.map((p) => h('button.chip', {
        type: 'button', 'aria-pressed': String(selected.has(p.name)),
        title: p.online_play === 'download_required' ? '该平台需先下载再播放' : '',
        onClick: () => { selected.has(p.name) ? selected.delete(p.name) : selected.add(p.name); savePlatforms(); },
      }, p.display_name || p.name)));
  }
  function savePlatforms() {
    prefs.set('searchPlatforms', [...selected]);
    renderPlatformChips();
    if (input.value.trim()) run();
  }
  function renderQualityChips() {
    clear(qualityChips,
      h('span.muted', { style: { fontSize: '14px', alignSelf: 'center', marginRight: '4px' } }, '下载音质'),
      QUALITIES.map((q) => h('button.chip', { type: 'button', 'aria-pressed': String(q === quality), onClick: () => { quality = q; prefs.set('dlQuality', q); renderQualityChips(); } }, QUALITY_LABEL[q])));
  }

  async function run({ push = true } = {}) {
    const q = input.value.trim();
    if (!q) { clear(results); return; }
    if (push) {
      const qs = new URLSearchParams({ q });
      if (selected.size) qs.set('p', [...selected].join(','));
      history.replaceState({}, '', '/?' + qs.toString());
    }
    ctl?.abort();
    ctl = new AbortController();
    const signal = ctl.signal;
    clear(results, h('div.empty', LINK_RE.test(q) ? '正在解析链接…' : '正在搜索…'));
    try {
      if (LINK_RE.test(q)) await resolveLink(q, signal);
      else await search(q, signal);
    } catch (err) {
      if (err.name === 'AbortError') return;
      clear(results, errorNotice(err));
    }
  }

  async function search(q, signal) {
    const data = await get('/search', { q, platform: [...selected].join(','), limit: 20 }, { signal });
    const groups = data.results || [];
    const nodes = [];
    let total = 0;
    for (const g of groups) {
      const tracks = g.tracks || [];
      total += tracks.length;
      if (!tracks.length && !g.error) continue;
      nodes.push(h('div.result-head',
        h('h2.sub', `${platformName(g.platform)} · ${g.error ? '出错' : tracks.length + ' 条结果'}`),
        tracks.length ? h('button.btn.acc', { type: 'button', onClick: () => playAll(tracks) }, icon('play', 16), '播放全部') : null));
      if (g.error) nodes.push(h('div.tile.notice', h('span.danger', errorText(new ApiError(0, g.error.code, g.error.message)))));
      for (const t of tracks) nodes.push(onlineTrackRow(t, { list: tracks }));
    }
    clear(results, total || nodes.length ? nodes : h('div.empty', `没有找到「${q}」`));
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

  function playAll(tracks) {
    const items = tracks.filter((t) => state.platforms.find((p) => p.name === t.platform)?.online_play !== 'download_required').map(P.fromTrack);
    if (!items.length) { toast('这些曲目需要先下载才能播放', 'err'); return; }
    P.playList(items, 0);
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

  clear(main,
    h('section.hero',
      h('h1', '搜索，下载，播放。'),
      h('p', '多个平台一处搜索。在线直接听，下载即刮削好标签、封面与歌词。'),
      form, platformChips, qualityChips, targetSettingChips()),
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
  if (input.value) run({ push: false });
  else input.focus();
  return () => ctl?.abort();
}
