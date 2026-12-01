// Playlists: list, create, import, detail (play / sync / download / export / reorder).

import { h, clear, icon, iconButton, toast, promptDialog, confirmDialog, fmtDate, debounce, QUALITY_LABEL } from '../ui.js';
import { get, post, patch, put, del, errorText } from '../api.js';
import { on, platformName, platformInfo, state } from '../store.js';
import { startRadio } from '../radio.js';
import { navigate } from '../router.js';
import * as P from '../player.js';
import { onlineTrackRow, downloadQuality, pageError, errorNotice } from './common.js';
import { chooseTarget, saveUrl } from '../download.js';

export function playlistsPage(main) {
  const body = h('section');
  clear(main,
    h('div.page-head',
      h('div', h('h1.title', '歌单'), h('p.lead', '本地歌单，条目不要求已下载：没下载的在线播放，也可以整单下载。')),
      h('div.row',
        h('button.btn', { type: 'button', onClick: importDialog }, icon('link', 16), '导入链接'),
        h('button.btn.acc', { type: 'button', onClick: createDialog }, icon('plus', 16), '新建歌单'))),
    body);

  async function load() {
    clear(body, h('div.empty', '加载中…'));
    try {
      const lists = (await get('/playlists')).playlists || [];
      if (!lists.length) { clear(body, h('div.tile.notice', '还没有歌单。新建一个，或粘贴平台歌单 / 专辑链接导入。')); return; }
      clear(body, h('div.grid', lists.map((pl) =>
        h('a.tile.card', { href: `/playlists/${pl.id}`, style: { textDecoration: 'none' } },
          h('div', { style: { fontSize: '19px', fontWeight: 700 } }, pl.name),
          pl.description ? h('div.muted.ellipsis', pl.description) : null,
          h('div.row',
            h('span.tag', `${pl.item_count ?? 0} 首`),
            h('span.tag' + (pl.downloaded_count && pl.downloaded_count === pl.item_count ? '.good' : ''), `已下载 ${pl.downloaded_count ?? 0}`),
            pl.source ? h('span.tag', platformName(pl.source.platform)) : h('span.tag', '本地')),
          h('div.muted', { style: { fontSize: '13px' } }, pl.synced_at ? `同步于 ${fmtDate(pl.synced_at)}` : `更新于 ${fmtDate(pl.updated_at)}`)))));
    } catch (err) {
      if (err.status !== 401) clear(body, pageError(err, '歌单'));
    }
  }

  async function createDialog() {
    const name = await promptDialog('新建歌单', { label: '名称', placeholder: '例如：通勤', okLabel: '创建' });
    if (!name?.trim()) return;
    try {
      const pl = await post('/playlists', { name: name.trim(), description: '' });
      navigate(`/playlists/${pl.id ?? pl.playlist?.id}`);
    } catch (err) { toast(`创建失败：${errorText(err)}`, 'err'); }
  }

  async function importDialog() {
    const url = await promptDialog('导入歌单或专辑', { label: '链接', placeholder: 'https://music.163.com/playlist?id=…', okLabel: '导入' });
    if (!url?.trim()) return;
    try {
      toast('正在导入…');
      const data = await post('/playlists/import', { url: url.trim(), name: null });
      if (data.incomplete) toast(`平台共 ${data.source_track_count ?? '?'} 首，只导入了 ${(data.items || []).length} 首，可稍后同步`, 'err');
      navigate(`/playlists/${(data.playlist || data).id}`);
    } catch (err) { toast(`导入失败：${errorText(err)}`, 'err'); }
  }

  load();
  const reloadSoon = debounce(load, 800);
  const offs = [on('sse:playlist', reloadSoon), on('sse:library', reloadSoon)];
  return () => offs.forEach((f) => f());
}

export function playlistDetailPage(main, { params }) {
  const id = params.id;
  let pl = null;
  let items = [];

  async function load() {
    try {
      const data = await get(`/playlists/${encodeURIComponent(id)}`);
      pl = data.playlist;
      items = data.items || [];
      render();
    } catch (err) {
      if (err.status === 404) clear(main, h('div.tile.notice', '歌单不存在。 ', h('a.accent', { href: '/playlists' }, '返回歌单 ›')));
      else if (err.status !== 401) clear(main, pageError(err, '歌单'));
    }
  }

  const queueItems = () => items.map(toQueueItem).filter(Boolean);

  function toQueueItem(it) {
    if (it.library_track_id) {
      const t = it.track || {};
      return P.fromLibrary({ id: it.library_track_id, platform: it.platform, track_id: it.track_id, title: t.title, artist: (t.artists || []).map((a) => a.name).join(' / '), album: t.album?.title, duration_ms: t.duration_ms });
    }
    if (platformInfo(it.platform)?.online_play === 'download_required') return null;
    return P.fromTrack(it.track || { platform: it.platform, id: it.track_id, title: it.track_id, artists: [] });
  }

  function render() {
    const rows = items.map((it, i) => {
      const t = { ...(it.track || { platform: it.platform, id: it.track_id, title: `${platformName(it.platform)} ${it.track_id}`, artists: [] }) };
      if (!t.title) t.title = `${platformName(it.platform)} ${it.track_id}`;
      if (it.library_track_id) t.cover_url = `/api/library/tracks/${it.library_track_id}/cover`;
      const row = onlineTrackRow(t, {
        libraryTrackId: it.library_track_id || null,
        extraTags: it.library_track_id ? h('span.tag.good', '已下载') : null,
        actions: [
          iconButton('down', '下移', () => move(i, 1)),
          iconButton('trash', `从歌单移除 ${t.title}`, () => removeItem(it)),
        ],
      });
      // Play from this list (library copy when downloaded).
      const playBtn = row.querySelector('.actions .ib');
      playBtn?.replaceWith(iconButton('play', `播放 ${t.title}`, () => {
        const q = queueItems();
        const me = toQueueItem(it);
        if (!me) { toast('该平台需先下载再播放', 'err'); return; }
        P.playList(q, Math.max(0, q.findIndex((x) => x.key === me.key)));
      }));
      // "加入歌单" is redundant inside a playlist.
      [...row.querySelectorAll('.actions .btn')].find((b) => b.textContent === '加入歌单')?.remove();
      return row;
    });
    clear(main,
      h('div', h('a.accent', { href: '/playlists' }, '‹ 全部歌单')),
      h('div.page-head',
        h('div',
          h('h1.title', pl.name),
          h('p.lead', [
            `${pl.item_count ?? items.length} 首 · 已下载 ${pl.downloaded_count ?? 0}`,
            pl.source ? ` · 来自${platformName(pl.source.platform)}` : ' · 本地歌单',
            pl.synced_at ? ` · 同步于 ${fmtDate(pl.synced_at)}` : '',
          ].join('')),
          pl.description ? h('p.muted.clamp', { style: { margin: '6px 0 0', maxWidth: '760px' }, title: pl.description }, pl.description) : null),
        h('div.row',
          h('button.btn.primary', { type: 'button', disabled: !items.length, onClick: () => P.playList(queueItems(), 0) }, icon('play', 16), '播放'),
          state.radioEnabled ? h('button.btn', { type: 'button', disabled: !items.length, onClick: () => startRadio({ type: 'playlist', id: String(id) }, pl.name) }, icon('wave', 16), '歌单电台') : null,
          h('button.btn.acc', { type: 'button', disabled: !items.length, dataset: { act: 'download-all' }, onClick: downloadAll }, icon('download', 16), `整单下载（${QUALITY_LABEL[downloadQuality()]}）`),
          pl.source ? h('button.btn', { type: 'button', onClick: sync }, icon('sync', 16), '同步') : null,
          h('button.btn', { type: 'button', onClick: exportM3U }, '导出 m3u8'),
          h('button.btn', { type: 'button', onClick: rename }, '重命名'),
          h('button.btn.danger', { type: 'button', onClick: remove }, '删除'))),
      rows.length ? h('div.stack', rows) : h('div.tile.notice', '歌单是空的。在搜索结果里点「加入歌单」添加歌曲。'));
  }

  async function act(fn, okMsg) {
    try { const r = await fn(); if (okMsg) toast(typeof okMsg === 'function' ? okMsg(r) : okMsg); await load(); return r; }
    catch (err) { toast(errorText(err), 'err'); return null; }
  }

  async function downloadAll() {
    const have = pl.downloaded_count ?? items.filter((it) => it.library_track_id).length;
    const total = pl.item_count ?? items.length;
    const target = await chooseTarget(pl.name, {
      libraryHint: `把未下载的 ${Math.max(0, total - have)} 首加入 NAS 下载队列`,
      browserHint: have ? `已在音乐库的 ${have} 首打包成 zip 保存到本设备` : '需先下载到 NAS（还没有已下载的曲目）',
    });
    if (target === 'library') {
      await act(() => post(`/playlists/${id}/download`, { quality: downloadQuality() }),
        (r) => `已加入下载 ${(r?.jobs || []).length} 首，跳过 ${r?.skipped ?? 0} 首（已在库）${r?.failed?.length ? `，${r.failed.length} 首建任务失败` : ''}`);
    } else if (target === 'browser') {
      if (!have) { toast('歌单里还没有已下载到 NAS 的曲目；先选「下载到 NAS 音乐库」', 'err'); return; }
      saveUrl(`/api/playlists/${encodeURIComponent(id)}/zip`);
      toast(`开始打包下载 ${have} 首${total > have ? `（另有 ${total - have} 首未下载到 NAS，不在 zip 里）` : ''}`, '', 6000);
    }
  }
  const sync = () => act(() => post(`/playlists/${id}/sync`), (r) => `同步完成：新增 ${r?.added ?? 0}，移除 ${r?.removed ?? 0}${r?.incomplete ? '（平台未返回完整列表，未删除条目）' : ''}`);
  const exportM3U = () => act(() => post(`/playlists/${id}/export`), (r) => `已导出 ${r?.path}：${r?.entries ?? 0} 首，缺 ${r?.missing ?? 0} 首未下载`);
  const removeItem = (it) => act(() => del(`/playlists/${id}/items/${it.id}`), '已移除');

  async function move(i, dir) {
    const j = i + dir;
    if (j < 0 || j >= items.length) return;
    const ids = items.map((x) => x.id);
    [ids[i], ids[j]] = [ids[j], ids[i]];
    await act(() => put(`/playlists/${id}/items/order`, { item_ids: ids }));
  }
  async function rename() {
    const name = await promptDialog('重命名歌单', { value: pl.name, okLabel: '保存' });
    if (name?.trim() && name.trim() !== pl.name) await act(() => patch(`/playlists/${id}`, { name: name.trim() }), '已重命名');
  }
  async function remove() {
    if (!(await confirmDialog('删除歌单', `删除歌单「${pl.name}」？已下载的文件不会被删除。`, '删除'))) return;
    try { await del(`/playlists/${id}`); toast('已删除歌单'); navigate('/playlists'); }
    catch (err) { toast(errorText(err), 'err'); }
  }

  clear(main, h('div.empty', '加载中…'));
  load();
  // Downloads finishing don't emit playlist.updated; refresh when one of our
  // tracks lands in (or leaves) the library.
  const reloadSoon = debounce(load, 600);
  const offs = [
    on('sse:playlist', (d) => { if (String(d?.playlist?.id ?? d?.playlist_id) === String(id)) reloadSoon(); }),
    on('sse:library', (d) => {
      const t = d?.track;
      if (t && items.some((it) => it.platform === t.platform && String(it.track_id) === String(t.track_id))) reloadSoon();
    }),
  ];
  return () => offs.forEach((f) => f());
}
