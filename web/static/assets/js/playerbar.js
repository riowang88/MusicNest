// Bottom player bar, queue sheet and now-playing view (lyrics, mobile layout).

import { h, clear, icon, iconButton, fmtTime, cover, toast } from './ui.js';
import { on } from './store.js';
import * as P from './player.js';
import { state } from './store.js';
import { startRadio, stopRadio, rate, radioState } from './radio.js';
import { downloadOnline, saveLibraryTrack } from './download.js';

let bar, refs, sheet = null, np = null, npRefs = null, seeking = false;

export function mountPlayerBar(root) {
  refs = {};
  refs.coverBox = h('div');
  refs.title = h('div.t.ellipsis', '未在播放');
  refs.artist = h('div.a.ellipsis', '从搜索或音乐库选一首歌');
  refs.now = h('button.now', { type: 'button', 'aria-label': '打开正在播放', onClick: openNowPlaying },
    refs.coverBox, h('div', { style: { minWidth: 0 } }, refs.title, refs.artist));
  refs.play = iconButton('play', '播放', () => P.toggle(), 'lg');
  refs.prev = iconButton('prev', '上一首', () => P.prev());
  refs.next = iconButton('next', '下一首', () => P.next());
  refs.cur = h('span.time', '0:00');
  refs.dur = h('span.time.r', '0:00');
  refs.range = seekRange();
  refs.lyricsBtn = iconButton('lyrics', '歌词', openNowPlaying, 'needs-track');
  refs.queueBtn = iconButton('queue', '播放队列', toggleQueue);
  bar = h('div.player.panel.idle', { role: 'region', 'aria-label': '播放器' },
    refs.now,
    h('div.ctrls', refs.prev, refs.play, refs.next),
    h('div.seek', refs.cur, refs.range.el, refs.dur),
    h('div.extra', refs.lyricsBtn, refs.queueBtn),
  );
  root.append(bar);

  on('player', (snap) => render(snap));
  on('player:time', ({ time, duration }) => renderTime(time, duration));
  on('radio', () => { if (np) renderNowPlaying({ kind: 'state', ...P.snapshot() }); });
  render(P.snapshot());

  document.addEventListener('keydown', (e) => {
    if (e.target.closest?.('input,textarea,select,[contenteditable]')) return;
    if (e.code === 'Space' && !e.repeat) { e.preventDefault(); P.toggle(); }
  });
}

function seekRange() {
  const el = h('input.range', { type: 'range', min: 0, max: 1000, value: 0, step: 1, 'aria-label': '播放进度' });
  el.addEventListener('input', () => { seeking = true; paintRange(el); });
  el.addEventListener('change', () => {
    const snap = P.snapshot();
    P.seek((Number(el.value) / 1000) * snap.duration);
    seeking = false;
  });
  return { el };
}

function paintRange(el) {
  el.style.setProperty('--p', (Number(el.value) / 10) + '%');
}

function setRange(el, time, duration) {
  if (seeking) return;
  el.value = duration ? Math.round((time / duration) * 1000) : 0;
  paintRange(el);
}

function renderTime(time, duration) {
  refs.cur.textContent = fmtTime(time);
  refs.dur.textContent = fmtTime(duration);
  setRange(refs.range.el, time, duration);
  if (npRefs) {
    npRefs.cur.textContent = fmtTime(time);
    npRefs.left.textContent = '-' + fmtTime(Math.max(0, duration - time));
    setRange(npRefs.range, time, duration);
  }
}

function render(snap) {
  const cur = snap.current;
  bar.classList.toggle('idle', !cur);
  if (snap.kind === 'track' || snap.kind === 'state' || !refs.lastKey || refs.lastKey !== cur?.key) {
    refs.lastKey = cur?.key;
    clear(refs.coverBox, cover(cur?.cover, 48));
    refs.title.textContent = cur ? cur.title : '未在播放';
  }
  refs.artist.replaceChildren(...artistLine(snap));
  const playing = snap.playing;
  clear(refs.play, icon(snap.loading && cur && !snap.error ? 'disc' : playing ? 'pause' : 'play', 20));
  refs.play.setAttribute('aria-label', playing ? '暂停' : '播放');
  refs.play.title = playing ? '暂停' : '播放';
  refs.play.classList.toggle('spin', !!snap.loading);
  for (const b of [refs.play, refs.prev, refs.next]) b.disabled = !cur;
  renderTime(snap.time, snap.duration);
  if (sheet) renderQueue();
  if (np) renderNowPlaying(snap);
  document.title = cur && playing ? `${cur.title} · ${cur.artist} — MusicNest` : 'MusicNest';
}

function artistLine(snap) {
  const cur = snap.current;
  if (!cur) return ['从搜索或音乐库选一首歌'];
  if (snap.error) return [h('span.danger', snap.error)];
  const src = P.sourceLabel(snap);
  return [cur.artist || '未知歌手', src ? ` · ${src}` : '', snap.loading ? ' · 缓冲中…' : ''];
}

// ---------- queue sheet ----------

function toggleQueue() {
  if (sheet) { closeQueue(); return; }
  sheet = h('div.sheet.panel', { role: 'dialog', 'aria-label': '播放队列' });
  document.body.append(sheet);
  renderQueue();
  setTimeout(() => document.addEventListener('pointerdown', outsideQueue), 0);
  document.addEventListener('keydown', escQueue);
}

function outsideQueue(e) {
  if (sheet && !sheet.contains(e.target) && !refs.queueBtn.contains(e.target) && !e.target.closest?.('.np')) closeQueue();
}
function escQueue(e) { if (e.key === 'Escape') closeQueue(); }

function closeQueue() {
  sheet?.remove();
  sheet = null;
  document.removeEventListener('pointerdown', outsideQueue);
  document.removeEventListener('keydown', escQueue);
}

function renderQueue() {
  const snap = P.snapshot();
  const items = snap.queue.map((it, i) =>
    h('div.q-item' + (i === snap.index ? '.cur' : ''), { role: 'button', tabindex: 0, onClick: () => P.jump(i), onKeydown: (e) => { if (e.key === 'Enter') P.jump(i); } },
      cover(it.cover, 40),
      h('div.meta', h('div.t.ellipsis', it.title, i === snap.index ? ' · ✓ 当前' : ''), h('div.a.ellipsis', [it.artist, it.kind === 'library' ? '本地' : '在线'].filter(Boolean).join(' · '))),
      h('button.ib.ghost', { type: 'button', 'aria-label': '从队列移除 ' + it.title, title: '移除', onClick: (e) => { e.stopPropagation(); P.removeAt(i); } }, icon('close', 16)),
    ));
  clear(sheet,
    h('div.sh-head',
      h('h3', `播放队列 · ${snap.queue.length}`),
      h('div.row',
        iconButton('shuffle', snap.shuffle ? '随机：开' : '随机：关', () => P.toggleShuffle(), snap.shuffle ? 'ghost on' : 'ghost'),
        iconButton('repeat', { off: '循环：关', all: '列表循环', one: '单曲循环' }[snap.repeat], () => P.cycleRepeat(), snap.repeat !== 'off' ? 'ghost on' : 'ghost'),
        snap.queue.length ? h('button.btn.sm', { type: 'button', onClick: () => P.clearQueue() }, '清空') : null,
        iconButton('close', '关闭队列', closeQueue, 'ghost'))),
    h('div.sh-body', items.length ? items : h('div.empty', '队列是空的')),
  );
  sheet.querySelector('.q-item.cur')?.scrollIntoView({ block: 'nearest' });
}

// ---------- now playing ----------

function openNowPlaying() {
  if (np || !P.snapshot().current) return;
  npRefs = {};
  npRefs.art = h('div');
  npRefs.title = h('div.t');
  npRefs.artist = h('div.a');
  npRefs.src = h('div.muted.badge-src', { style: { fontSize: '13px', marginTop: '2px' } });
  npRefs.lyrics = h('div.lyrics', { 'aria-live': 'off' });
  npRefs.range = h('input.range', { type: 'range', min: 0, max: 1000, value: 0, 'aria-label': '播放进度' });
  npRefs.range.addEventListener('input', () => { seeking = true; paintRange(npRefs.range); });
  npRefs.range.addEventListener('change', () => { P.seek((Number(npRefs.range.value) / 1000) * P.snapshot().duration); seeking = false; });
  npRefs.cur = h('span', '0:00');
  npRefs.left = h('span', '-0:00');
  npRefs.play = h('button.ib.big', { type: 'button', 'aria-label': '播放', onClick: () => P.toggle() });
  npRefs.shuffle = iconButton('shuffle', '随机', () => P.toggleShuffle());
  npRefs.dl = iconButton('download', '下载', downloadCurrent);
  npRefs.from = h('span.muted', { style: { fontSize: '13px' } });
  npRefs.reason = h('div.muted', { style: { fontSize: '13px', marginTop: '4px' } });
  npRefs.radioStart = h('button.chip', { type: 'button', onClick: () => { const c = P.snapshot().current; if (c) startRadio({ type: 'track', platform: c.platform, id: c.trackId, title: c.title, artist: c.artist }, c.title); } }, icon('wave', 14), '以此开 AI 电台');
  npRefs.radioStop = h('button.chip', { type: 'button', onClick: () => { stopRadio(); toast('已退出 AI 电台，当前队列保留'); } }, icon('close', 14), '退出电台');
  npRefs.radioStatus = h('div.muted', { style: { fontSize: '13px', marginTop: '6px' }, 'aria-live': 'polite' });
  npRefs.radio = state.radioEnabled ? h('div.row.np-radio', { style: { gap: '8px', marginTop: '10px' } },
    npRefs.radioStart, npRefs.radioStop,
    iconButton('heart', '喜欢（AI 电台会多推荐类似的）', () => rate('like'), 'ghost'),
    iconButton('thumbdown', '不喜欢并跳过', () => rate('dislike'), 'ghost')) : null;

  np = h('div.np', { role: 'dialog', 'aria-modal': 'true', 'aria-label': '正在播放' },
    h('div.np-top',
      iconButton('down', '收起', closeNowPlaying),
      npRefs.from,
      iconButton('queue', '播放队列', toggleQueue)),
    h('div.np-left',
      h('div.np-art-wrap.tile-mobile', npRefs.art, h('div.np-info', npRefs.title, npRefs.artist, npRefs.src, npRefs.reason, npRefs.radio, state.radioEnabled ? npRefs.radioStatus : null)),
      h('div.np-bottom',
        h('div.np-seek', npRefs.range, h('div.np-times', npRefs.cur, npRefs.left)),
        h('div.np-ctrls',
          npRefs.shuffle,
          h('button.ib.mid', { type: 'button', 'aria-label': '上一首', onClick: () => P.prev() }, icon('prev', 24)),
          npRefs.play,
          h('button.ib.mid', { type: 'button', 'aria-label': '下一首', onClick: () => P.next() }, icon('next', 24)),
          npRefs.dl))),
    npRefs.lyrics,
  );
  // Mobile order: top, art card, lyrics, controls. Desktop: two columns.
  if (window.matchMedia('(max-width: 760px)').matches) {
    np.querySelector('.np-art-wrap').classList.add('tile');
    np.append(np.querySelector('.np-bottom'));
  }
  document.body.append(np);
  document.body.style.overflow = 'hidden';
  document.addEventListener('keydown', escNowPlaying);
  npRefs.lastKey = null;
  renderNowPlaying({ kind: 'track', ...P.snapshot() });
  npRefs.play.focus();
}

function escNowPlaying(e) { if (e.key === 'Escape' && !sheet) closeNowPlaying(); }

function closeNowPlaying() {
  np?.remove();
  np = null;
  npRefs = null;
  document.body.style.overflow = '';
  document.removeEventListener('keydown', escNowPlaying);
}

function renderNowPlaying(snap) {
  const cur = snap.current;
  if (!cur) { closeNowPlaying(); return; }
  const isMobile = window.matchMedia('(max-width: 760px)').matches;
  if (npRefs.lastKey !== cur.key) {
    npRefs.lastKey = cur.key;
    const art = cover(cur.cover, isMobile ? 88 : 420, 'np-art');
    art.style.width = art.style.height = ''; // sized by CSS (.np .np-art)
    clear(npRefs.art, art);
    npRefs.title.textContent = cur.title;
    npRefs.artist.textContent = [cur.artist, cur.album].filter(Boolean).join(' · ');
  }
  clear(npRefs.src, icon(cur.kind === 'library' || snap.mode === 'local' || snap.mode === 'library' ? 'folder' : 'wave', 13), P.sourceLabel(snap) || '');
  const rs = radioState();
  npRefs.from.textContent = `${rs.active ? 'AI 电台 · ' : ''}队列 ${snap.index + 1} / ${snap.queue.length}`;
  if (state.radioEnabled) {
    npRefs.radioStart.hidden = rs.active;
    npRefs.radioStop.hidden = !rs.active;
    npRefs.radioStatus.textContent = radioStatusText(rs, snap);
  }
  npRefs.reason.textContent = cur.reason ? `AI：${cur.reason}` : '';
  clear(npRefs.play, icon(snap.playing ? 'pause' : 'play', 30));
  npRefs.play.setAttribute('aria-label', snap.playing ? '暂停' : '播放');
  npRefs.shuffle.classList.toggle('on', snap.shuffle);
  npRefs.dl.setAttribute('aria-label', cur.kind === 'library' ? '下载到本地' : '下载');
  if (snap.kind === 'track' || snap.kind === 'lyrics' || snap.kind === 'state' && !npRefs.lyricsBuilt) buildLyrics(snap);
  highlightLyric(snap.lyricIndex);
  renderTime(snap.time, snap.duration);
}

function radioStatusText(rs, snap) {
  if (!rs.active) return '';
  if (snap.awaitingMore) return rs.retryAt ? '已到队尾，暂时补不到新歌，稍后自动重试' : '已到队尾，正在补歌…';
  if (rs.loading) return '正在补歌…';
  if (rs.retryAt) return '暂时补不到新歌，稍后自动重试';
  return '';
}

function buildLyrics(snap) {
  npRefs.lyricsBuilt = snap.lyricsState !== 'loading' && snap.lyricsState !== 'none';
  if (snap.lyricsState === 'loading' || snap.lyricsState === 'none') {
    clear(npRefs.lyrics, h('div.none', '歌词加载中…'));
    return;
  }
  if (!snap.lyrics.length) {
    clear(npRefs.lyrics, h('div.none', '暂无歌词'));
    return;
  }
  clear(npRefs.lyrics, snap.lyrics.map((l) =>
    h('p', { onClick: () => P.seek(l.time_ms / 1000) }, l.text || '♪', l.translation ? h('span.tr', l.translation) : null)));
  npRefs.lyricIdx = -2;
}

function highlightLyric(i) {
  if (!npRefs || npRefs.lyricIdx === i) return;
  const ps = npRefs.lyrics.querySelectorAll('p');
  if (!ps.length) return;
  ps.forEach((p, k) => p.classList.toggle('now', k === i));
  npRefs.lyricIdx = i;
  const el = ps[Math.max(0, i)];
  if (el) {
    const box = npRefs.lyrics;
    box.scrollTo({ top: el.offsetTop - box.clientHeight / 2 + el.clientHeight / 2 });
  }
}

async function downloadCurrent() {
  const cur = P.snapshot().current;
  if (!cur) return;
  if (cur.kind === 'library') { saveLibraryTrack(cur.libraryId, cur.title); return; }
  if (cur.kind !== 'online') return;
  await downloadOnline(cur.platform, cur.trackId, cur.title);
}
