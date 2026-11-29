package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func viewFor(t *testing.T, h *harness, plat platform.Platform, st *accountStatusDTO, creds ...maskedSecret) accountView {
	t.Helper()
	out := accountDTO{Status: st, Credentials: append([]maskedSecret{}, creds...)}
	return h.srv.buildAccountView(context.Background(), plat, &out)
}

type renewingPlatform struct {
	*fakePlatform
	enabled bool
}

func (r *renewingPlatform) GetAutoRenewStatus(context.Context) (platform.AutoRenewStatus, error) {
	return platform.AutoRenewStatus{Enabled: r.enabled}, nil
}
func (r *renewingPlatform) SetAutoRenew(context.Context, bool, time.Duration) (platform.AutoRenewStatus, error) {
	return platform.AutoRenewStatus{}, nil
}

func TestAccountViewFromRealSummaries(t *testing.T) {
	h := newHarness(t)
	plain := &fakePlatform{name: "x"}

	// bilibili, logged in, VIP line.
	v := viewFor(t, h, &renewingPlatform{fakePlatform: plain, enabled: true}, &accountStatusDTO{LoggedIn: true, Nickname: "rio", UserID: "12345678",
		Summary: "- 状态: 已登录\n- 昵称: rio\n- UID: 12****78\n- 会员: 年度大会员\n- refresh_token: [redacted]"})
	if v.State != "logged_in" || v.Label != "已登录" || v.Account != "rio · 12****78" || v.Tier != "年度大会员" || v.Health != "凭据有效 · 已开启自动续期" {
		t.Fatalf("bilibili view = %+v", v)
	}
	if len(v.Details) != 5 || v.Details[3].Key != "会员" {
		t.Fatalf("details = %+v", v.Details)
	}

	// kugou concept summary: header line, nested bullets, VIP type + expiry.
	v = viewFor(t, h, plain, &accountStatusDTO{LoggedIn: true, Nickname: "酷狗用户", UserID: "2824000099",
		Summary: "酷狗概念版状态\n- 会话: 可用\n- 昵称: 酷狗用户\n- VIP类型: 1\n- VIP到期: 2027-01-01 00:00:00\n- 设备:\n  • DFID: 1b**Rn\n  • MID: 28**99"})
	if v.Tier != "VIP类型 1" || v.Expiry != "VIP到期 2027-01-01 00:00:00" || !strings.HasPrefix(v.Account, "酷狗用户 · 28") {
		t.Fatalf("kugou view = %+v", v)
	}
	if v.Details[0].Key != "" || v.Details[0].Value != "酷狗概念版状态" {
		t.Fatalf("header line lost: %+v", v.Details[0])
	}

	// netease logged in without nickname: masked UID only, cookie names stay in details.
	v = viewFor(t, h, plain, &accountStatusDTO{LoggedIn: true, Summary: "- 状态: 已配置 MUSIC_U\n- Cookie 字段: Hm_lpvt_1, MUSIC_U, __csrf"})
	if v.State != "logged_in" || v.Account != "" || strings.Contains(v.Health+v.Tier, "Hm_lpvt") {
		t.Fatalf("netease view = %+v", v)
	}

	// soda with partner-platform cookies: expired with douyin's reason.
	v = viewFor(t, h, plain, &accountStatusDTO{Summary: "- 状态: 已配置 Cookie，但当前不可用\n- 关键字段: sessionid\n- 抖音返回: 用户未登录 (status_code=8)（Cookie 需来自 music.douyin.com）"},
		maskedSecret{Key: "cookie", Configured: true})
	if v.State != "expired" || v.Label != "已过期" || !strings.Contains(v.Health, "用户未登录") {
		t.Fatalf("soda view = %+v", v)
	}

	// Plain logged out.
	v = viewFor(t, h, plain, &accountStatusDTO{Summary: "- 状态: 未登录"})
	if v.State != "logged_out" || v.Health != "未配置凭据" {
		t.Fatalf("logged out view = %+v", v)
	}
	// Structured expiry in the past wins over LoggedIn.
	past := h.now.Add(-time.Hour)
	v = viewFor(t, h, plain, &accountStatusDTO{LoggedIn: true, ExpiresAt: &past})
	if v.State != "expired" {
		t.Fatalf("expired-by-time view = %+v", v)
	}
	// Errors and unsupported.
	msg := "boom"
	out := accountDTO{StatusError: &msg}
	if v := h.srv.buildAccountView(context.Background(), plain, &out); v.State != "error" || v.Label != "异常" {
		t.Fatalf("error view = %+v", v)
	}
	if v := viewFor(t, h, plain, nil); v.State != "unsupported" {
		t.Fatalf("unsupported view = %+v", v)
	}
}

type multiLinePlatform struct {
	*fakePlatform
}

func (m *multiLinePlatform) AccountStatus(context.Context) (platform.AccountStatus, error) {
	return platform.AccountStatus{LoggedIn: true, Nickname: "rio", UserID: "12345678",
		Summary: "- 状态: 已登录\n- 昵称: rio\n- 会员: 年度大会员\n- Cookie 字段: MUSIC_U=" + storedCookie + ", __csrf"}, nil
}

// Through buildAccount: redaction must keep the line structure the view parses.
func TestAccountViewSurvivesRedaction(t *testing.T) {
	h := newHarness(t)
	plat := &multiLinePlatform{fakePlatform: &fakePlatform{name: "multi"}}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(plat)
	out := h.srv.buildAccount(context.Background(), "multi")
	if out.View.Tier != "年度大会员" || len(out.View.Details) != 4 || !strings.Contains(out.Status.Summary, "\n") {
		t.Fatalf("view = %+v summary = %q", out.View, out.Status.Summary)
	}
	for _, d := range out.View.Details {
		if strings.Contains(d.Value, "SECRETCOOKIEVALUE") {
			t.Fatalf("detail leaks secret: %+v", d)
		}
	}
}

func TestAccountViewUnverified(t *testing.T) {
	h := newHarness(t)
	v := viewFor(t, h, &fakePlatform{name: "soda"}, &accountStatusDTO{Summary: "- 状态: Cookie 已导入，但抖音接口未返回账号信息，当前无法验证登录（可能需要请求签名或被风控）\n- 探测: profile/self: HTTP 200 空响应\n- 关键字段: sessionid"},
		maskedSecret{Key: "cookie", Configured: true})
	if v.State != "unverified" || v.Label != "无法验证" || !strings.Contains(v.Health, "签名") {
		t.Fatalf("view = %+v", v)
	}
}

func TestAccountViewSurfacesFailedProbe(t *testing.T) {
	h := newHarness(t)
	v := viewFor(t, h, &fakePlatform{name: "ytm"}, &accountStatusDTO{Summary: "- 状态: 已配置 Cookie\n- 验证: InnerTube 搜索失败（context deadline exceeded（卡在 TCP 连接（远端 [2001::1]:443），5s））"},
		maskedSecret{Key: "cookie", Configured: true})
	if v.State != "logged_out" || !strings.Contains(v.Health, "卡在 TCP 连接") {
		t.Fatalf("view = %+v", v)
	}
}
