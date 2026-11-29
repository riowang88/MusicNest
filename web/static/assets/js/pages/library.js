// Music library: tracks / albums / artists, search, play from the library stream.

import { h, clear, icon, iconButton, cover, fmtMs, fmtBytes, toast, confirmDialog, debounce, QUALITY_LABEL } from '../ui.js';
import { get, del, errorText } from '../api.js';
import { on, isAdmin } from '../store.js';
import { navigate } from '../router.js';
import * as P from '../player.js';
import { addToPlaylistDialog, markPlaying, notAvailable, errorNotice } from './common.js';

const PAGE = 100;
const GROUP_LIMIT = 5000; // albums/artists are grouped client-side (no aggregate endpoint)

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
        h('button.btn', { type: 'button', onClick: () => { const n = P.enqueue(loaded.map(P.fromLibrary)); toast(`已加入队列 ${n} 首`); } }, '加入队列')),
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
        t.platform && t.track_id ? h('button.btn', { type: 'button', onClick: () => addToPlaylistDialog([{ platform: t.platform, track_id: t.track_id }], t.title) }, '加入歌单') : null,
        isAdmin() ? iconButton('trash', `从音乐库删除 ${t.title}`, () => removeTrack(t)) : null));
    row.title = t.path || '';
    markPlaying(row, item.key);
    return row;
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

  async function loadGroups() {
    clear(body, h('div.empty', '加载中…'));
    const data = await get('/library/tracks', { q, sort: 'artist', limit: GROUP_LIMIT, offset: 0 });
    const tracks = data.tracks || [];
    if (!tracks.length) { clear(body, h('div.tile.notice', '音乐库还是空的。')); return; }
    if (view === 'albums') {
      const map = new Map();
      for (const t of tracks) {
        const aa = t.album_artist || t.artist || '未知歌手';
        const key = aa + '\u0000' + (t.album || '未知专辑');
        if (!map.has(key)) map.set(key, { artist: aa, album: t.album || '未知专辑', tracks: [] });
        map.get(key).tracks.push(t);
      }
      const albums = [...map.values()];
      summary.textContent = `${albums.length} 张专辑 · ${tracks.length} 首`;
      clear(body, h('div.albums', albums.map((a) => {
        const withCover = a.tracks.find((t) => t.has_cover !== false);
        return h('button.album.tile', { type: 'button', onClick: () => navigate(`/library?album=${encodeURIComponent(a.album)}&artist=${encodeURIComponent(a.artist)}`) },
          cover(withCover ? `/api/library/tracks/${withCover.id}/cover` : '', 160, 'art'),
          h('div', h('div.at.ellipsis', a.album), h('div.aa.ellipsis', `${a.artist} · ${a.tracks.length} 首`)));
      })));
    } else {
      const map = new Map();
      for (const t of tracks) {
        const aa = t.album_artist || t.artist || '未知歌手';
        if (!map.has(aa)) map.set(aa, { name: aa, count: 0, albums: new Set(), cover: null });
        const g = map.get(aa);
        g.count++;
        if (t.album) g.albums.add(t.album);
        if (!g.cover && t.has_cover !== false) g.cover = `/api/library/tracks/${t.id}/cover`;
      }
      const artists = [...map.values()].sort((a, b) => a.name.localeCompare(b.name, 'zh'));
      summary.textContent = `${artists.length} 位歌手 · ${tracks.length} 首`;
      clear(body, h('div.stack.list-compact', artists.map((a) =>
        h('a.track.tile', { href: `/library?artist=${encodeURIComponent(a.name)}` },
          cover(a.cover, 48),
          h('div.meta', h('div.t.ellipsis', a.name), h('div.a', `${a.albums.size} 张专辑 · ${a.count} 首`)),
          h('span.accent', '›')))));
    }
    if (data.total > tracks.length) body.append(h('div.muted', `只显示前 ${tracks.length} 首的分组（共 ${data.total} 首）`));
  }

  function showErr(err) {
    if (err?.notAvailable) clear(body, notAvailable('音乐库'));
    else if (err?.status !== 401) clear(body, errorNotice(err));
  }

  const reload = () => ((view === 'tracks' || artist || album) ? loadTracks() : loadGroups()).catch(showErr);
  reload();
  const off = on('sse:library', debounce(reload, 800));
  return off;
}
