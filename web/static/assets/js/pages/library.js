// Music library: tracks / albums / artists, search, play from the library stream.

import { h, clear, icon, iconButton, cover, fmtMs, fmtBytes, toast, confirmDialog, debounce, QUALITY_LABEL } from '../ui.js';
import { get, del, errorText } from '../api.js';
import { on, isAdmin, state } from '../store.js';
import { startRadio } from '../radio.js';
import { navigate } from '../router.js';
import * as P from '../player.js';
import { addToPlaylistDialog, markPlaying, pageError, errorNotice } from './common.js';
import { saveLibraryTrack, saveUrl } from '../download.js';

const PAGE = 100;
const GROUP_LIMIT = 5000; // client-side grouping cap when the aggregate endpoints are missing

export function libraryPage(main, { query }) {
  const view = ['tracks', 'albums', 'artists'].includes(query.get('view')) ? query.get('view') : 'tracks';
  const artist = query.get('artist') || '';
  const album = query.get('album') || '';
  const q = query.get('q') || '';
  const sort = query.get('sort') || (album ? 'title' : 'added');

  const setQuery = (patch) => {
    const qs = new URLSearchParams(location.search);
    for (const [k, v] of Object.entries(patch)) { if (v) qs.set(k, v); else qs.delete(k); }
    const s = qs.toString();
    navigate('/library' + (s ? '?' + s : ''), { replace: true });
  };

  const search = h('input.field', { type: 'search', value: q, placeholder: '在音乐库中搜索', 'aria-label': '在音乐库中搜索' });
  search.addEventListener('input', debounce(() => setQuery({ q: search.value.trim() }), 350));
  const sortSel = h('select.field', { 'aria-label': '排序', style: { width: 'auto' }, onChange: (e) => setQuery({ sort: e.target.value }) },
    [['added', '最近添加'], ['title', '标题'], ['artist', '歌手']].map(([v, l]) => h('option', { value: v, selected: v === sort }, l)));
  const summary = h('p.lead');
  const body = h('section.stack');

  const tab = (v, label) => h('button.chip', { type: 'button', 'aria-pressed': String(view === v && !artist && !album), onClick: () => navigate('/library' + (v === 'tracks' ? '' : '?view=' + v)) }, label);
  const crumbs = (artist || album)
    ? h('div.row', h('a.accent', { href: '/library?view=' + (album ? 'albums' : 'artists') }, '‹ ' + (album ? '全部专辑' : '全部歌手')),
        h('span.muted', [artist, album].filter(Boolean).join(' · ')))
    : null;

  clear(main,
    h('div.page-head',
      h('div', h('h1.title', album || artist || '音乐库'), summary),
      h('div.toolbar', search, view === 'tracks' || artist || album ? sortSel : null)),
    h('div.row', { style: { justifyContent: 'space-between' } }, h('div.subnav', tab('tracks', '歌曲'), tab('albums', '专辑'), tab('artists', '歌手')), crumbs),
    body);

  let offset = 0;
  let total = 0;
  let loaded = [];

  async function loadTracks(reset = true) {
    if (reset) { offset = 0; loaded = []; clear(body, h('div.empty', '加载中…')); }
    const data = await get('/library/tracks', { q, artist, album, sort, limit: PAGE, offset });
    const tracks = data.tracks || [];
    total = data.total ?? tracks.length;
    if (album) tracks.sort((a, b) => (a.disc_number || 1) - (b.disc_number || 1) || (a.track_number || 0) - (b.track_number || 0));
    loaded = loaded.concat(tracks);
    offset += tracks.length;
    summary.textContent = total ? `${total} 首` : '';
    if (!loaded.length) {
      clear(body, h('div.tile.notice', q ? `没有匹配「${q}」的曲目` : '音乐库还是空的。去搜索页下载几首歌吧。'));
      return;
    }
    const list = h('div.stack.list-compact');
    loaded.forEach((t, i) => list.append(libraryRow(t, i)));
    clear(body,
      h('div.row', h('button.btn.acc', { type: 'button', onClick: () => P.playList(loaded.map(P.fromLibrary), 0) }, icon('play', 16), '播放全部'),
        h('button.btn', { type: 'button', onClick: () => { const n = P.enqueue(loaded.map(P.fromLibrary)); toast(`已加入队列 ${n} 首`); } }, '加入队列'),
        state.radioEnabled ? h('button.btn', { type: 'button', title: '按播放记录（不足时按音乐库）让 AI 推荐', onClick: () => startRadio({ type: 'history' }, '我的电台') }, icon('wave', 16), '我的 AI 电台') : null,
        album || artist ? h('button.btn', { type: 'button', dataset: { act: 'zip' }, onClick: downloadZip }, icon('download', 16), album ? '整张专辑下载到本地（zip）' : '全部下载到本地（zip）') : null),
      list,
      offset < total ? h('button.btn', { type: 'button', style: { alignSelf: 'center' }, onClick: () => loadTracks(false).catch(showErr) }, `加载更多（${offset}/${total}）`) : null);
  }

  function libraryRow(t, i) {
    const item = P.fromLibrary(t);
    const row = h('div.track.tile',
      cover(item.cover, 48),
      h('div.meta', h('div.t.ellipsis', t.track_number && album ? `${String(t.track_number).padStart(2, '0')}  ${t.title}` : t.title),
        h('div.a.ellipsis', [t.artist, album ? null : t.album, t.year].filter(Boolean).join(' · '))),
      h('span.tag', [QUALITY_LABEL[t.quality] || t.quality, (t.format || '').toUpperCase(), fmtBytes(t.size)].filter(Boolean).join(' · ')),
      h('span.dur', fmtMs(t.duration_ms)),
      h('div.actions',
        iconButton('play', `播放 ${t.title}`, () => P.playList(loaded.map(P.fromLibrary), i)),
        iconButton('queue', `下一首播放 ${t.title}`, () => { P.playNext(item); toast(`下一首播放：${t.title}`); }),
        iconButton('download', `下载到本地 ${t.title}`, () => saveLibraryTrack(t.id, t.title)),
        t.platform && t.track_id ? h('button.btn', { type: 'button', onClick: () => addToPlaylistDialog([{ platform: t.platform, track_id: t.track_id }], t.title) }, '加入歌单') : null,
        isAdmin() ? iconButton('trash', `从音乐库删除 ${t.title}`, () => removeTrack(t)) : null));
    row.title = t.path || '';
    markPlaying(row, item.key);
    return row;
  }

  function downloadZip() {
    const qs = new URLSearchParams();
    if (album) qs.set('album', album);
    if (artist) qs.set('artist', artist);
    saveUrl('/api/library/zip?' + qs.toString());
    toast(`开始打包下载：${album || artist}（${total} 首）`);
  }

  async function removeTrack(t) {
    const ok = await confirmDialog('删除曲目', `从音乐库删除「${t.title}」，并删除磁盘上的文件 ${t.path}？此操作不能撤销。`, '删除');
    if (!ok) return;
    try {
      await del(`/library/tracks/${t.id}`, { delete_file: 'true' });
      toast('已删除');
      loadTracks().catch(showErr);
    } catch (err) {
      toast(`删除失败：${errorText(err)}`, 'err');
    }
  }

  // Albums / artists: use the aggregate endpoints when the server has them
  // (/api/library/albums, /api/library/artists); otherwise page through
  // /api/library/tracks (limit ≤ 500) and group here.
  async function fetchGroupsFromServer() {
    try {
      const data = await get('/library/' + view, { q, limit: 500 });
      const list = data?.[view];
      if (!Array.isArray(list)) return null;
      if (view === 'albums') {
        return list.map((a) => ({
          album: a.album ?? a.title ?? a.name ?? '未知专辑',
          artist: a.album_artist ?? a.artist ?? '未知歌手',
          count: a.track_count ?? a.tracks ?? a.count ?? 0,
          coverId: a.cover_track_id ?? a.first_track_id ?? a.track_id ?? null,
          year: a.year || null,
        }));
      }
      return list.map((a) => ({
        name: a.name ?? a.artist ?? '未知歌手',
        count: a.track_count ?? a.tracks ?? a.count ?? 0,
        albums: a.album_count ?? a.albums ?? null,
        coverId: a.cover_track_id ?? a.first_track_id ?? null,
      }));
    } catch (err) {
      if (err?.status === 404) return null; // endpoint not on this server yet
      throw err;
    }
  }

  async function groupClientSide() {
    const tracks = [];
    let total = 0;
    for (let off = 0; off < GROUP_LIMIT; off += 500) {
      const data = await get('/library/tracks', { q, sort: 'artist', limit: 500, offset: off });
      const page = data.tracks || [];
      total = data.total ?? page.length;
      tracks.push(...page);
      if (page.length < 500 || tracks.length >= total) break;
    }
    const map = new Map();
    for (const t of tracks) {
      const aa = t.album_artist || t.artist || '未知歌手';
      if (view === 'albums') {
        const key = aa + '\u0000' + (t.album || '未知专辑');
        if (!map.has(key)) map.set(key, { album: t.album || '未知专辑', artist: aa, count: 0, coverId: null, year: t.year || null });
        const g = map.get(key);
        g.count++;
        if (g.coverId == null && t.has_cover !== false) g.coverId = t.id;
      } else {
        if (!map.has(aa)) map.set(aa, { name: aa, count: 0, albumSet: new Set(), coverId: null });
        const g = map.get(aa);
        g.count++;
        if (t.album) g.albumSet.add(t.album);
        if (g.coverId == null && t.has_cover !== false) g.coverId = t.id;
      }
    }
    const groups = [...map.values()];
    for (const g of groups) if (g.albumSet) { g.albums = g.albumSet.size; delete g.albumSet; }
    return { groups, truncated: total > tracks.length ? `只显示前 ${tracks.length} 首的分组（共 ${total} 首）` : '' };
  }

  // Album art fills its grid cell (CSS .album .art), not a fixed pixel box.
  const fluid = (el) => { el.style.width = el.style.height = ''; return el; };

  async function loadGroups() {
    clear(body, h('div.empty', '加载中…'));
    let groups = await fetchGroupsFromServer();
    let truncated = '';
    if (!groups) ({ groups, truncated } = await groupClientSide());
    if (!groups.length) { clear(body, h('div.tile.notice', q ? `没有匹配「${q}」的${view === 'albums' ? '专辑' : '歌手'}` : '音乐库还是空的。')); return; }
    const coverURL = (id) => (id != null ? `/api/library/tracks/${id}/cover` : '');
    const tracksTotal = groups.reduce((n, g) => n + (g.count || 0), 0);
    if (view === 'albums') {
      summary.textContent = `${groups.length} 张专辑 · ${tracksTotal} 首`;
      clear(body, h('div.albums', groups.map((a) =>
        h('button.album.tile', { type: 'button', onClick: () => navigate(`/library?album=${encodeURIComponent(a.album)}&artist=${encodeURIComponent(a.artist)}`) },
          fluid(cover(coverURL(a.coverId), 160, 'art')),
          h('div', h('div.at.ellipsis', a.album), h('div.aa.ellipsis', [a.artist, a.year, `${a.count} 首`].filter(Boolean).join(' · ')))))));
    } else {
      groups.sort((a, b) => a.name.localeCompare(b.name, 'zh'));
      summary.textContent = `${groups.length} 位歌手 · ${tracksTotal} 首`;
      clear(body, h('div.stack.list-compact', groups.map((a) =>
        h('a.track.tile', { href: `/library?artist=${encodeURIComponent(a.name)}` },
          cover(coverURL(a.coverId), 48),
          h('div.meta', h('div.t.ellipsis', a.name), h('div.a', [a.albums != null ? `${a.albums} 张专辑` : '', `${a.count} 首`].filter(Boolean).join(' · '))),
          h('span.accent', '›')))));
    }
    if (truncated) body.append(h('div.muted', truncated));
  }

  function showErr(err) {
    if (err?.status !== 401) clear(body, pageError(err, '音乐库'));
  }

  const reload = () => ((view === 'tracks' || artist || album) ? loadTracks() : loadGroups()).catch(showErr);
  reload();
  const off = on('sse:library', debounce(reload, 800));
  return off;
}
