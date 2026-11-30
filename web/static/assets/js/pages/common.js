// Shared bits for listener pages: track rows, download, add-to-playlist.

import { h, clear, icon, iconButton, cover, fmtMs, toast, modal, artistNames, QUALITY_LABEL } from '../ui.js';
import { get, post, errorText } from '../api.js';
import { platformName, platformInfo, on, state } from '../store.js';
import { startRadio } from '../radio.js';
import * as P from '../player.js';
import { downloadQuality, downloadOnline } from '../download.js';

export { downloadQuality };

/** Download with the target choice (NAS library or this device). */
export function downloadTrack(platform, trackId, title, opts = {}) {
  return downloadOnline(platform, trackId, title, opts);
}

/**
 * Track row for an API Track (online). opts.list = all tracks in this list
 * (for "play from here"). opts.select = { checked, onChange(checked) } adds a
 * selection checkbox for batch actions.
 */
export function onlineTrackRow(track, opts = {}) {
  const item = P.fromTrack(track);
  const info = platformInfo(track.platform);
  const drm = info?.online_play === 'download_required';
  const meta = [artistNames(track), track.album?.title, track.year].filter(Boolean).join(' · ');
  const title = h('div.t.ellipsis', track.title);
  const check = opts.select ? h('input.sel', {
    type: 'checkbox', checked: !!opts.select.checked, 'aria-label': `选择 ${track.title}`,
    onChange: (e) => { row.classList.toggle('selected', e.target.checked); opts.select.onChange(e.target.checked); },
  }) : null;
  const row = h('div.track.tile' + (opts.select?.checked ? '.selected' : ''), { dataset: { key: item.key } },
    check,
    cover(track.cover_url, 56),
    h('div.meta', title, h('div.a.ellipsis', meta || ' ')),
    opts.extraTags || null,
    h('span.tag', opts.showPlatform === false ? (drm ? '需先下载' : '在线') : `${platformName(track.platform)}${drm ? ' · 需先下载' : ''}`),
    h('span.dur', fmtMs(track.duration_ms)),
    h('div.actions',
      iconButton('play', `播放 ${track.title}`, () => {
        if (drm) { toast('该平台受 DRM 保护，需先下载到音乐库再播放', 'err'); return; }
        if (opts.list) {
          const items = opts.list.filter((t) => platformInfo(t.platform)?.online_play !== 'download_required').map(P.fromTrack);
          const idx = items.findIndex((x) => x.key === item.key);
          P.playList(items, Math.max(0, idx));
        } else {
          P.playNow(item);
        }
      }),
      h('button.btn.acc', { type: 'button', dataset: { act: 'download' }, onClick: () => downloadTrack(track.platform, track.id, track.title, { libraryTrackId: opts.libraryTrackId }) }, '下载'),
      h('button.btn', { type: 'button', onClick: () => addToPlaylistDialog([{ platform: track.platform, track_id: String(track.id) }], track.title) }, '加入歌单'),
      iconButton('queue', `稍后播放 ${track.title}`, () => {
        if (drm) { toast('该平台需先下载再播放', 'err'); return; }
        P.playNext(item);
        toast(`下一首播放：${track.title}`);
      }),
      state.radioEnabled && !drm ? iconButton('wave', `以《${track.title}》开 AI 电台`, () => startRadio(
        { type: 'track', platform: track.platform, id: String(track.id), title: track.title, artist: artistNames(track) }, track.title)) : null,
      opts.actions || null,
    ));
  markPlaying(row, item.key);
  return row;
}

/** Keep the "playing" mark on rows in sync with the player. */
export function markPlaying(row, key) {
  const apply = (snap) => {
    const on_ = snap.current?.key === key;
    row.classList.toggle('playing', on_);
    const t = row.querySelector('.t');
    if (t) t.dataset.now = on_ ? '1' : '';
  };
  apply(P.snapshot());
  const off = on('player', (snap) => { if (!row.isConnected) { off(); return; } apply(snap); });
}

export async function addToPlaylistDialog(items, label) {
  let lists;
  try {
    lists = (await get('/playlists')).playlists || [];
  } catch (err) {
    toast(`读取歌单失败：${errorText(err)}`, 'err');
    return;
  }
  const choice = await modal(`加入歌单 · ${label}`, (close) => {
    const name = h('input.field', { placeholder: '新歌单名称', 'aria-label': '新歌单名称' });
    return [
      h('div.opts', lists.length
        ? lists.map((pl) => h('button.opt', { type: 'button', onClick: () => close({ id: pl.id, name: pl.name }) },
            h('span', pl.name), h('span.muted', `${pl.item_count ?? 0} 首`)))
        : h('div.muted', '还没有歌单')),
      h('form.row', { onSubmit: (e) => { e.preventDefault(); if (name.value.trim()) close({ create: name.value.trim() }); } },
        h('div', { style: { flex: '1 1 200px' } }, name),
        h('button.btn.acc', { type: 'submit' }, '新建并加入')),
      h('div.foot', h('button.btn', { type: 'button', onClick: () => close(null) }, '取消')),
    ];
  });
  if (!choice) return;
  try {
    let id = choice.id;
    let name = choice.name;
    if (choice.create) {
      const pl = await post('/playlists', { name: choice.create, description: '' });
      id = pl.id ?? pl.playlist?.id;
      name = choice.create;
    }
    await post(`/playlists/${id}/items`, { items, position: null });
    toast(`已加入「${name}」`);
  } catch (err) {
    toast(`加入歌单失败：${errorText(err)}`, 'err');
  }
}

/** Page-level error: the library being disabled gets an explanation, the rest a plain message. */
export function pageError(err, what) {
  if (err?.code === 'library_disabled') {
    return h('div.tile.notice.dashed', h('div', { style: { fontSize: '17px', fontWeight: 700 } }, `${what}不可用：音乐库未启用`),
      h('div.muted', { style: { marginTop: '6px', lineHeight: 1.5 } }, '服务器的 LibraryDir 不可用，下载、音乐库和歌单都依赖它。请管理员检查配置和目录权限。'));
  }
  return errorNotice(err);
}

export function errorNotice(err) {
  return h('div.tile.notice', h('span.danger', errorText(err)));
}

export { icon, clear, h };
