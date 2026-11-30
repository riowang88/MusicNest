// Admin: platform accounts, settings, API key, audit log. Admin sessions only.

import { h, clear, icon, toast, modal, confirmDialog, debounce, fmtDate, QUALITY_LABEL } from '../ui.js';
import { get, post, patch, put, del, errorText, ApiError } from '../api.js';
import { navigate } from '../router.js';
import { errorNotice } from './common.js';
import { platformName, platformInfo } from '../store.js';
import { initRadio } from '../radio.js';

const TABS = [
  ['accounts', '平台账号'],
  ['settings', '设置'],
  ['ai', 'AI 电台'],
  ['apikey', 'API 密钥'],
  ['audit', '操作日志'],
];

export function adminPage(main, { params }) {
  const tab = TABS.some(([k]) => k === params.tab) ? params.tab : 'accounts';
  const body = h('section.stack');
  clear(main,
    h('div.subnav', { role: 'tablist', 'aria-label': '管理' }, TABS.map(([k, l]) =>
      h('button.chip', { type: 'button', role: 'tab', 'aria-selected': String(k === tab), 'aria-pressed': String(k === tab), onClick: () => navigate('/admin/' + k) }, l))),
    body);
  const run = { accounts, settings, ai: aiSettings, apikey, audit }[tab];
  run(body).catch((err) => {
    if (err instanceof ApiError && err.status === 403) clear(body, h('div.tile.notice', h('span.danger', '没有权限：需要管理员会话。')));
    else if (err?.status !== 401) clear(body, errorNotice(err));
  });
}

// ---------- accounts ----------

const IMPORT_LABEL = { applemusic: '导入 Token', spotify: '导入 sp_dc' };

async function accounts(body) {
  clear(body, head('平台账号', '登录状态决定可下载的音质。Cookie 只保存在 NAS 本地，页面只显示状态与掩码，不会回传明文。'), h('div.empty', '加载中…'));
  // The list comes from the server's status cache (instant); cards whose
  // status is missing or being refreshed are fetched one by one and fill in
  // independently.
  const data = await get('/admin/accounts');
  const grid = h('div.grid');
  const cards = new Map();
  for (const acc of data.accounts || []) {
    const card = accountCard(acc);
    cards.set(acc.platform, card);
    grid.append(card);
  }
  clear(body, head('平台账号', '登录状态决定可下载的音质。Cookie 只保存在 NAS 本地，页面只显示状态与掩码，不会回传明文。'), globalProxyBlock(), grid);
  for (const acc of data.accounts || []) {
    if (acc.refreshing || acc.view?.state === 'loading') refreshCard(cards.get(acc.platform));
  }

  function accountCard(acc) {
    const card = h('div.tile.card', { dataset: { platform: acc.platform } });
    fill(card, acc);
    return card;
  }

  async function refreshCard(card) {
    if (!card || !card.isConnected) return;
    card.classList.add('acc-refreshing');
    try {
      const r = await get(`/admin/accounts/${encodeURIComponent(card.dataset.platform)}`);
      if (r.account && card.isConnected) fill(card, r.account);
    } catch { /* keep the cached card */ } finally {
      card.classList.remove('acc-refreshing');
    }
  }

  function fill(card, acc) {
    const v = acc.view || { state: 'unsupported', label: '不支持查询', details: [] };
    const st = acc.status;
    const creds = acc.credentials || [];
    const msg = h('div.acc-msg', { role: 'status' });
    const errText = acc.status_error ? (typeof acc.status_error === 'string' ? acc.status_error : (acc.status_error.message || JSON.stringify(acc.status_error))) : '';
    const details = v.details || [];
    const hasDetails = details.length || errText || creds.length || st?.summary;
    const open = card.querySelector('details.acc-details')?.open;
    clear(card,
      h('div.acc-head',
        h('span.acc-name', acc.display_name || acc.platform),
        h('span.pill.pill-' + v.state, v.label)),
      v.account ? h('div.acc-line.acc-account', { title: v.account }, v.account) : null,
      v.tier || v.expiry ? h('div.acc-line.acc-tier', [v.tier, v.expiry].filter(Boolean).join(' · ')) : null,
      v.health ? h('div.acc-line.acc-health.health-' + v.state, { title: v.health }, clip(v.health, 120)) : null,
      v.state === 'unsupported' && !creds.length && !acc.can_check_cookie ? h('div.acc-line.muted', '无需账号') : null,
      acc.checked_at && v.state !== 'unsupported' ? h('div.acc-checked', `状态更新于 ${fmtAgo(acc.checked_at)}` + (acc.check_ms ? ` · 用时 ${(acc.check_ms / 1000).toFixed(1)}s` : '') + (acc.refreshing ? ' · 刷新中…' : '')) : null,
      hasDetails ? h('details.acc-details', { open: !!open },
        h('summary', '详情'),
        details.length ? h('dl.acc-kv', details.map((d) => d.key
          ? [h('dt', d.key), h('dd', { title: d.value }, d.value || '—')]
          : [h('dd.acc-kv-full', d.value)])) : null,
        errText ? h('div.warn.acc-err', clip(errText, 400)) : null,
        creds.length ? h('div.acc-creds', h('div.k', '凭据（掩码）'), creds.map((c) =>
          h('div.mono', `${c.key} = `, c.configured ? `${c.masked}（${c.length} 字符）` : h('span.muted', '未配置')))) : null) : null,
      networkSection(acc),
      msg,
      h('div.row.acc-actions',
        acc.can_check_cookie ? h('button.btn', { type: 'button', onClick: (e) => check(e.currentTarget, msg) }, '检查') : null,
        acc.supports_qr ? h('button.btn.acc', { type: 'button', onClick: () => qrLogin(card, acc) }, '扫码登录') : null,
        acc.can_import_cookie ? h('button.btn' + (acc.supports_qr ? '' : '.acc'), { type: 'button', onClick: () => importCookie(card, acc) }, IMPORT_LABEL[acc.platform] || '导入 Cookie') : null),
    );
  }

  async function check(btn, msg) {
    const card = btn.closest('.card');
    btn.disabled = true;
    msg.textContent = '检查中…';
    try {
      const r = await post(`/admin/accounts/${encodeURIComponent(card.dataset.platform)}/check`);
      msg.className = 'acc-msg ' + (r.ok ? 'good' : 'danger');
      const full = (r.ok ? '✓ ' : '✗ ') + (r.message || (r.ok ? '有效' : '无效'));
      msg.textContent = clip(full);
      msg.title = full;
      refreshCard(card).then(() => { const m = card.querySelector('.acc-msg'); if (m) { m.className = 'acc-msg ' + (r.ok ? 'good' : 'danger'); m.textContent = clip(full); m.title = full; } });
    } catch (err) {
      msg.className = 'acc-msg danger';
      msg.textContent = clip(errorText(err));
      msg.title = errorText(err);
    } finally {
      btn.disabled = false;
    }
  }

  // ---- network (proxy) ----

  function networkSection(acc) {
    const box = h('div.net-body', h('div.muted', '加载中…'));
    const det = h('details.acc-details.net', { onToggle: () => { if (det.open && !det.dataset.loaded) { det.dataset.loaded = '1'; loadNet(acc, box); } } },
      h('summary', '网络'), box);
    return det;
  }

  async function loadNet(acc, box) {
    const base = `/admin/accounts/${encodeURIComponent(acc.platform)}/proxy`;
    let p;
    try { p = await get(base); } catch (err) { clear(box, h('div.danger', errorText(err))); return; }
    const modeSel = h('select.field.sm', { 'aria-label': 'API 请求路线' },
      [['global', '跟随全局代理'], ['direct', '直连（不走应用代理）'], ['custom', '自定义代理']].map(([v, l]) => h('option', { value: v, selected: p.mode === v }, l)));
    const url = h('input.field.sm.mono', { placeholder: 'http://192.168.31.18:7777 或 socks5://…', value: p.custom?.url || '', spellcheck: false, autocomplete: 'off' });
    const authNote = h('div.net-note', p.custom?.auth_set ? '已保存代理账号密码（不显示）；地址不变时保留，换地址需在 URL 里重新填写。' : '需要认证时写成 http://用户:密码@主机:端口，密码只保存在 NAS。');
    const dlSel = h('select.field.sm', { 'aria-label': '音频下载路线' },
      [['global', '跟随全局下载代理'], ['direct', '直连'], ['api', '同 API 路线'], ['custom', '自定义代理']].map(([v, l]) => h('option', { value: v, selected: p.download_mode === v }, l)));
    const dlUrl = h('input.field.sm.mono', { placeholder: 'socks5://…', value: p.download_custom?.url || '', spellcheck: false, autocomplete: 'off' });
    const eff = h('div.net-eff');
    const result = h('div.net-result', { role: 'status' });
    const sync = () => {
      url.hidden = authNote.hidden = modeSel.value !== 'custom';
      dlUrl.hidden = dlSel.value !== 'custom';
    };
    const showEff = (v) => clear(eff,
      h('div', h('span.k', '当前 API 路线 '), h('span.mono', v.effective_api)),
      h('div', h('span.k', '当前下载路线 '), h('span.mono', v.effective_download)),
      v.runtime_apply ? null : h('div.warn', '此平台改动需重启后生效'));
    modeSel.addEventListener('change', sync);
    dlSel.addEventListener('change', sync);
    sync(); showEff(p);
    const save = h('button.btn.sm.primary', { type: 'button', onClick: async () => {
      save.disabled = true;
      try {
        const r = await put(base, { mode: modeSel.value, url: url.value.trim(), download_mode: dlSel.value, download_url: dlUrl.value.trim() });
        showEff(r.proxy);
        result.className = 'net-result good';
        result.textContent = r.applied ? '已保存并立即生效' : (r.restart_required ? '已保存，重启后生效' : '已保存');
        if (r.apply_error) { result.className = 'net-result danger'; result.textContent = '已保存，但应用失败：' + r.apply_error; }
      } catch (err) { result.className = 'net-result danger'; result.textContent = errorText(err); }
      finally { save.disabled = false; }
    } }, '保存');
    const test = (route) => async (e) => {
      const btn = e.currentTarget; btn.disabled = true;
      result.className = 'net-result muted'; result.textContent = '测试中…';
      try {
        const r = await post(`${base}/test?route=${route}`);
        result.className = 'net-result';
        clear(result, ...renderTest(r));
      } catch (err) { result.className = 'net-result danger'; result.textContent = errorText(err); }
      finally { btn.disabled = false; }
    };
    clear(box,
      eff,
      h('label.net-label', 'API 请求'), modeSel, url, authNote,
      h('label.net-label', '音频下载'), dlSel, dlUrl,
      h('div.row.net-actions', save,
        h('button.btn.sm', { type: 'button', onClick: test('api') }, '测试 API 连接'),
        h('button.btn.sm', { type: 'button', onClick: test('download') }, '测试下载路线')),
      result);
  }

  function renderTest(r) {
    const line = (label, x) => {
      if (!x) return null;
      const ok = x.status && x.status < 500 && !x.error;
      return h('div.' + (ok ? 'good' : 'danger'), `${label}：`,
        x.error ? `失败（${x.stuck_at ? '卡在 ' + x.stuck_at + '，' : ''}${(x.ms / 1000).toFixed(1)}s）` : `HTTP ${x.status} · ${x.ms} ms`,
        x.remote ? h('span.muted', ` · 连到 ${x.remote}`) : null);
    };
    const e = r.egress || {};
    return [
      h('div.muted', `路线：${r.route}`),
      line(r.target ? new URL(r.target.url).host : '目标', r.target),
      line('出口查询', e),
      e.country ? h('div', `出口：${e.country}${e.region ? ' · ' + e.region : ''}${e.org ? ' · ' + e.org : ''}${e.ip ? ' · ' + e.ip : ''}`) : null,
    ];
  }

  function globalProxyBlock() {
    const box = h('div.net-body', h('div.muted', '加载中…'));
    const det = h('details.tile.card.net-global', { onToggle: () => { if (det.open && !det.dataset.loaded) { det.dataset.loaded = '1'; loadGlobal(box); } } },
      h('summary', h('span.acc-name', '全局网络代理'), h('span.muted.net-sum', '各平台默认跟随这里；平台卡片的「网络」里可单独改为直连或自定义')), box);
    return det;
  }

  async function loadGlobal(box) {
    let g;
    try { g = await get('/admin/proxy'); } catch (err) { clear(box, h('div.danger', errorText(err))); return; }
    const locked = new Set(g.env_locked || []);
    const api = h('input.field.sm.mono', { value: g.api?.url || '', placeholder: '留空 = 不使用（直连）', disabled: locked.has('ApiProxyHost'), spellcheck: false });
    const dl = h('input.field.sm.mono', { value: g.download?.url || '', placeholder: '留空 = 直连下载', disabled: locked.has('DownloadProxy'), spellcheck: false });
    const result = h('div.net-result', { role: 'status' });
    const save = h('button.btn.sm.primary', { type: 'button', onClick: async () => {
      save.disabled = true;
      try {
        const r = await put('/admin/proxy', { api_url: api.value.trim(), download_url: dl.value.trim() });
        result.className = 'net-result good';
        result.textContent = '已保存' + (r.applied?.length ? `，已立即应用到：${r.applied.join('、')}` : '') + '；其余平台重启后生效。下载代理立即生效。';
      } catch (err) { result.className = 'net-result danger'; result.textContent = errorText(err); }
      finally { save.disabled = false; }
    } }, '保存');
    clear(box,
      h('label.net-label', 'API 代理（ApiProxy*）'), api,
      h('div.net-note', (g.api?.auth_set ? '已保存账号密码（不显示，地址不变时保留）。' : '') + '支持 http:// 和 socks5://。国内平台建议在各自卡片里设为直连。'),
      h('label.net-label', '下载代理（DownloadProxy）'), dl,
      h('div.net-note', (g.download?.auth_set ? '已保存账号密码（不显示）。' : '') + '只用于未单独设置下载路线的平台；国内 CDN 走海外代理会很慢。'),
      locked.size ? h('div.warn', '被环境变量锁定：' + [...locked].join('、')) : null,
      h('div.row.net-actions', save), result);
  }

  function qrLogin(card, acc) {
    const base = `/admin/accounts/${encodeURIComponent(acc.platform)}/qr`;
    const name = acc.display_name || acc.platform;
    let session = null; // { id, final }
    let closed = false;
    let timer = 0;
    let closeModal;
    const img = h('img.qr-img', { alt: `${name} 登录二维码`, width: 256, height: 256 });
    const box = h('button.qr-box', { type: 'button', 'aria-label': '刷新二维码', disabled: true, onClick: () => start() }, img);
    const state = h('div.qr-state', { role: 'status', 'aria-live': 'polite' }, '正在生成二维码…');
    const detail = h('div.muted.qr-detail');
    const refresh = h('button.btn', { type: 'button', hidden: true, onClick: () => start() }, '刷新二维码');
    const scanApp = { qqmusic: '手机 QQ' }[acc.platform] || `${name} App`;
    const hint = h('p.muted.qr-hint', `用 ${scanApp} 扫一扫。二维码只在这台 NAS 生成，登录凭据由插件保存在本地。`);

    const STATE_TEXT = {
      waiting: '等待扫码',
      scanned: '已扫码，请在手机上确认',
      confirmed: '已确认，正在登录…',
      success: '✓ 登录成功',
      expired: '已过期，点击刷新',
      canceled: '已取消，点击刷新',
      failed: '登录失败',
    };
    const FINAL = new Set(['success', 'expired', 'canceled', 'failed']);

    function show(st, message) {
      state.textContent = STATE_TEXT[st] || st;
      state.className = 'qr-state' + (st === 'success' ? ' good' : st === 'failed' ? ' danger' : st === 'scanned' || st === 'confirmed' ? ' acc-text' : '');
      // Platform detail only where it adds something: errors, and odd
      // upstream codes reported while still waiting (e.g. 需要行为验证码验证).
      const odd = message && /状态码|验证|风控|失败|错误/.test(message);
      detail.textContent = message && (st === 'failed' || ((st === 'waiting' || st === 'scanned') && odd)) ? clip(message, 240) : '';
      const stale = st === 'expired' || st === 'canceled' || st === 'failed';
      box.classList.toggle('stale', stale);
      box.disabled = !stale;
      refresh.hidden = !stale;
    }

    async function start() {
      clearTimeout(timer);
      if (session && !session.final) await cancelQuiet();
      session = null;
      box.disabled = true;
      refresh.hidden = true;
      box.classList.add('stale');
      state.className = 'qr-state';
      state.textContent = '正在生成二维码…';
      detail.textContent = '';
      try {
        const r = await post(base);
        if (closed) { await del(`${base}/${encodeURIComponent(r.session_id)}`).catch(() => {}); return; }
        session = { id: r.session_id, final: false };
        img.src = r.image;
        box.classList.remove('stale');
        show(r.state || 'waiting', r.message);
        timer = setTimeout(poll, 1500);
      } catch (err) {
        if (closed) return;
        img.removeAttribute('src');
        show('failed', errorText(err));
      }
    }

    async function poll() {
      if (closed || !session) return;
      const cur = session;
      try {
        const r = await get(`${base}/${encodeURIComponent(cur.id)}`);
        if (closed || session !== cur) return;
        show(r.state, r.message);
        if (FINAL.has(r.state)) {
          cur.final = true;
          if (r.state === 'success') {
            if (r.account) fill(card, r.account);
            toast(`${name} 扫码登录成功`);
            setTimeout(() => closeModal?.(), 1200);
          }
          return;
        }
      } catch (err) {
        if (closed || session !== cur) return;
        if (err instanceof ApiError && err.status === 404) {
          cur.final = true;
          show('expired');
          return;
        }
        // Transient network error: keep polling.
      }
      timer = setTimeout(poll, 1500);
    }

    async function cancelQuiet() {
      const cur = session;
      if (!cur || cur.final) return;
      cur.final = true;
      await del(`${base}/${encodeURIComponent(cur.id)}`).catch(() => {});
    }

    modal(`扫码登录 · ${name}`, (close) => {
      closeModal = close;
      return [
        h('div.qr-wrap', box, state, detail, hint),
        h('div.foot', refresh, h('button.btn.primary', { type: 'button', onClick: () => close() }, '关闭')),
      ];
    }).then(() => {
      closed = true;
      clearTimeout(timer);
      cancelQuiet();
    });
    start();
  }

  function importCookie(card, acc) {
    const name = acc.display_name || acc.platform;
    const base = `/admin/accounts/${encodeURIComponent(acc.platform)}/cookie`;
    const guide = acc.cookie_guide;
    let seq = 0;
    let lastOK = false;
    const input = h('textarea.field.cookie-input', {
      'aria-label': `${name} Cookie`, autofocus: true, spellcheck: false, autocomplete: 'off',
      placeholder: '粘贴以下任意一种：\n· Cookie: a=1; b=2\n· 开发者工具 → 复制为 cURL\n· Cookie-Editor / EditThisCookie 导出的 JSON\n· cookies.txt（Netscape 格式）',
      onInput: () => { result.replaceChildren(h('span.muted', '识别中…')); analyze(); },
    });
    const result = h('div.cookie-result', { role: 'status', 'aria-live': 'polite' });
    const ok = h('button.btn.primary', { type: 'submit', disabled: true }, '导入');
    const FORMAT = { header: 'Cookie 请求头', curl: 'cURL', json: 'JSON 导出', netscape: 'cookies.txt', raw: '纯文本' };

    const analyze = debounce(async () => {
      const text = input.value.trim();
      const my = ++seq;
      if (!text) { result.replaceChildren(); ok.disabled = true; return; }
      try {
        const a = await post(`${base}/parse`, { cookie: text });
        if (my !== seq) return;
        lastOK = !!a.ok;
        ok.disabled = !a.ok;
        result.replaceChildren(...renderAnalysis(a));
      } catch (err) {
        if (my !== seq) return;
        ok.disabled = true;
        result.replaceChildren(h('span.danger', errorText(err)));
      }
    }, 350);

    function renderAnalysis(a) {
      const rows = [h('div.muted', `识别为 ${FORMAT[a.format] || a.format}`)];
      if (a.recognized?.length) rows.push(h('div', h('span.good', '✓ 已识别 '), a.recognized.map((n) => h('span.tag.mono', n))));
      if (a.missing?.length) rows.push(h('div', h('span.danger', '✗ 缺少 '), a.missing.map((n) => h('span.tag.mono', n))));
      if (a.ignored_other_domains) rows.push(h('div.muted', `已忽略其他网站的 ${a.ignored_other_domains} 个 Cookie` + (a.ignored_domains?.length ? `（${a.ignored_domains.join('、')}）` : '')));
      for (const w of a.warnings || []) rows.push(h('div.warn', '⚠ ' + w));
      if (a.others?.length) rows.push(h('div.muted', a.value_only ? `另有 ${a.others.length} 个其他 Cookie，不需要，不会保存` : `另有 ${a.others.length} 个其他 Cookie 一并导入`));
      return rows;
    }

    modal(`${IMPORT_LABEL[acc.platform] || '导入 Cookie'} · ${name}`, (close) => h('form.stack', {
      onSubmit: async (e) => {
        e.preventDefault();
        const text = input.value.trim();
        if (!text || !lastOK) return;
        ok.disabled = true;
        try {
          const r = await post(base, { cookie: text });
          toast(clip(r.message || (r.updated ? 'Cookie 已更新' : '未更新'), 120));
          if (r.account) fill(card, r.account);
          close(true);
        } catch (err) {
          if (err?.body?.analysis) result.replaceChildren(...renderAnalysis(err.body.analysis));
          toast(`导入失败：${errorText(err)}`, 'err');
          ok.disabled = false;
        }
      },
    },
    guide ? h('div.cookie-guide',
      h('div', '需要：', guide.needed.map((n) => h('span.tag.mono', n))),
      h('ol', guide.steps.map((st) => h('li', st))),
      h('a', { href: guide.login_url, target: '_blank', rel: 'noopener noreferrer' }, `打开 ${name} 网页版登录 ↗`)) : null,
    input,
    result,
    h('div.muted', { style: { fontSize: '13px', lineHeight: 1.5 } }, '只发送到这台 NAS，由插件保存到配置文件；页面和审计日志只显示 Cookie 名称，不显示值。'),
    h('div.foot',
      h('button.btn', { type: 'button', onClick: () => close(null) }, '取消'),
      ok)));
  }
}

// ---------- settings ----------

const SETTING_LABEL = {
  WebAuthMode: ['访问密码', '「所有页面」：打开页面就要登录；「仅管理页面」：搜索、播放、下载免登录，只有管理页面需要密码（只建议在局域网使用）'],
  DefaultPlatform: ['默认平台', '链接和关键词解析时优先使用'],
  SearchFallbackPlatform: ['回退平台', '默认平台搜不到时再试'],
  OnlinePlayQuality: ['在线播放音质', '在线播放未下载的歌曲时请求的音质'],
  WebDefaultQuality: ['默认下载音质', 'API 下载未指定音质时使用'],
  LibraryWriteLRC: ['写入 .lrc 歌词', '下载时在音频旁写同名歌词文件'],
  LibraryLRCTranslation: ['歌词包含翻译', '.lrc 中附带翻译行'],
  LibraryConcurrency: ['同时下载数', '音乐库下载并发数'],
};

const OPTION_LABEL = {
  WebAuthMode: { all: '所有页面都要密码', admin: '仅管理页面要密码' },
};

async function settings(body) {
  clear(body, head('设置', '只开放一组安全设置。管理员密码在页面底部修改；收听密码、API 密钥、监听地址、库路径在配置文件或环境变量里修改。'), h('div.empty', '加载中…'));
  let data = await get('/admin/settings');
  render();

  function render() {
    const draft = { ...data.values };
    const order = Object.keys(SETTING_LABEL);
    const keys = Object.keys(data.values).sort((a, b) => (order.indexOf(a) + 1 || 99) - (order.indexOf(b) + 1 || 99));
    const rows = keys.map((key) => settingRow(key, data.values[key], data.meta?.[key] || {}, (v) => { draft[key] = v; }));
    const save = h('button.btn.primary', { type: 'submit' }, '保存');
    const form = h('form.stack', {
      onSubmit: async (e) => {
        e.preventDefault();
        const changed = {};
        for (const [k, v] of Object.entries(draft)) if (v !== data.values[k]) changed[k] = v;
        if (!Object.keys(changed).length) { toast('没有改动'); return; }
        save.disabled = true;
        try {
          data = await patch('/admin/settings', { values: changed });
          const restart = Object.keys(changed).some((k) => data.meta?.[k]?.restart_required);
          toast(restart ? '已保存，部分设置需重启后完全生效' : '已保存');
          render();
        } catch (err) {
          toast(`保存失败：${errorText(err)}`, 'err');
          save.disabled = false;
        }
      },
    }, rows, h('div.row', { style: { justifyContent: 'flex-end' } }, save));
    const ro = data.readonly || {};
    clear(body,
      head('设置', '只开放一组安全设置。管理员密码在页面底部修改；收听密码、API 密钥、监听地址、库路径在配置文件或环境变量里修改。'),
      form,
      h('h2.sub', { style: { marginTop: '24px' } }, '只读信息'),
      h('div.tile.card', h('div.kv',
        kvPair('Web 监听地址', ro.web_listen_addr),
        kvPair('音乐库目录', ro.library_dir),
        kvPair('Telegram', ro.telegram_enabled ? '已启用' : '未启用（纯 Web 模式）'),
        h('div.muted', '管理员密码'),
        h('div.row', { style: { gap: '10px' } }, h('span.mono', ro.admin_password_set ? '已设置' : '未设置'),
          ro.admin_password_set ? h('button.btn', { type: 'button', style: { minHeight: '32px', padding: '4px 12px', fontSize: '14px' }, onClick: changePassword }, '修改') : null),
        kvPair('收听密码', ro.listener_password_set ? '已设置' : '未设置'),
        kvPair('API 密钥', ro.listener_api_key?.configured ? `${ro.listener_api_key.masked}（${ro.listener_api_key.length} 字符）` : '未设置'))));
  }
}

async function changePassword() {
  await modal('修改管理员密码', (close) => {
    const field = (id, label, auto) => [h('label.label', { for: id }, label),
      h('input.field', { id, type: 'password', autocomplete: auto, required: true })];
    const msg = h('div.danger', { role: 'alert', style: { minHeight: '20px', fontSize: '14px' } });
    const ok = h('button.btn.primary', { type: 'submit' }, '保存');
    const form = h('form.stack', {
      onSubmit: async (e) => {
        e.preventDefault();
        const cur = form.querySelector('#pw-cur').value;
        const nw = form.querySelector('#pw-new').value;
        if (nw !== form.querySelector('#pw-new2').value) { msg.textContent = '两次输入的新密码不一致'; return; }
        msg.textContent = '';
        ok.disabled = true;
        try {
          const res = await post('/admin/password', { current: cur, new: nw });
          toast(res.revoked_sessions ? `密码已修改，其他 ${res.revoked_sessions} 个管理员登录已退出` : '密码已修改');
          close(true);
        } catch (err) {
          msg.textContent = errorText(err);
          ok.disabled = false;
        }
      },
    },
      field('pw-cur', '当前密码', 'current-password'),
      field('pw-new', '新密码', 'new-password'),
      field('pw-new2', '再输入一次新密码', 'new-password'),
      h('div.muted', { style: { fontSize: '13px', lineHeight: 1.5 } }, '至少 8 个字符，最多 72 字节（约 24 个汉字）。修改后其他设备上的管理员登录会退出，收听密码不受影响。'),
      msg,
      h('div.foot',
        h('button.btn', { type: 'button', onClick: () => close(null) }, '取消'),
        ok));
    form.querySelector('#pw-cur').setAttribute('autofocus', '');
    return form;
  });
}

function settingRow(key, value, meta, onChange) {
  const [label, hint] = SETTING_LABEL[key] || [key, ''];
  const locked = !!meta.env_locked;
  const id = 'set-' + key;
  let control;
  const type = meta.type || (typeof value === 'boolean' ? 'bool' : typeof value === 'number' ? 'int' : 'string');
  if (type === 'bool') {
    let cur = !!value;
    const btn = h('button.chip', { type: 'button', id, disabled: locked, 'aria-pressed': String(cur), onClick: () => { cur = !cur; btn.setAttribute('aria-pressed', String(cur)); btn.textContent = cur ? '开' : '关'; onChange(cur); } }, cur ? '开' : '关');
    control = btn;
  } else if (type === 'enum' && Array.isArray(meta.options)) {
    control = h('select.field', { id, disabled: locked, onChange: (e) => onChange(e.target.value) },
      meta.options.map((o) => h('option', { value: o, selected: o === value }, optionLabel(key, o))));
  } else if (type === 'int') {
    control = h('input.field', { id, type: 'number', value: String(value ?? ''), min: meta.min, max: meta.max, step: 1, disabled: locked, style: { width: '120px' }, onInput: (e) => onChange(Number(e.target.value)) });
  } else {
    control = h('input.field', { id, value: String(value ?? ''), disabled: locked, onInput: (e) => onChange(e.target.value) });
  }
  return h('div.setting.tile',
    h('div', h('label.label', { for: id }, label), h('div.hint', [hint, meta.restart_required ? '需重启生效' : '', locked ? '被环境变量锁定' : ''].filter(Boolean).join(' · '))),
    h('div.control', locked ? h('span.tag', { title: '环境变量 MUSICBOT_' + key.toUpperCase() }, icon('lock', 12), '由环境变量设置') : null, control));
}

function optionLabel(key, o) {
  if (OPTION_LABEL[key]?.[o]) return OPTION_LABEL[key][o];
  if (QUALITY_LABEL[o]) return QUALITY_LABEL[o];
  if (platformInfo(o)) return platformName(o);
  return o;
}

// ---------- AI radio ----------

const AI_PRESETS = [
  ['DeepSeek', 'openai', 'https://api.deepseek.com/v1', 'deepseek-chat'],
  ['通义千问', 'openai', 'https://dashscope.aliyuncs.com/compatible-mode/v1', 'qwen-plus'],
  ['OpenRouter', 'openai', 'https://openrouter.ai/api/v1', ''],
  ['Ollama（本地）', 'openai', 'http://NAS地址:11434/v1', ''],
  ['Claude', 'anthropic', '', ''],
];

async function aiSettings(body) {
  const lead = '根据当前歌曲、歌单或播放记录，让 AI 推荐风格相近的歌。推荐的每首歌都会先在各平台搜索，能找到、能播放的才放进队列。';
  clear(body, head('AI 电台', lead), h('div.empty', '加载中…'));
  let data = await get('/admin/ai');
  render();

  function render() {
    const locked = data.env_locked || {};
    const lockNote = (k) => locked[k] ? h('span.tag', { title: '环境变量 MUSICBOT_' + k.toUpperCase() }, icon('lock', 12), '由环境变量设置') : null;
    const provider = h('select.field', { id: 'ai-provider', disabled: locked.AIProvider },
      [['off', '关闭'], ['openai', 'OpenAI 兼容接口（DeepSeek、通义千问、OpenRouter、Ollama 等）'], ['anthropic', 'Anthropic Claude']]
        .map(([v, l]) => h('option', { value: v, selected: v === data.provider }, l)));
    const baseURL = h('input.field', { id: 'ai-base', value: data.base_url || '', disabled: locked.AIBaseURL, spellcheck: false, autocomplete: 'off' });
    const model = h('input.field', { id: 'ai-model', value: data.model || '', disabled: locked.AIModel, spellcheck: false, autocomplete: 'off' });
    const key = h('input.field', { id: 'ai-key', type: 'password', disabled: locked.AIAPIKey, autocomplete: 'new-password',
      placeholder: data.api_key?.configured ? `已保存 ${data.api_key.masked}（${data.api_key.length} 字符），留空不修改` : '粘贴 API Key' });
    const proxy = h('input.field', { id: 'ai-proxy', value: data.proxy || '', disabled: locked.AIProxy, spellcheck: false, autocomplete: 'off',
      placeholder: '留空：跟随全局 API 代理；direct：直连' });
    const hints = () => {
      const anth = provider.value === 'anthropic';
      baseURL.placeholder = anth ? '留空：Anthropic 官方地址' : `留空：${data.defaults?.openai_base_url || 'https://api.openai.com/v1'}`;
      model.placeholder = anth ? `留空：${data.defaults?.anthropic_model || ''}` : '必填，例如 deepseek-chat';
    };
    provider.addEventListener('change', hints);
    hints();
    const presets = h('div.row', { style: { gap: '8px' } }, h('span.muted', { style: { fontSize: '13px' } }, '常用：'),
      AI_PRESETS.map(([label, p, b, m]) => h('button.chip', { type: 'button', onClick: () => {
        provider.value = p; baseURL.value = b; model.value = m; hints(); (m ? key : model).focus();
      } }, label)));
    const result = h('div', { style: { fontSize: '14px', lineHeight: 1.6 } });
    const save = h('button.btn.primary', { type: 'submit' }, '保存');
    const test = h('button.btn', { type: 'button', onClick: runTest }, '测试连接');
    const clearKey = data.api_key?.configured && !locked.AIAPIKey ? h('button.btn.danger', { type: 'button', onClick: async () => {
      if (!await confirmDialog('清除 API Key', '清除后 AI 电台会停止工作，确定吗？', '清除')) return;
      await submit({ clear_api_key: true });
    } }, '清除 Key') : null;
    const field = (id, label, input, hint, k) => h('div.setting.tile',
      h('div', h('label.label', { for: id }, label), hint ? h('div.hint', hint) : null),
      h('div.control', { style: { flex: '1 1 320px' } }, lockNote(k), (input.style.width = '100%', input)));

    async function submit(extra = {}) {
      const payload = { ...extra };
      if (!locked.AIProvider) payload.provider = provider.value;
      if (!locked.AIBaseURL) payload.base_url = baseURL.value;
      if (!locked.AIModel) payload.model = model.value;
      if (!locked.AIProxy) payload.proxy = proxy.value;
      if (!locked.AIAPIKey && key.value.trim() && !extra.clear_api_key) payload.api_key = key.value.trim();
      save.disabled = true;
      try {
        data = await put('/admin/ai', payload);
        toast('已保存');
        await initRadio();
        render();
      } catch (err) {
        toast(`保存失败：${errorText(err)}`, 'err');
        save.disabled = false;
      }
    }

    async function runTest() {
      test.disabled = true;
      clear(result, h('span.muted', '正在请求 AI…（以已保存的设置为准）'));
      try {
        const r = await post('/admin/ai/test');
        clear(result, h('div', `连接成功，用时 ${(r.elapsed_ms / 1000).toFixed(1)} 秒，AI 推荐了：`),
          h('ul', { style: { margin: '4px 0 0', paddingLeft: '20px' } }, (r.songs || []).map((x) => h('li', `${x.title} — ${x.artist}`))));
      } catch (err) {
        clear(result, h('span.danger', `失败：${errorText(err)}`));
      } finally {
        test.disabled = false;
      }
    }

    clear(body,
      head('AI 电台', lead),
      h('form.stack', { onSubmit: (e) => { e.preventDefault(); submit(); } },
        presets,
        field('ai-provider', '接口类型', provider, '', 'AIProvider'),
        field('ai-base', '接口地址', baseURL, 'OpenAI 兼容接口填到 /v1 为止', 'AIBaseURL'),
        field('ai-model', '模型', model, '', 'AIModel'),
        field('ai-key', 'API Key', key, '只保存在 NAS 的配置文件里，页面和操作日志不显示', 'AIAPIKey'),
        field('ai-proxy', '代理', proxy, '国外接口在 NAS 上可能需要代理', 'AIProxy'),
        h('div.row', { style: { justifyContent: 'flex-end' } }, clearKey, test, save),
        result),
      h('div.tile.card', h('div.muted', { style: { fontSize: '13px', lineHeight: 1.6 } },
        '开启后，种子歌曲、歌单里的部分歌名、最近喜欢/跳过的歌名和歌手会发送给你配置的 AI 服务，不发送账号、Cookie 或音频。',
        h('br'), '播放记录全家共用一份（MusicNest 没有多用户），在任意设备上点「喜欢 / 不喜欢」都会影响推荐。')));
  }
}

// ---------- API key ----------

async function apikey(body) {
  clear(body, head('API 密钥', '给小爱音箱、快捷指令等使用。只有 listener 权限：能搜索、播放、下载、管理歌单，不能访问管理页面。'), h('div.empty', '加载中…'));
  const data = await get('/admin/settings');
  const key = data.readonly?.listener_api_key;
  const origin = location.origin;
  clear(body,
    head('API 密钥', '给小爱音箱、快捷指令等使用。只有 listener 权限：能搜索、播放、下载、管理歌单，不能访问管理页面。'),
    h('div.tile.card',
      h('div.k', '当前密钥'),
      h('div.row', h('span.mono', { style: { border: '1px solid var(--line)', borderRadius: '14px', padding: '10px 14px' } },
        key?.configured ? key.masked : '未设置'), key?.configured ? h('span.muted', `${key.length} 字符`) : null),
      h('p.muted', { style: { margin: 0, lineHeight: 1.6 } },
        '密钥在配置文件的 ', h('span.mono', 'ListenerAPIKey'), ' 或环境变量 ', h('span.mono', 'MUSICBOT_LISTENERAPIKEY'), ' 中设置，修改后重启生效。出于安全考虑，页面不显示明文，也不能在这里重新生成。')),
    h('div.tile.card',
      h('div', { style: { fontSize: '18px', fontWeight: 700 } }, '用法示例'),
      example('请求头', `curl -H 'X-API-Key: <密钥>' '${origin}/api/search?q=晴天'`),
      example('一步播放（小爱 / 快捷指令）', `${origin}/api/quick?q=晴天&key=<密钥>`),
      example('一步下载', `${origin}/api/quick?q=晴天&action=download&key=<密钥>`),
      h('p.muted', { style: { margin: 0, fontSize: '13px', lineHeight: 1.5 } }, '?key= 会出现在访问日志里，只在局域网使用。')));
}

function example(label, code) {
  return h('div', h('div.k', label), h('div.mono', { style: { wordBreak: 'break-all', marginTop: '4px', userSelect: 'all' } }, code));
}

// ---------- audit ----------

const ACTION_LABEL = {
  'auth.login': '管理员登录',
  'auth.login_failed': '登录失败',
  'auth.logout': '退出登录',
  'auth.password_change': '修改管理员密码',
  'account.cookie_import': '导入 Cookie',
  'account.cookie_check': '检查 Cookie',
  'account.qr_start': '生成登录二维码',
  'account.qr_login': '扫码登录结果',
  'account.qr_cancel': '取消扫码登录',
  'settings.update': '修改设置',
  'ai.config_update': '修改 AI 电台设置',
  'library.delete': '删除音乐库曲目',
};

async function audit(body) {
  const list = h('div.tile.card', { style: { gap: 0 } });
  const more = h('div.row', { style: { justifyContent: 'center' } });
  clear(body, head('操作日志', '管理员登录、Cookie 导入与检查、设置修改、删除音乐库曲目。不含 Cookie 或密码明文。'), list, more);
  let before = null;
  let first = true;
  async function page() {
    const data = await get('/admin/audit', { limit: 50, before: before ?? undefined });
    if (first) { list.replaceChildren(); first = false; }
    for (const e of data.entries || []) {
      list.append(h('div.log',
        h('span.muted', fmtDate(e.created_at)),
        h('span', e.actor || '—'),
        h('span' + (e.success ? '' : '.danger'), [ACTION_LABEL[e.action] || e.action, e.target ? ` · ${e.target}` : '', e.detail && (e.action === 'settings.update' || e.action === 'account.qr_login') ? ` · ${e.detail}` : ''].join('')),
        h('span.muted.mono', { style: { fontSize: '12px' } }, e.ip || '')));
    }
    if (!list.children.length) list.append(h('div.empty', '还没有记录'));
    before = data.next_before;
    clear(more, before != null ? h('button.btn', { type: 'button', onClick: () => page().catch((err) => toast(errorText(err), 'err')) }, '加载更早') : null);
  }
  list.append(h('div.empty', '加载中…'));
  await page();
}

// ---------- helpers ----------

function head(title, lead) {
  return h('div.page-head', h('div', h('h1.title', title), h('p.lead', lead)));
}
function fmtAgo(iso) {
  const t = new Date(iso);
  const sec = Math.max(0, Math.round((Date.now() - t.getTime()) / 1000));
  if (sec < 60) return '刚刚';
  if (sec < 3600) return `${Math.floor(sec / 60)} 分钟前`;
  return t.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
}
function kv(k, v) { return h('div', h('div.k', k), h('div.v', { title: String(v) }, clip(v))); }
// Upstream errors can embed whole HTML pages; keep cards readable.
function clip(s, n = 160) { s = String(s ?? ''); return s.length > n ? s.slice(0, n) + '…' : s; }
function kvPair(k, v) { return [h('div.muted', k), h('div.mono', v == null || v === '' ? '—' : String(v))]; }
