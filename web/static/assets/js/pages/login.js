import { h, clear } from '../ui.js';
import { post, errorText, ApiError } from '../api.js';

export function loginPage(root, { anonymous = false } = {}, onSuccess) {
  const pw = h('input.field', { id: 'pw', type: 'password', autocomplete: 'current-password', required: true, autofocus: true, placeholder: '管理员或收听密码' });
  const msg = h('div.danger', { role: 'alert', style: { minHeight: '22px', fontSize: '14px' } });
  const btn = h('button.btn.primary', { type: 'submit', style: { minHeight: '52px', fontSize: '17px' } }, '登录');
  const form = h('form.login.tile', {
    onSubmit: async (e) => {
      e.preventDefault();
      msg.textContent = '';
      btn.disabled = true;
      btn.textContent = '登录中…';
      try {
        const me = await post('/auth/login', { password: pw.value });
        pw.value = '';
        await onSuccess(me);
      } catch (err) {
        let text = errorText(err);
        if (err instanceof ApiError && err.status === 429) {
          const retry = Number(err.body?.retry_after_seconds ?? err.body?.retry_after);
          text = retry > 0
            ? `登录失败次数过多，请 ${Math.ceil(retry / 60)} 分钟后再试`
            : '登录失败次数过多，请稍后再试';
        }
        msg.textContent = text;
        pw.select();
      } finally {
        btn.disabled = false;
        btn.textContent = '登录';
      }
    },
  },
    h('h1', h('img', { src: `/assets/${window.MN_VERSION}/icon.svg`, alt: '' }), 'MusicNest'),
    h('p.muted', { style: { margin: 0, lineHeight: 1.5 } }, anonymous
      ? '搜索、播放、下载不需要登录。输入管理员密码进入「管理」。'
      : 'NAS 自托管音乐库。输入管理员密码可管理平台账号；收听密码只能搜索、播放、下载。'),
    h('label', { for: 'pw', class: 'sr' }, '密码'),
    pw, msg, btn,
    anonymous ? h('a.accent', { href: '/', style: { textAlign: 'center', fontSize: '15px' } }, '‹ 不登录，返回搜索') : null);
  clear(root, form);
  pw.focus();
}
