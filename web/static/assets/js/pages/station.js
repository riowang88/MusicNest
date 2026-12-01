// AI radio page: pick a seed, see what plays next and why, and where a refill stands.

import { h, clear, icon, cover, toast, modal } from '../ui.js';
import { get, errorText } from '../api.js';
import { state, on, platformName } from '../store.js';
import { startRadio, stopRadio, rate, radioState, retryNow, radioReady } from '../radio.js';
import * as P from '../player.js';

const SEED_LABEL = { history: '收听历史', library: '整个音乐库', playlist: '歌单', track: '单曲', chart: '榜单' };

export async function radioPage(main) {
  await radioReady;
  if (!state.radioEnabled) {
    clear(main,
      h('div.page-head', h('div', h('h1.title', 'AI 电台'))),
      h('div.tile.notice', 'AI 电台未开启。管理员可以在「管理 › AI 电台」里配置 AI 接口后开启。'));
    return;
  }

  const seeds = h('div.chips', { role: 'group', 'aria-label': '电台种子' });
  const now = h('div');
  const status = h('div', { 'aria-live': 'polite' });
  const queue = h('div.stack.radio-queue');
  clear(main,
    h('div.page-head', h('div', h('h1.title', 'AI 电台'), h('p.lead', '选一个起点，AI 按口味推荐，逐首在平台上搜索校验后加入队列。喜欢 / 不喜欢会影响后面的推荐。'))),
    h('div.radio-seeds', h('div.muted.radio-label', '从哪里开始'), seeds),
    now, status, queue);

  function seedChip(label, active, onClick) {
    return h('button.chip' + (active ? '.cur' : ''), { type: 'button', 'aria-pressed': active ? 'true' : 'false', onClick }, label);
  }

  function renderSeeds() {
    const rs = radioState();
    const t = rs.active ? rs.seed?.type : '';
    const cur = P.snapshot().current;
    clear(seeds,
      seedChip('按收听历史', t === 'history', () => startRadio({ type: 'history' }, '我的口味')),
      seedChip('整个音乐库', t === 'library', () => startRadio({ type: 'library' }, '音乐库')),
      seedChip(t === 'playlist' ? `歌单：${rs.label}` : '某个歌单 ▾', t === 'playlist', pickPlaylist),
      seedChip(t === 'chart' ? `榜单：${rs.label}` : '某个榜单 ▾', t === 'chart', pickChart),
      t === 'track'
        ? seedChip(`单曲：${rs.label}`, true, () => {})
        : (cur && cur.kind === 'online'
          ? seedChip(`以正在播放的《${cur.title}》`, false, () => startRadio({ type: 'track', platform: cur.platform, id: cur.trackId, title: cur.title, artist: cur.artist }, cur.title))
          : null));
  }

  async function pickPlaylist() {
    let lists;
    try { lists = (await get('/playlists')).playlists || []; } catch (err) { toast(`读取歌单失败：${errorText(err)}`, 'err'); return; }
    if (!lists.length) { toast('还没有歌单', 'err'); return; }
    const pl = await modal('用哪个歌单开电台', (close) => [
      h('div.opts', lists.map((x) => h('button.opt', { type: 'button', onClick: () => close(x) }, h('span', x.name), h('span.muted', `${x.item_count ?? 0} 首`)))),
      h('div.foot', h('button.btn', { type: 'button', onClick: () => close(null) }, '取消')),
    ]);
    if (pl) startRadio({ type: 'playlist', id: String(pl.id) }, pl.name);
  }

  async function pickChart() {
    let data;
    try { data = await get('/charts'); } catch (err) { toast(`读取榜单失败：${errorText(err)}`, 'err'); return; }
    const charts = (data.groups || []).flatMap((g) => g.charts.map((c) => ({ ...c, group: g.name })));
    const c = await modal(`用哪个榜单开电台 · ${platformName(data.platform)}`, (close) => [
      h('div.opts', { style: { maxHeight: '60vh', overflowY: 'auto' } }, charts.map((x) => h('button.opt', { type: 'button', onClick: () => close(x) }, h('span', x.title), h('span.muted', x.group || '')))),
      h('div.foot', h('button.btn', { type: 'button', onClick: () => close(null) }, '取消')),
    ]);
    if (c) startRadio({ type: 'chart', platform: data.platform, id: String(c.id), title: c.title }, c.title);
  }

  function renderNow(snap, rs) {
    const cur = snap.current;
    if (!rs.active || !cur) {
      clear(now, h('div.tile.notice.dashed', rs.loading ? '正在准备电台…（AI 推荐后逐首搜索校验，约 10–30 秒）' : '电台没在播放。选上面的一个起点开始。'));
      return;
    }
    clear(now, h('div.tile.radio-now',
      cover(cur.cover, 96),
      h('div', { style: { minWidth: 0 } },
        h('div.muted', { style: { fontSize: '13px' } }, `电台 · ${SEED_LABEL[rs.seed?.type] || ''}${rs.label ? '《' + rs.label + '》' : ''} · 第 ${snap.index + 1} 首`),
        h('div.radio-now-title.ellipsis', cur.title),
        h('div.muted.ellipsis', [cur.artist, cur.album].filter(Boolean).join(' · ')),
        cur.reason ? h('div.radio-reason', `AI：${cur.reason}`) : null,
        h('div.row', { style: { marginTop: '10px' } },
          h('button.btn', { type: 'button', onClick: () => P.toggle() }, icon(snap.playing ? 'pause' : 'play', 16), snap.playing ? '暂停' : '播放'),
          h('button.btn', { type: 'button', onClick: () => rate('like') }, icon('heart', 16), '喜欢'),
          h('button.btn', { type: 'button', onClick: () => rate('dislike') }, icon('thumbdown', 16), '不喜欢，跳过'),
          h('button.btn', { type: 'button', onClick: () => P.next() }, icon('next', 16), '下一首'),
          h('button.btn.danger', { type: 'button', onClick: () => { stopRadio(); toast('已退出 AI 电台，当前队列保留'); render(); } }, '退出电台')))));
  }

  function renderStatus(snap, rs) {
    if (!rs.active) { clear(status); return; }
    const left = Math.max(0, snap.queue.length - snap.index - 1);
    let cls = 'ok';
    let text = `队列还有 ${left} 首，剩 4 首时自动补歌`;
    let action = null;
    if (rs.retryAt) {
      const sec = Math.max(1, Math.round((rs.retryAt - Date.now()) / 1000));
      cls = rs.failures >= 4 ? 'stop' : 'wait';
      text = `${snap.awaitingMore ? '已到队尾，' : ''}暂时补不到新歌，${sec} 秒后重试（已连续失败 ${rs.failures} 次）`;
      action = rs.failures >= 4
        ? h('span.muted', '可以换个起点试试')
        : h('button.btn.sm', { type: 'button', onClick: retryNow }, '现在重试');
    } else if (rs.loading) {
      cls = 'load';
      text = snap.awaitingMore ? '已到队尾，正在补歌…' : '正在补歌：AI 推荐后逐首搜索校验';
    } else if (snap.awaitingMore) {
      cls = 'load';
      text = '已到队尾，正在等补歌…';
    }
    clear(status, h(`div.radio-status.${cls}`, h('span.dot'), h('span', text), action));
  }

  function renderQueue(snap, rs) {
    if (!rs.active) { clear(queue); return; }
    const pre = P._audio().prefetched;
    const from = Math.max(0, snap.index - 2);
    clear(queue, snap.queue.slice(from).map((item, k) => {
      const i = from + k;
      const cur = i === snap.index;
      const tag = cur ? h('span.tag.cur', '正在播放')
        : (pre && pre.key === item.key && pre.el ? h('span.tag.good', '已预取')
          : h('span.tag', item.kind === 'library' ? '音乐库' : platformName(item.platform)));
      return h('button.tile.radio-row' + (cur ? '.cur' : '') + (i < snap.index ? '.done' : ''), { type: 'button', onClick: () => { if (!cur) P.jump(i); } },
        h('span.radio-i', String(i + 1)),
        h('div', { style: { minWidth: 0, textAlign: 'left' } },
          h('div.ellipsis', { style: { fontWeight: 600 } }, item.title),
          h('div.muted.ellipsis', { style: { fontSize: '13px' } }, item.artist || ''),
          item.reason ? h('div.radio-reason', i < snap.index ? '已播' : `AI：${item.reason}`) : null),
        tag);
    }));
  }

  function render() {
    const snap = P.snapshot();
    const rs = radioState();
    renderSeeds();
    renderNow(snap, rs);
    renderStatus(snap, rs);
    renderQueue(snap, rs);
  }

  render();
  let lastKey = '';
  const offs = [
    on('player', (snap) => {
      // Re-render on track, queue or play-state changes, not on every tick.
      const key = `${snap.current?.key}|${snap.index}|${snap.queue.length}|${snap.playing}|${snap.awaitingMore}|${snap.loading}|${P._audio().prefetched?.key || ''}`;
      if (key !== lastKey) { lastKey = key; render(); }
    }),
    on('radio', render),
  ];
  const timer = setInterval(() => { if (radioState().retryAt) renderStatus(P.snapshot(), radioState()); }, 1000);
  return () => { offs.forEach((f) => f()); clearInterval(timer); };
}
