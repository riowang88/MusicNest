// Download queue, live via SSE (/api/events, event "job").

import { h, clear, fmtBytes, fmtDate, toast, debounce, QUALITY_LABEL } from '../ui.js';
import { get, post, del, errorText, ApiError } from '../api.js';
import { state, emit, on, platformName } from '../store.js';
import { eventsStatus } from '../events.js';
import { pageError, errorNotice } from './common.js';
import { saveUrl, trackBrowserJob } from '../download.js';

const ACTIVE = new Set(['queued', 'running']);
const STATUS_LABEL = { queued: '等待中', running: '下载中', done: '✓ 已入库', failed: '失败', canceled: '已取消', skipped: '✓ 已在库' };
// Browser-target ("下载到本地") jobs: the file waits on the server until fetched once.
const BROWSER_LABEL = { queued: '等待中', running: '准备中', done: '✓ 待保存', served: '✓ 已保存到本地', expired: '已过期', failed: '失败', canceled: '已取消' };
const isBrowser = (j) => j.target === 'browser';
const FILTERS = [['', '全部'], ['active', '进行中'], ['done', '已完成'], ['failed', '失败']];

// ---- nav badge (active job count), kept current from SSE ----
const known = new Map(); // id → status

function setCount() {
  let n = 0;
  for (const st of known.values()) if (ACTIVE.has(st)) n++;
  if (n !== state.activeDownloads) {
    state.activeDownloads = n;
    emit('downloads:count', n);
  }
}

export async function refreshDownloadBadge() {
  try {
    const data = await get('/downloads', { limit: 200 }, { quiet401: true });
    const local = await get('/downloads', { target: 'browser' }, { quiet401: true }).catch(() => ({ jobs: [] }));
    known.clear();
    for (const j of [...(data.jobs || []), ...(local.jobs || [])]) known.set(j.id, j.status);
    setCount();
  } catch { /* 3b not deployed: no badge */ }
}

on('sse:job', (d) => {
  const job = d?.job;
  if (!job?.id) return;
  known.set(job.id, job.status);
  setCount();
  if (isBrowser(job)) return; // download.js reports these
  if (d.type === 'job.done') toast(`已入库：${job.title || job.track_id}`);
  if (d.type === 'job.failed') toast(`下载失败：${job.title || job.track_id}`, 'err');
});

// Failure reason: prefer a specific error_code (platform_auth_required,
// unavailable, …) when the server sends one, else the message.
function jobError(j) {
  const code = j.error_code || j.error?.code;
  const known = code && code !== 'download_failed' ? errorText(new ApiError(0, code, j.error?.message)) : '';
  let msg = String(j.error?.message || '');
  if (!known && /paid track|content unavailable/i.test(msg)) msg = '付费或下架曲目，无法下载';
  return known && known !== msg ? `${known}${msg ? '：' + msg.slice(0, 200) : ''}` : msg.slice(0, 300) || '下载失败';
}

// ---- page ----
export function downloadsPage(main) {
  let filter = '';
  let jobs = new Map();
  let nextBefore = null;
  const list = h('div.stack');
  const stats = h('p.lead');
  const chips = h('div.subnav', { role: 'group', 'aria-label': '筛选' });
  const live = h('span.tag');

  function renderChips() {
    clear(chips, FILTERS.map(([v, l]) => h('button.chip', { type: 'button', 'aria-pressed': String(filter === v), onClick: () => { filter = v; renderChips(); render(); } }, l)));
  }
  function renderLive(s = eventsStatus()) {
    live.textContent = { live: '● 实时', connecting: '连接中…', unavailable: '实时更新不可用', off: '未连接' }[s] || s;
    live.className = 'tag' + (s === 'live' ? ' good' : '');
  }

  async function load(more = false) {
    try {
      const data = await get('/downloads', { limit: 100, before: more ? nextBefore : undefined });
      if (!more) jobs = new Map();
      for (const j of data.jobs || []) jobs.set(j.id, j);
      if (!more) {
        const local = await get('/downloads', { target: 'browser' }).catch(() => ({ jobs: [] }));
        for (const j of local.jobs || []) jobs.set(j.id, j);
      }
      nextBefore = data.next_before || null;
      render();
    } catch (err) {
      if (err.status !== 401) clear(list, pageError(err, '下载队列'));
    }
  }

  function visible() {
    const all = [...jobs.values()].sort((a, b) => (ACTIVE.has(b.status) - ACTIVE.has(a.status)) || String(b.created_at).localeCompare(String(a.created_at)));
    return all.filter((j) => !filter
      || (filter === 'active' && ACTIVE.has(j.status))
      || (filter === 'done' && (j.status === 'done' || j.status === 'skipped' || j.status === 'served'))
      || (filter === 'failed' && (j.status === 'failed' || j.status === 'canceled')));
  }

  function render() {
    const all = [...jobs.values()];
    const running = all.filter((j) => j.status === 'running').length;
    const queued = all.filter((j) => j.status === 'queued').length;
    stats.textContent = `进行中 ${running} · 等待 ${queued} · 共 ${all.length}`;
    const rows = visible().map(jobCard);
    clear(list,
      rows.length ? rows : h('div.tile.notice', filter ? '没有符合条件的任务' : '没有下载任务。在搜索结果里点「下载」。'),
      nextBefore ? h('button.btn', { type: 'button', style: { alignSelf: 'center' }, onClick: () => load(true) }, '加载更早的任务') : null,
      queued > 1 ? h('div.tile.notice.dashed.row', { style: { justifyContent: 'space-between' } }, h('span.muted', `等待中 ${queued} 首`),
        h('button.btn', { type: 'button', onClick: cancelQueued }, '全部取消')) : null);
  }

  function jobCard(j) {
    const pct = j.progress?.total ? Math.min(100, Math.round((j.progress.written / j.progress.total) * 100)) : 0;
    const local = isBrowser(j);
    const label = (local ? BROWSER_LABEL : STATUS_LABEL)[j.status] || j.status;
    const statusColor = j.status === 'failed' ? 'danger' : (j.status === 'done' || j.status === 'skipped' || j.status === 'served') ? 'good' : j.status === 'expired' ? 'muted' : 'accent';
    // total is 0 while unknown: show bytes so far instead of a stuck 0%.
    const right = j.status !== 'running' ? label
      : j.progress?.total ? `${pct}% · ${fmtBytes(j.progress.written)} / ${fmtBytes(j.progress.total)}`
      : j.progress?.written ? `已下载 ${fmtBytes(j.progress.written)}` : '准备中…';
    return h('div.job.tile', { dataset: { id: j.id } },
      h('div.body',
        h('div.head',
          h('div', local ? h('span.tag', { style: { marginRight: '8px' } }, '到本地') : null,
            h('span', { style: { fontSize: '17px', fontWeight: 700 } }, j.title || j.track_id),
            h('span.muted', { style: { fontSize: '14px' } }, ' · ' + [j.artist, platformName(j.platform), QUALITY_LABEL[j.quality] || j.quality].filter(Boolean).join(' · '))),
          h('span.' + statusColor, { style: { fontSize: '14px', fontWeight: 700 } }, right)),
        ACTIVE.has(j.status) ? h('div.progress', { role: 'progressbar', 'aria-valuenow': pct, 'aria-valuemin': 0, 'aria-valuemax': 100 }, h('div', { style: { width: (j.status === 'queued' ? 0 : pct) + '%' } })) : null,
        j.error && j.status !== 'canceled' ? h('div', { style: { marginTop: '8px', lineHeight: 1.5, wordBreak: 'break-word' }, title: j.error?.message || '' }, jobError(j)) : null,
        j.path ? h('div.path', j.path) : (j.album ? h('div.muted', { style: { fontSize: '13px', marginTop: '6px' } }, j.album) : null),
        local && j.status === 'done' && j.file_name ? h('div.muted', { style: { fontSize: '13px', marginTop: '4px' } }, `${j.file_name} · ${fmtBytes(j.size)} · ${fmtDate(j.expires_at)} 前有效，只能下载一次`) : null,
        h('div.muted', { style: { fontSize: '12px', marginTop: '4px' } }, fmtDate(j.updated_at || j.created_at))),
      h('div.row',
        ACTIVE.has(j.status) ? h('button.btn', { type: 'button', onClick: () => cancel(j) }, '取消') : null,
        j.status === 'failed' || j.status === 'canceled' || j.status === 'expired' ? h('button.btn.acc', { type: 'button', onClick: () => retry(j) }, '重试') : null,
        local && j.status === 'done' && j.file_url ? h('button.btn.acc', { type: 'button', onClick: () => saveUrl(j.file_url, j.file_name || '') }, '保存到本地') : null,
        j.library_track_id ? h('a.accent', { href: '/library', style: { fontSize: '14px', fontWeight: 700 } }, '在音乐库中查看 ›') : null,
        !ACTIVE.has(j.status) ? h('button.btn.sm', { type: 'button', onClick: () => cancel(j, true) }, '移除') : null));
  }

  async function cancel(j, removeOnly = false) {
    try {
      await del(`/downloads/${encodeURIComponent(j.id)}`);
      if (removeOnly) jobs.delete(j.id);
      else jobs.set(j.id, { ...j, status: 'canceled' });
      known.set(j.id, removeOnly ? 'removed' : 'canceled');
      setCount();
      render();
    } catch (err) { toast(errorText(err), 'err'); }
  }
  async function retry(j) {
    try {
      const nj = await post(`/downloads/${encodeURIComponent(j.id)}/retry`);
      if (nj?.target === 'browser') trackBrowserJob(nj, j.title);
      if (nj?.id) { jobs.delete(j.id); jobs.set(nj.id, nj); known.set(nj.id, nj.status); setCount(); }
      render();
    } catch (err) { toast(errorText(err), 'err'); }
  }
  async function cancelQueued() {
    for (const j of [...jobs.values()].filter((x) => x.status === 'queued')) await cancel(j);
  }

  clear(main,
    h('div.page-head',
      h('div', h('h1.title', '下载'), stats),
      h('div.row', live, chips)),
    list);
  renderChips();
  renderLive();
  clear(list, h('div.empty', '加载中…'));
  load();

  const repaint = debounce(render, 120);
  const offs = [
    on('sse:job', (d) => { if (d?.job?.id) { jobs.set(d.job.id, { ...(jobs.get(d.job.id) || {}), ...d.job }); repaint(); } }),
    on('events:status', (s) => { renderLive(s); if (s === 'live') load(); }),
  ];
  return () => offs.forEach((f) => f());
}
