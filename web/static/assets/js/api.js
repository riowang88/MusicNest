// API client for docs/api.md. The CSRF token lives in memory only.

let csrfToken = '';
let onUnauthorized = () => {};

export function setCsrf(token) { csrfToken = token || ''; }
export function setUnauthorizedHandler(fn) { onUnauthorized = fn; }

export class ApiError extends Error {
  constructor(status, code, message, body) {
    super(message || code || `HTTP ${status}`);
    this.status = status;
    this.code = code || '';
    this.body = body || null;
  }
  /** True when the endpoint itself is missing (3b not deployed yet). */
  get notAvailable() {
    return this.status === 404 && this.code === 'not_found' && /no such endpoint/i.test(this.message);
  }
}

const MUTATING = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

export async function api(path, { method = 'GET', body, query, signal, raw = false, quiet401 = false } = {}) {
  let url = '/api' + path;
  if (query) {
    const qs = new URLSearchParams();
    for (const [k, v] of Object.entries(query)) if (v !== undefined && v !== null && v !== '') qs.set(k, v);
    const s = qs.toString();
    if (s) url += (url.includes('?') ? '&' : '?') + s;
  }
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (MUTATING.has(method) && csrfToken) headers['X-CSRF-Token'] = csrfToken;

  let res;
  try {
    res = await fetch(url, {
      method, headers, signal, credentials: 'same-origin',
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch (e) {
    if (e.name === 'AbortError') throw e;
    throw new ApiError(0, 'network', '无法连接到服务器');
  }
  if (raw && res.ok) return res;
  if (res.status === 204) return null;

  const ctype = res.headers.get('content-type') || '';
  let data = null;
  if (ctype.includes('application/json')) {
    try { data = await res.json(); } catch { data = null; }
  } else if (res.ok) {
    return await res.text();
  }
  if (!res.ok) {
    const code = data?.error?.code || '';
    const message = data?.error?.message || res.statusText;
    const err = new ApiError(res.status, code, message, data);
    if (res.status === 401 && !quiet401 && path !== '/auth/login') onUnauthorized(err);
    throw err;
  }
  return data;
}

export const get = (p, query, opts) => api(p, { ...opts, query });
export const post = (p, body, opts) => api(p, { ...opts, method: 'POST', body: body ?? {} });
export const patch = (p, body, opts) => api(p, { ...opts, method: 'PATCH', body });
export const put = (p, body, opts) => api(p, { ...opts, method: 'PUT', body });
export const del = (p, query, opts) => api(p, { ...opts, method: 'DELETE', query });

/** Human-readable message for an error, in Chinese where we know the code. */
export function errorText(err) {
  if (!(err instanceof ApiError)) return String(err?.message || err);
  if (err.notAvailable) return '服务器不支持该接口（请升级 MusicNest）';
  const map = {
    network: '无法连接到服务器',
    unauthorized: '请先登录',
    invalid_credentials: '密码错误',
    weak_password: '新密码不符合要求',
    forbidden: '没有权限（需要管理员）',
    csrf_failed: '会话校验失败，请刷新页面后重试',
    rate_limited: '登录失败次数过多，请稍后再试',
    login_disabled: '服务器未配置该登录方式',
    drm_download_required: '该平台受 DRM 保护，需先下载到音乐库再播放',
    download_required: '该曲目需要先下载到音乐库再播放',
    platform_auth_required: '平台需要登录（管理 › 平台账号）',
    platform_rate_limited: '平台限流，请稍后再试',
    quality_unavailable: '该音质不可用，请换一个音质',
    unavailable: '曲目不可用（可能是付费或下架）',
    not_supported: '平台不支持该操作',
    setting_env_locked: '该设置被环境变量锁定',
    upstream_error: '平台接口出错',
    library_disabled: '音乐库未启用（检查 LibraryDir 配置）',
    job_active: '任务仍在进行中',
    download_failed: '下载失败',
    canceled: '已取消',
    not_found: '没有找到',
  };
  if ((err.code === 'weak_password' || err.code === 'setting_env_locked') && /[\u4e00-\u9fff]/.test(err.message || '')) return err.message;
  const base = map[err.code];
  if (base && (err.code === 'upstream_error' || err.code === 'download_failed')) return `${base}：${err.message}`;
  return base || err.message || `HTTP ${err.status}`;
}

export function trackPath(platform, id) {
  return `${encodeURIComponent(platform)}/${String(id).split('/').map(encodeURIComponent).join('/')}`;
}
