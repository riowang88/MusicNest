// Audio engine: queue, online (/api/play) and library playback, lyrics,
// Media Session. UI lives in playerbar.js and listens to 'player' events.

import { ApiError, api, get, trackPath, errorText } from './api.js';
import { emit, prefs } from './store.js';
import { normalizeLyrics, lineIndexAt } from './lrc.js';
import { toast } from './ui.js';

// Two elements: `audio` plays, `spare` buffers the next track ahead of time
// (see prefetch below) and the two swap roles when that track starts.
function makeAudio() {
  const el = new Audio();
  el.preload = 'auto';
  return el;
}
let audio = makeAudio();
let spare = makeAudio();

// iOS only lets an element that is already playing start the next track from
// an 'ended' handler (no user gesture); switching to another element there
// breaks background playback, so iOS keeps one element and only warms the
// server side of the next track.
const IOS = /iP(hone|ad|od)/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);

const s = {
  queue: [],
  index: -1,
  mode: '',          // local | direct | proxy
  loading: false,
  error: '',
  lyrics: [],
  lyricsState: 'none', // none | loading | ready | empty
  lyricIndex: -1,
  shuffle: false,
  repeat: 'off',     // off | all | one
  awaitingMore: false, // at the end of the queue, waiting for enqueue() (AI radio refill)
};
let loadToken = 0;
let triedProxy = false;
let probeAbort = null;
let queueEndHandler = null;

/**
 * fn(auto) is asked when next() runs past the last item. Returning true means
 * more items are coming: the player waits (awaitingMore) instead of wrapping
 * or stopping, and the next enqueue() starts playing the first new item.
 */
export function setQueueEndHandler(fn) { queueEndHandler = fn; }

/** Leave the waiting state set by the queue-end handler (radio stopped). */
export function cancelAwaitingMore() {
  if (!s.awaitingMore) return;
  s.awaitingMore = false;
  s.loading = false;
  changed();
}

/** Queue item from an API Track (online). */
export function fromTrack(t) {
  return {
    key: `o:${t.platform}:${t.id}`,
    kind: 'online',
    platform: t.platform,
    trackId: String(t.id),
    title: t.title || '未知曲目',
    artist: (t.artists || []).map((a) => a.name).filter(Boolean).join(' / '),
    album: t.album?.title || '',
    cover: t.cover_url || '',
    durationMs: t.duration_ms || 0,
  };
}

/** Queue item from a LibraryTrack. */
export function fromLibrary(t) {
  return {
    key: `l:${t.id}`,
    kind: 'library',
    libraryId: t.id,
    platform: t.platform || '',
    trackId: t.track_id || '',
    title: t.title || t.path || '未知曲目',
    artist: t.artist || t.album_artist || '',
    album: t.album || '',
    cover: t.has_cover === false ? '' : `/api/library/tracks/${t.id}/cover`,
    durationMs: t.duration_ms || 0,
    format: t.format || '',
    quality: t.quality || '',
  };
}

export function snapshot() {
  const cur = s.queue[s.index] || null;
  return {
    ...s,
    current: cur,
    playing: !audio.paused && !audio.ended,
    time: audio.currentTime || 0,
    duration: isFinite(audio.duration) ? audio.duration : (cur?.durationMs || 0) / 1000,
  };
}

function changed(kind = 'state') { emit('player', { kind, ...snapshot() }); }

function persist() {
  prefs.set('queue', { queue: s.queue.slice(0, 500), index: s.index, shuffle: s.shuffle, repeat: s.repeat });
}

export function restore() {
  const saved = prefs.get('queue', null);
  if (saved && Array.isArray(saved.queue)) {
    s.queue = saved.queue.filter((x) => x && x.key);
    s.index = Math.min(saved.index ?? -1, s.queue.length - 1);
    s.shuffle = !!saved.shuffle;
    s.repeat = ['off', 'all', 'one'].includes(saved.repeat) ? saved.repeat : 'off';
  }
  changed();
}

// ---------- queue operations ----------

export function playList(items, start = 0) {
  if (!items.length) return;
  s.queue = items.slice();
  s.index = Math.max(0, Math.min(start, items.length - 1));
  persist();
  load(true);
}

/** Keep the current item playing and replace everything else in the queue. */
export function replaceUpcoming(items, { markCurrent = null } = {}) {
  const cur = s.queue[s.index];
  if (!cur) { playList(items, 0); return; }
  const keep = markCurrent ? { ...cur, ...markCurrent } : cur;
  s.queue = [keep, ...items.filter((x) => x.key !== cur.key)];
  s.index = 0;
  persist();
  changed();
}

/** Play one item now: insert after the current one (or jump to it if queued). */
export function playNow(item) {
  const existing = s.queue.findIndex((x) => x.key === item.key);
  if (existing >= 0) {
    s.index = existing;
  } else {
    s.queue.splice(s.index + 1, 0, item);
    s.index = s.index + 1;
  }
  persist();
  load(true);
}

export function enqueue(items) {
  const keys = new Set(s.queue.map((x) => x.key));
  const fresh = items.filter((x) => !keys.has(x.key));
  const firstNew = s.queue.length;
  s.queue.push(...fresh);
  if (s.index < 0 && s.queue.length) s.index = 0;
  persist();
  if (s.awaitingMore && fresh.length) {
    s.index = firstNew;
    persist();
    load(true);
  } else {
    changed();
  }
  return fresh.length;
}

export function playNext(item) {
  const existing = s.queue.findIndex((x) => x.key === item.key);
  if (existing >= 0) {
    if (existing === s.index) return;
    s.queue.splice(existing, 1);
    if (existing < s.index) s.index--;
  }
  s.queue.splice(s.index + 1, 0, item);
  if (s.index < 0) s.index = 0;
  persist();
  changed();
}

export function jump(i) {
  if (i < 0 || i >= s.queue.length) return;
  s.index = i;
  persist();
  load(true);
}

export function removeAt(i) {
  if (i < 0 || i >= s.queue.length) return;
  const wasCurrent = i === s.index;
  s.queue.splice(i, 1);
  if (i < s.index) s.index--;
  if (wasCurrent) {
    if (!s.queue.length) { stop(); s.index = -1; }
    else { s.index = Math.min(s.index, s.queue.length - 1); load(!audio.paused); }
  }
  persist();
  changed();
}

export function clearQueue() {
  stop();
  s.queue = [];
  s.index = -1;
  persist();
  changed();
}

export function toggleShuffle() { s.shuffle = !s.shuffle; persist(); changed(); }
export function cycleRepeat() {
  s.repeat = { off: 'all', all: 'one', one: 'off' }[s.repeat];
  persist();
  changed();
}

// ---------- transport ----------

export function toggle() {
  if (!s.queue.length) return;
  if (!audio.src || s.error) { load(true); return; }
  if (audio.paused) audio.play().catch(onPlayRejected);
  else audio.pause();
}

export function next(auto = false) {
  if (!s.queue.length) return;
  if (auto && s.repeat === 'one') { audio.currentTime = 0; audio.play().catch(onPlayRejected); return; }
  let i;
  if (s.shuffle && s.queue.length > 1) {
    do { i = Math.floor(Math.random() * s.queue.length); } while (i === s.index);
  } else {
    i = s.index + 1;
    if (i >= s.queue.length) {
      if (s.repeat !== 'all' && queueEndHandler?.(auto)) {
        audio.pause();
        s.awaitingMore = true;
        s.loading = true;
        changed();
        return;
      }
      if (auto && s.repeat === 'off') { audio.pause(); changed(); return; }
      i = 0;
    }
  }
  s.index = i;
  persist();
  load(true);
}

export function prev() {
  if (!s.queue.length) return;
  if (audio.currentTime > 3) { audio.currentTime = 0; return; }
  s.index = (s.index - 1 + s.queue.length) % s.queue.length;
  persist();
  load(true);
}

export function seek(sec) {
  if (!audio.src || !isFinite(sec)) return;
  audio.currentTime = Math.max(0, sec);
}

function stop() {
  loadToken++;
  probeAbort?.abort();
  dropPrefetch();
  s.awaitingMore = false;
  audio.pause();
  audio.removeAttribute('src');
  audio.load();
  s.mode = '';
  s.loading = false;
}

function onPlayRejected(err) {
  // Autoplay blocked (no user gesture yet) is not an error worth shouting.
  if (err?.name !== 'NotAllowedError' && err?.name !== 'AbortError') {
    console.warn('play() rejected', err);
  }
  changed();
}

// ---------- loading ----------

// Charts and AI radio queue many tracks a platform will not serve (VIP or
// region-locked): skip them instead of stopping, but give up after a run of
// MAX_UNPLAYABLE_RUN failures so a dead platform does not spin through the
// whole queue.
const MAX_UNPLAYABLE_RUN = 5;
let unplayableRun = 0;

function skipUnplayable(item) {
  if (s.repeat === 'one' || unplayableRun >= MAX_UNPLAYABLE_RUN) {
    if (unplayableRun >= MAX_UNPLAYABLE_RUN) toast(`连续 ${unplayableRun} 首无法播放，已停止。可能需要在「管理」里登录平台账号`, 'err', 8000);
    unplayableRun = 0;
    return false;
  }
  const atEnd = !s.shuffle && s.index >= s.queue.length - 1 && s.repeat !== 'all';
  if (atEnd && !queueEndHandler) return false;
  unplayableRun++;
  toast(`跳过「${item.title}」：${s.error}`, 'err', 2500);
  changed();
  next(true);
  return true;
}

function libraryURL(item) {
  return `/api/library/tracks/${encodeURIComponent(item.libraryId)}/stream`;
}

function onlineURL(item, proxy) {
  return `/api/play/${trackPath(item.platform, item.trackId)}${proxy ? '?proxy=1' : ''}`;
}

/**
 * Ask /api/play which path it will take. Preferred: `?resolve=1` returns JSON
 * {mode, url} without touching the CDN. A server without resolve support
 * ignores the parameter, so fall back to reading the plain response without
 * following the redirect: a 302 shows up as an opaque redirect (direct CDN
 * link); a 200/206 carries X-MusicNest-Play-Mode (library | proxy). Error
 * responses carry the JSON reason that <audio> alone could not tell us.
 */
async function probe(url, ctl = null) {
  if (!ctl) {
    probeAbort?.abort();
    ctl = new AbortController();
    probeAbort = ctl;
  }
  const probeURL = url + (url.includes('?') ? '&' : '?') + 'resolve=1';
  const res = await fetch(probeURL, { redirect: 'manual', headers: { Range: 'bytes=0-1' }, signal: ctl.signal, credentials: 'same-origin' });
  if (res.type === 'opaqueredirect' || (res.status >= 300 && res.status < 400)) {
    return 'direct';
  }
  if (res.ok) {
    if ((res.headers.get('content-type') || '').includes('application/json')) {
      try {
        const data = await res.json();
        if (data && typeof data.mode === 'string') return data.mode;
      } catch { /* fall through */ }
    }
    const mode = res.headers.get('X-MusicNest-Play-Mode') || 'proxy';
    ctl.abort(); // drop the body; <audio> makes its own request
    return mode;
  }
  let data = null;
  try { data = await res.json(); } catch { /* not JSON */ }
  throw new ApiError(res.status, data?.error?.code, data?.error?.message || res.statusText, data);
}

async function load(autoplay, { forceProxy = false } = {}) {
  const item = s.queue[s.index];
  const token = ++loadToken;
  probeAbort?.abort();
  audio.pause();
  s.awaitingMore = false;
  s.error = '';
  s.mode = '';
  s.loading = true;
  s.lyrics = [];
  s.lyricIndex = -1;
  s.lyricsState = 'none';
  if (!forceProxy) triedProxy = false;
  changed('track');
  if (!item) { s.loading = false; changed(); return; }
  updateMediaSession(item);
  loadLyrics(item, token);

  let url;
  const pre = takePrefetch(item, forceProxy);
  if (pre) {
    // The spare element already buffered this track: swap roles.
    const old = audio;
    audio = pre.el;
    spare = old;
    old.removeAttribute('src');
    old.load();
    s.mode = pre.mode;
    s.loading = audio.readyState < 3; // its canplay fired while it was the spare
    if (autoplay) audio.play().catch(onPlayRejected);
    changed();
    return;
  }
  if (item.kind === 'library') {
    url = libraryURL(item);
    s.mode = 'local';
  } else {
    url = onlineURL(item, forceProxy);
    // Probe in parallel with <audio>: proxied CDNs can take many seconds to
    // answer, and waiting for the probe first would double that. The probe
    // only labels the source and turns 4xx/5xx into a readable reason.
    probe(url).then((mode) => {
      if (token !== loadToken) return;
      s.mode = mode;
      changed();
    }, (err) => {
      if (token !== loadToken || err?.name === 'AbortError') return;
      audio.pause();
      audio.removeAttribute('src');
      audio.load();
      s.loading = false;
      s.error = errorText(err);
      if (err instanceof ApiError && err.status === 401) { changed(); api('/auth/me').catch(() => {}); return; }
      if (autoplay && skipUnplayable(item)) return;
      toast(`无法播放「${item.title}」：${s.error}`, 'err');
      changed();
    });
  }
  audio.src = url;
  if (autoplay) audio.play().catch(onPlayRejected);
  changed();
}

async function loadLyrics(item, token) {
  s.lyricsState = 'loading';
  try {
    let data;
    if (item.kind === 'library') {
      data = await get(`/library/tracks/${encodeURIComponent(item.libraryId)}/lyrics`, { format: 'json' }, { quiet401: true });
    } else {
      data = await get(`/lyrics/${trackPath(item.platform, item.trackId)}`, { format: 'json' }, { quiet401: true });
    }
    if (token !== loadToken) return;
    s.lyrics = normalizeLyrics(data);
  } catch {
    if (token !== loadToken) return;
    s.lyrics = [];
  }
  s.lyricsState = s.lyrics.length ? 'ready' : 'empty';
  s.lyricIndex = -1;
  changed('lyrics');
}

// ---------- audio events ----------

// Listeners go on both elements; only the one currently playing (`audio`)
// may touch player state, the spare is silent while it buffers.
function bind(el) {
  const on = (type, fn) => el.addEventListener(type, (ev) => { if (el === audio) fn(ev); });
  on('playing', () => { s.loading = false; unplayableRun = 0; changed(); });
  on('pause', () => changed());
  on('waiting', () => { s.loading = true; changed(); });
  on('canplay', () => { s.loading = false; changed(); });
  on('durationchange', () => changed('time'));
  on('ended', () => next(true));
  on('error', onAudioError);
  on('timeupdate', onTimeUpdate);
  if ('mediaSession' in navigator) {
    on('play', () => { navigator.mediaSession.playbackState = 'playing'; });
    on('pause', () => { navigator.mediaSession.playbackState = 'paused'; });
  }
}

function onAudioError() {
  if (!audio.src || !audio.error || s.error) return;
  const item = s.queue[s.index];
  // Direct CDN links can fail (expired, hotlink protection): retry once via
  // the NAS proxy. The probe may still be pending, so "not known to be proxy"
  // is enough; an API error from the probe sets s.error and wins.
  if (item?.kind === 'online' && s.mode !== 'proxy' && !triedProxy) {
    triedProxy = true;
    const at = audio.currentTime;
    load(true, { forceProxy: true }).then(() => { if (at > 0) audio.currentTime = at; });
    return;
  }
  // Give a pending probe a moment to supply the real reason (409, 404…).
  const token = loadToken;
  setTimeout(() => {
    if (token !== loadToken || s.error) return;
    s.loading = false;
    s.error = '音频加载失败';
    toast(`播放失败：${item?.title || ''}`, 'err');
    changed();
  }, 2500);
}

let lastPos = 0;
function onTimeUpdate() {
  if (s.lyrics.length) {
    const i = lineIndexAt(s.lyrics, audio.currentTime * 1000 + 150);
    if (i !== s.lyricIndex) { s.lyricIndex = i; changed('lyric'); }
  }
  emit('player:time', { time: audio.currentTime, duration: snapshot().duration, buffered: bufferedEnd() });
  if (audio.currentTime >= PREFETCH_AFTER_SEC) maybePrefetch();
  const now = Date.now();
  if (now - lastPos > 5000 && 'mediaSession' in navigator && navigator.mediaSession.setPositionState && isFinite(audio.duration)) {
    lastPos = now;
    try {
      navigator.mediaSession.setPositionState({ duration: audio.duration, position: Math.min(audio.currentTime, audio.duration), playbackRate: audio.playbackRate });
    } catch { /* ignore */ }
  }
}

bind(audio);
bind(spare);

function bufferedEnd() {
  try { return audio.buffered.length ? audio.buffered.end(audio.buffered.length - 1) : 0; } catch { return 0; }
}

// ---------- prefetch ----------

// Seconds into the current track before the next one is fetched: skipping
// through a queue should not download every track it passes.
const PREFETCH_AFTER_SEC = 10;
let prefetched = null; // { key, url, mode, el (null on iOS), ready: Promise }
let prefetchAbort = null;

/** The item next() would play, or null when it cannot be known (shuffle, repeat one, end of queue). */
function upcoming() {
  if (s.shuffle || s.repeat === 'one' || s.index < 0) return null;
  let i = s.index + 1;
  if (i >= s.queue.length) {
    if (s.repeat !== 'all') return null;
    i = 0;
  }
  return i === s.index ? null : s.queue[i];
}

function dropPrefetch() {
  prefetchAbort?.abort();
  prefetchAbort = null;
  if (prefetched?.el) {
    prefetched.el.removeAttribute('src');
    prefetched.el.load();
  }
  prefetched = null;
}

function maybePrefetch() {
  const item = upcoming();
  if (!item || s.error || prefetched?.key === item.key) return;
  dropPrefetch();
  const entry = { key: item.key, url: '', mode: '', el: null };
  prefetched = entry;
  if (item.kind === 'library') {
    entry.url = libraryURL(item);
    entry.mode = 'local';
    if (!IOS) startBuffering(entry);
    return;
  }
  entry.url = onlineURL(item, false);
  // Resolve first: it warms the server's download-info cache (the slow
  // platform API call) and tells us whether the track is playable at all.
  const ctl = new AbortController();
  prefetchAbort = ctl;
  probe(entry.url, ctl).then((mode) => {
    if (prefetched !== entry) return;
    entry.mode = mode;
    if (!IOS) startBuffering(entry);
  }, () => {
    if (prefetched === entry) prefetched = { key: item.key, failed: true };
  });
}

function startBuffering(entry) {
  entry.el = spare;
  spare.src = entry.url;
  spare.load();
  changed('prefetch');
}

/** Returns the prefetched entry for item when its element can take over playback. */
function takePrefetch(item, forceProxy) {
  const entry = prefetched;
  prefetched = null;
  prefetchAbort = null;
  if (entry && entry.key === item.key && entry.el && !forceProxy && !entry.el.error && entry.mode) return entry;
  if (entry?.el) {
    entry.el.removeAttribute('src');
    entry.el.load();
  }
  return null;
}

// ---------- Media Session ----------

function updateMediaSession(item) {
  if (!('mediaSession' in navigator)) return;
  const artwork = item.cover ? [{ src: new URL(item.cover, location.href).href, sizes: '512x512' }] : [];
  try {
    navigator.mediaSession.metadata = new MediaMetadata({ title: item.title, artist: item.artist, album: item.album, artwork });
  } catch { /* ignore */ }
}

if ('mediaSession' in navigator) {
  const ms = navigator.mediaSession;
  const set = (a, fn) => { try { ms.setActionHandler(a, fn); } catch { /* unsupported */ } };
  set('play', () => toggle());
  set('pause', () => audio.pause());
  set('previoustrack', () => prev());
  set('nexttrack', () => next());
  set('seekto', (d) => { if (d.seekTime != null) seek(d.seekTime); });
  set('seekbackward', (d) => seek(audio.currentTime - (d.seekOffset || 10)));
  set('seekforward', (d) => seek(audio.currentTime + (d.seekOffset || 10)));
}

/** For debugging / verification only. */
export const _audio = () => ({ audio, spare, prefetched });

/** Source badge text for the current item. */
export function sourceLabel(snap = snapshot()) {
  const cur = snap.current;
  if (!cur) return '';
  if (snap.mode === 'local' || snap.mode === 'library' || cur.kind === 'library') {
    return ['本地', (cur.format || '').toUpperCase()].filter(Boolean).join(' · ');
  }
  if (snap.mode === 'direct') return '在线 · 官方直链';
  if (snap.mode === 'proxy') return '在线 · NAS 代理';
  return '在线';
}
