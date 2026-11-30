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
  exhausted: 0,    // consecutive batches that came back empty
};

export const radioState = () => ({ ...r, active: isActive() });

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

/** Starts a radio. seed.type: track | playlist | library | history. */
export async function startRadio(seed, label = '') {
  if (r.loading) { toast('电台正在准备中…'); return; }
  r.seed = seed;
  r.label = label;
  r.loading = true;
  r.exhausted = 0;
  emit('radio', radioState());
  toast(`正在为你准备电台${label ? '：' + label : ''}…（AI 推荐后会逐首搜索校验，约需 10–30 秒）`, '', 8000);
  try {
    const items = await fetchBatch(5);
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
    toast(`AI 电台已开始，${items.length} 首`);
  } catch (err) {
    r.seed = null;
    toast(`电台启动失败：${errorText(err)}`, 'err');
  } finally {
    r.loading = false;
    emit('radio', radioState());
  }
}

export function stopRadio() {
  r.seed = null;
  prefs.set('radio', null);
  emit('radio', radioState());
}

async function refill() {
  if (r.loading || !isActive() || r.exhausted >= 2) return;
  r.loading = true;
  try {
    const items = await fetchBatch(6);
    r.exhausted = items.length ? 0 : r.exhausted + 1;
    if (items.length) P.enqueue(items);
  } catch (err) {
    r.exhausted++;
    console.warn('radio refill failed', err);
  } finally {
    r.loading = false;
  }
}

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
  if (r.seed && item && !item.radio) stopRadio(); // the user switched to something else
  if (isActive() && snap.queue.length - snap.index - 1 <= 2) refill();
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
