// Download queue, live via SSE (/api/events, event "job").

import { h, clear, fmtBytes, fmtDate, toast, debounce, QUALITY_LABEL } from '../ui.js';
import { get, post, del, errorText } from '../api.js';
import { state, emit, on, platformName } from '../store.js';
import { eventsStatus } from '../events.js';
import { notAvailable, errorNotice } from './common.js';

const ACTIVE = new Set(['queued', 'running']);
const STATUS_LABEL = { queued: '等待中', running: '下载中', done: '✓ 已入库', failed: '失败', canceled: '已取消', skipped: '✓ 已在库' };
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
    known.clear();
    for (const j of data.jobs || []) known.set(j.id, j.status);
    setCount();
  } catch { /* 3b not deployed: no badge */ }
}

on('sse:job', (d) => {
  const job = d?.job;
  if (!job?.id) return;
  known.set(job.id, job.status);
  setCount();
  if (d.type === 'job.done') toast(`已入库：${job.title || job.track_id}`);
  if (d.type === 'job.failed') toast(`下载失败：${job.title || job.track_id}`, 'err');
});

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
      nextBefore = data.next_before || null;
      render();
    } catch (err) {
      if (err.notAvailable) clear(list, notAvailable('下载队列'));
      else if (err.status !== 401) clear(list, errorNotice(err));
    }
  }

  function visible() {
    const all = [...jobs.values()].sort((a, b) => (ACTIVE.has(b.status) - ACTIVE.has(a.status)) || String(b.created_at).localeCompare(String(a.created_at)));
    return all.filter((j) => !filter
      || (filter === 'active' && ACTIVE.has(j.status))
      || (filter === 'done' && (j.status === 'done' || j.status === 'skipped'))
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
    const label = STATUS_LABEL[j.status] || j.status;
    const statusColor = j.status === 'failed' ? 'danger' : (j.status === 'done' || j.status === 'skipped') ? 'good' : 'accent';
    const right = j.status === 'running'
      ? `${pct}%${j.progress?.total ? ` · ${fmtBytes(j.progress.written)} / ${fmtBytes(j.progress.total)}` : ''}`
      : label;
    return h('div.job.tile', { dataset: { id: j.id } },
      h('div.body',
        h('div.head',
          h('div', h('span', { style: { fontSize: '17px', fontWeight: 700 } }, j.title || j.track_id),
            h('span.muted', { style: { fontSize: '14px' } }, ' · ' + [j.artist, platformName(j.platform), QUALITY_LABEL[j.quality] || j.quality].filter(Boolean).join(' · '))),
          h('span.' + statusColor, { style: { fontSize: '14px', fontWeight: 700 } }, right)),
        ACTIVE.has(j.status) ? h('div.progress', { role: 'progressbar', 'aria-valuenow': pct, 'aria-valuemin': 0, 'aria-valuemax': 100 }, h('div', { style: { width: (j.status === 'queued' ? 0 : pct) + '%' } })) : null,
        j.error ? h('div', { style: { marginTop: '8px', lineHeight: 1.5 } }, errorText({ message: j.error.message, code: j.error.code })) : null,
        j.album ? h('div.muted', { style: { fontSize: '13px', marginTop: '6px' } }, j.album) : null,
        h('div.muted', { style: { fontSize: '12px', marginTop: '4px' } }, fmtDate(j.updated_at || j.created_at))),
      h('div.row',
        ACTIVE.has(j.status) ? h('button.btn', { type: 'button', onClick: () => cancel(j) }, '取消') : null,
        j.status === 'failed' || j.status === 'canceled' ? h('button.btn.acc', { type: 'button', onClick: () => retry(j) }, '重试') : null,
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
