// Download targets: "下载到 NAS 音乐库" (library job) or "下载到本地" (the
// browser saves the file). Library files are served as attachments directly;
// anything else is prepared on the server as a browser-target job, and the
// file is saved once the job is done (SSE "job" events, polling as backup).

import { h, toast, modal, QUALITY_LABEL } from './ui.js';
import { get, post, errorText } from './api.js';
import { on, prefs } from './store.js';

export const TARGET_LABEL = { library: '下载到 NAS 音乐库', browser: '下载到本地' };
const TARGET_PREF = 'dlTarget';     // 'ask' | 'library' | 'browser'
const LAST_PREF = 'dlTargetLast';   // last choice made in the dialog

export function downloadQuality() {
  return prefs.get('dlQuality', 'lossless');
}

/** The default target setting: 'ask' (show the choice every time), 'library' or 'browser'. */
export function targetSetting() {
  const v = prefs.get(TARGET_PREF, 'ask');
  return v === 'library' || v === 'browser' ? v : 'ask';
}

export function setTargetSetting(v) {
  prefs.set(TARGET_PREF, v === 'library' || v === 'browser' ? v : 'ask');
}

/** Chips to change the default target (search page, next to the quality picker). */
export function targetSettingChips() {
  const box = h('div.chips', { role: 'group', 'aria-label': '默认下载位置' });
  const render = () => {
    const cur = targetSetting();
    box.replaceChildren(
      h('span.muted', { style: { fontSize: '14px', alignSelf: 'center', marginRight: '4px' } }, '下载到'),
      ...[['ask', '每次询问'], ['library', 'NAS 音乐库'], ['browser', '本地设备']].map(([v, l]) =>
        h('button.chip', { type: 'button', 'aria-pressed': String(cur === v), onClick: () => { setTargetSetting(v); render(); } }, l)));
  };
  render();
  return box;
}

/**
 * Resolves to 'library' | 'browser', or null when dismissed. With a fixed
 * default it resolves at once; otherwise it asks, preselecting the last choice.
 * opts.libraryHint: text shown under the NAS option (e.g. "已在音乐库").
 */
export async function chooseTarget(label, opts = {}) {
  const fixed = targetSetting();
  if (fixed !== 'ask') return fixed;
  const last = prefs.get(LAST_PREF, 'library') === 'browser' ? 'browser' : 'library';
  const choice = await modal(label ? `下载 · ${label}` : '下载', (close) => {
    const remember = h('input', { type: 'checkbox', id: 'dl-remember' });
    const opt = (v, desc) => h('button.opt.opt-stack' + (v === last ? '.cur' : ''), {
      type: 'button', autofocus: v === last, dataset: { target: v },
      onClick: () => close({ target: v, remember: remember.checked }),
    }, h('span', { style: { fontWeight: 700 } }, TARGET_LABEL[v]), h('span.muted', desc));
    return [
      h('div.opts',
        opt('library', opts.libraryHint || '存进 NAS，按 歌手/专辑 整理'),
        opt('browser', opts.browserHint || '保存到这台设备（带封面和标签）')),
      h('label.dl-remember', { for: 'dl-remember' },
        remember, h('span.muted', '记住选择，不再询问（可在搜索页「下载到」更改）')),
      h('div.foot', h('button.btn', { type: 'button', onClick: () => close(null) }, '取消')),
    ];
  });
  if (!choice) return null;
  prefs.set(LAST_PREF, choice.target);
  if (choice.remember) setTargetSetting(choice.target);
  return choice.target;
}

// iOS / iPadOS Safari ignores or mishandles <a download> for some cases;
// navigating to the attachment URL shows the native download sheet instead.
const IS_IOS = /iP(hone|od|ad)/.test(navigator.userAgent)
  || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);

/** Hands a same-origin attachment URL to the browser's download manager. */
export function saveUrl(url, name = '') {
  if (IS_IOS) {
    window.location.href = url;
    return;
  }
  const a = h('a', { href: url, download: name, style: { display: 'none' } });
  document.body.append(a);
  a.click();
  setTimeout(() => a.remove(), 1000);
}

/** A library track straight to this device. */
export function saveLibraryTrack(id, title = '') {
  saveUrl(`/api/library/tracks/${encodeURIComponent(id)}/download`);
  toast(`开始下载到本地：${title || '曲目'}`);
}

// ---- browser-target jobs ----

const pending = new Map(); // job id → { title, timer }

function finishPending(job) {
  const p = pending.get(job.id);
  if (!p) return;
  if (job.status === 'done' && job.file_url) {
    pending.delete(job.id);
    clearInterval(p.timer);
    saveUrl(job.file_url, job.file_name || '');
    // Fallback link in case the browser blocked the automatic download.
    toast(h('span', `已准备好：${job.file_name || p.title} `,
      h('a.accent', { href: job.file_url, download: job.file_name || '', style: { fontWeight: 700 } }, '没开始？点此保存')), '', 12000);
  } else if (job.status === 'failed' || job.status === 'canceled' || job.status === 'expired' || job.status === 'served') {
    pending.delete(job.id);
    clearInterval(p.timer);
    if (job.status === 'failed') toast(`下载到本地失败：${job.title || p.title}：${job.error?.message || ''}`.slice(0, 300), 'err');
  }
}

on('sse:job', (d) => {
  const job = d?.job;
  if (job?.target === 'browser' && job.id) finishPending(job);
});

export function trackBrowserJob(job, title = job?.title || '') {
  if (pending.has(job.id)) return;
  // SSE normally delivers job.done; polling covers a missing event stream.
  const timer = setInterval(async () => {
    try { finishPending(await get(`/downloads/${encodeURIComponent(job.id)}`, null, { quiet401: true })); }
    catch (err) { if (err?.status === 404) { clearInterval(timer); pending.delete(job.id); } }
  }, 2500);
  pending.set(job.id, { title, timer });
  finishPending(job);
}

/**
 * Download an online track. opts.libraryTrackId: when the track is already in
 * the library, "到本地" serves that file directly.
 */
export async function downloadOnline(platform, trackId, title, opts = {}) {
  const quality = opts.quality || downloadQuality();
  const target = opts.target || await chooseTarget(title, opts.libraryTrackId ? { libraryHint: '已在音乐库中' } : {});
  if (!target) return null;
  if (target === 'browser' && opts.libraryTrackId) {
    saveLibraryTrack(opts.libraryTrackId, title);
    return null;
  }
  try {
    const job = await post('/downloads', { platform, track_id: String(trackId), quality, target });
    if (target === 'browser') {
      toast(`正在准备本地下载（${QUALITY_LABEL[job?.quality] || QUALITY_LABEL[quality] || quality}）：${title}`);
      trackBrowserJob(job, title);
    } else {
      toast(job?.status === 'skipped' ? `音乐库已有：${title}` : `已加入下载（${QUALITY_LABEL[quality] || quality}）：${title}`);
    }
    return job;
  } catch (err) {
    toast(`下载失败：${errorText(err)}`, 'err');
    return null;
  }
}

/**
 * Download several online tracks with one target choice. items:
 * [{ platform, id, title }]. Library jobs are queued on the server (its own
 * concurrency limit applies); browser jobs each save a file when ready.
 */
export async function downloadMany(items, opts = {}) {
  if (!items.length) return;
  const quality = opts.quality || downloadQuality();
  const target = opts.target || await chooseTarget(`${items.length} 首`, {
    browserHint: items.length > 1 ? '逐个保存到这台设备；浏览器可能会询问是否允许多个下载' : undefined,
  });
  if (!target) return;
  let queued = 0;
  let existing = 0;
  const failed = [];
  let next = 0;
  const worker = async () => {
    while (next < items.length) {
      const it = items[next++];
      try {
        const job = await post('/downloads', { platform: it.platform, track_id: String(it.id), quality, target });
        if (target === 'browser') trackBrowserJob(job, it.title);
        if (job?.status === 'skipped') existing++; else queued++;
      } catch (err) {
        failed.push(`${it.title}：${errorText(err)}`);
      }
    }
  };
  toast(`正在提交 ${items.length} 首…`);
  await Promise.all(Array.from({ length: Math.min(4, items.length) }, worker));
  const parts = [];
  if (queued) parts.push(target === 'browser' ? `${queued} 首正在准备本地下载` : `已加入下载 ${queued} 首（${QUALITY_LABEL[quality] || quality}）`);
  if (existing) parts.push(`音乐库已有 ${existing} 首`);
  if (failed.length) parts.push(`失败 ${failed.length} 首`);
  toast(parts.join('，') + (failed.length ? `：${failed.slice(0, 3).join('；')}`.slice(0, 300) : ''), failed.length ? 'err' : '', failed.length ? 10000 : 0);
}
