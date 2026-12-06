// AI radio: records listening signals and keeps an AI-picked queue topped up.

import { get, post, errorText } from './api.js';
import { state, on, emit, prefs } from './store.js';
import { toast } from './ui.js';
import * as P from './player.js';

const r = {
  enabled: false,
  seed: null,      // { type, platform?, id?, title?, artist? } of the running radio
  label: '',
  loading: false,
  starting: false, // startRadio is waiting for the first batch
  failures: 0,     // consecutive refills that failed or came back empty
  retryAt: 0,      // ms timestamp of the next automatic retry, 0 when none
};

// Refill when this many tracks or fewer are left after the current one. A
// refill takes 10–30 s (AI call plus per-song search checks), so keep a few
// songs of slack even for a listener who skips.
const REFILL_WHEN_LEFT = 4;
// Wait before retrying after consecutive failures (ms); the last value repeats.
const RETRY_DELAYS = [15000, 30000, 60000];
let retryTimer = null;
// Bumped by every startRadio and stopRadio: a start whose token is stale was
// cancelled (or superseded) while its first batch was loading.
let startToken = 0;

export const radioState = () => ({ ...r, active: isActive() });

let markReady;
/** Settles once initRadio has read /radio/status (pages that need radioEnabled wait on it). */
export const radioReady = new Promise((resolve) => { markReady = resolve; });

/** Loads /radio/status; call after login. */
export async function initRadio() {
  try {
    const st = await get('/radio/status', null, { quiet401: true });
    r.enabled = !!st.enabled;
  } catch {
    r.enabled = false;
  }
  state.radioEnabled = r.enabled;
  const saved = prefs.get('radio', null);
  if (r.enabled && saved?.seed && P.snapshot().current?.radio) { r.seed = saved.seed; r.label = saved.label || ''; }
  markReady();
  emit('radio', radioState());
}

function isActive() {
  const cur = P.snapshot().current;
  return !!(r.seed && cur?.radio);
}

function itemFrom(t) {
  const item = P.fromTrack(t.track);
  item.radio = true;
  item.reason = t.reason || '';
  return item;
}

function excludeList() {
  const snap = P.snapshot();
  return snap.queue.slice(-60).map((x) => ({ title: x.title, artist: x.artist }));
}

async function fetchBatch(count) {
  const res = await post('/radio/next', { seed: r.seed, count, exclude: excludeList() });
  return (res.tracks || []).map(itemFrom);
}

/** Starts a radio. seed.type: track | playlist | chart | library | history. */
export async function startRadio(seed, label = '') {
  if (r.loading) { toast('电台正在准备中…'); return; }
  const token = ++startToken;
  r.seed = seed;
  r.label = label;
  r.loading = true;
  r.starting = true;
  resetRetry();
  emit('radio', radioState());
  toast(`正在为你准备电台${label ? '：' + label : ''}…（AI 推荐后会逐首搜索校验，约需 10–30 秒）`, '', 8000);
  try {
    const items = await fetchBatch(5);
    if (token !== startToken) return; // stopped while the first batch was loading
    if (!items.length) {
      toast('这次 AI 推荐的歌都没在平台上找到，换个种子试试', 'err');
      r.seed = null;
      return;
    }
    if (seed.type === 'track' && P.snapshot().current?.title === seed.title) {
      // Keep the seed song playing; radio picks follow it.
      P.replaceUpcoming(items, { markCurrent: { radio: true } });
    } else {
      P.playList(items, 0);
    }
    prefs.set('radio', { seed, label });
    toast(`AI 电台已开始，${items.length} 首，后台继续补歌`);
    queueMicrotask(() => refill()); // top up right away instead of waiting for the queue to run low
  } catch (err) {
    if (token !== startToken) return;
    r.seed = null;
    toast(`电台启动失败：${errorText(err)}`, 'err');
  } finally {
    if (token === startToken) {
      r.loading = false;
      r.starting = false;
      emit('radio', radioState());
    }
  }
}

export function stopRadio() {
  startToken++; // cancels a start that is still loading
  r.seed = null;
  if (r.starting) { r.loading = false; r.starting = false; }
  resetRetry();
  prefs.set('radio', null);
  P.cancelAwaitingMore();
  emit('radio', radioState());
}

function resetRetry() {
  clearTimeout(retryTimer);
  retryTimer = null;
  r.failures = 0;
  r.retryAt = 0;
}

/**
 * Fetches the next batch. Failures and empty batches never stop the radio:
 * they back off (15 s, 30 s, then every 60 s) and try again. `now` skips a
 * pending backoff, for a listener who is waiting at the end of the queue.
 */
async function refill({ now = false } = {}) {
  if (r.loading || !isActive()) return;
  if (r.retryAt && !now) return; // a retry is already scheduled
  clearTimeout(retryTimer);
  retryTimer = null;
  r.retryAt = 0;
  r.loading = true;
  emit('radio', radioState());
  let ok = false;
  try {
    const items = await fetchBatch(6);
    if (!isActive()) return; // stopped while the request was running
    ok = items.length > 0 && P.enqueue(items) > 0;
  } catch (err) {
    console.warn('radio refill failed', err);
  } finally {
    r.loading = false;
  }
  if (ok) {
    resetRetry();
  } else if (isActive()) {
    r.failures++;
    const delay = RETRY_DELAYS[Math.min(r.failures, RETRY_DELAYS.length) - 1];
    r.retryAt = Date.now() + delay;
    retryTimer = setTimeout(() => { r.retryAt = 0; refill(); }, delay);
    if (r.failures === 2) toast('AI 电台暂时补不到新歌，会自动重试', 'err');
  }
  emit('radio', radioState());
}

/** Retry a failed refill now instead of waiting for the backoff. */
export function retryNow() { refill({ now: true }); }

// At the end of the queue a running radio waits for the refill instead of
// wrapping back to its first song.
P.setQueueEndHandler(() => {
  if (!isActive()) return false;
  refill({ now: true });
  return true;
});

// ---------- listening history ----------

let cur = null;      // { item, maxTime, duration, playSent }

function send(item, event, position = 0, duration = 0) {
  if (!item) return;
  const platform = item.platform || (item.kind === 'library' ? 'library' : '');
  const id = item.trackId || (item.libraryId != null ? String(item.libraryId) : '');
  if (!platform || !id) return;
  post('/history', {
    platform, id, title: item.title, artist: item.artist, album: item.album,
    event, position_sec: Math.round(position), duration_sec: Math.round(duration),
    source: item.radio ? 'radio' : '',
  }, { quiet401: true }).catch(() => {});
}

function finish() {
  if (!cur) return;
  const { item, maxTime, duration, completeSent } = cur;
  if (!completeSent) {
    if (duration > 0 && maxTime >= duration * 0.8) send(item, 'complete', maxTime, duration);
    else if (cur.playSent && maxTime < 30) send(item, 'skip', maxTime, duration);
  }
  cur = null;
}

/** Thumbs up / down on the current track. Dislike also skips it. */
export function rate(kind) {
  const snap = P.snapshot();
  const item = snap.current;
  if (!item) return;
  send(item, kind === 'like' ? 'like' : 'dislike', snap.time, snap.duration);
  if (cur && cur.item.key === item.key) cur.completeSent = true; // don't also count it as a skip
  if (kind === 'like') toast('已记下：喜欢');
  else { toast('已记下：不喜欢，跳过'); P.next(); }
}

on('player', (snap) => {
  const item = snap.current;
  if (cur && (!item || item.key !== cur.item.key)) finish();
  if (item && !cur) cur = { item, maxTime: 0, duration: snap.duration || 0, playSent: false, completeSent: false };
  if (cur && snap.playing && !cur.playSent) {
    cur.playSent = true;
    send(item, 'play', 0, snap.duration);
  }
  // The user switched to something else. Not while a start is loading: the
  // old queue (say the chart the radio was started from) keeps playing until
  // the first batch arrives, and its track changes must not cancel the radio.
  if (r.seed && !r.starting && item && !item.radio) stopRadio();
  if (isActive() && snap.queue.length - snap.index - 1 <= REFILL_WHEN_LEFT) refill();
});

on('player:time', ({ time, duration }) => {
  if (!cur) return;
  if (time > cur.maxTime) cur.maxTime = time;
  if (duration > 0) cur.duration = duration;
  if (!cur.completeSent && cur.duration > 0 && time >= cur.duration - 1.5) {
    cur.completeSent = true;
    send(cur.item, 'complete', time, cur.duration);
  }
});
