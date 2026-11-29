package web

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// accountView is the compact card the admin page renders: one pill, one
// account line, tier/expiry and credential health. Everything else (raw
// summary, cookie names, masked credentials) goes into a collapsed 详情.
type accountView struct {
	State   string       `json:"state"` // logged_in | logged_out | expired | unverified | timeout | loading | error | unsupported
	Label   string       `json:"label"`
	Account string       `json:"account,omitempty"`
	Tier    string       `json:"tier,omitempty"`
	Expiry  string       `json:"expiry,omitempty"`
	Health  string       `json:"health,omitempty"`
	Details []detailPair `json:"details"`
}

type detailPair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

var (
	// "- 昵称: rio", "  • DFID: 1b**", "VIP类型：1"
	summaryLineRe = regexp.MustCompile(`^\s*(?:[-•*·]\s*)?([^:：]{1,24}?)\s*[:：]\s*(.*)$`)
	tierKeyRe     = regexp.MustCompile(`(?i)(vip|会员|等级|音质)`)
	expiryKeyRe   = regexp.MustCompile(`(到期|过期时间|有效期|expire)`)
	invalidRe     = regexp.MustCompile(`(不可用|失效|过期|校验失败|未确认|未识别登录态|用户未登录)`)
)

// parseSummary turns a plugin's multi-line status text into key/value pairs.
// Lines that do not look like "key: value" are kept as value-only entries so
// nothing is lost.
func parseSummary(summary string) []detailPair {
	out := []detailPair{}
	for _, line := range strings.Split(summary, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := summaryLineRe.FindStringSubmatch(line); m != nil && !strings.Contains(m[1], "http") {
			out = append(out, detailPair{Key: strings.TrimSpace(m[1]), Value: strings.TrimSpace(m[2])})
			continue
		}
		out = append(out, detailPair{Value: strings.TrimLeft(line, "-•*· ")})
	}
	return out
}

// maskID keeps the first and last two characters of an account id.
func maskID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || id == "0" {
		return ""
	}
	if len(id) <= 4 {
		return strings.Repeat("*", len(id))
	}
	return id[:2] + strings.Repeat("*", min(len(id)-4, 6)) + id[len(id)-2:]
}

func detailValue(details []detailPair, keyRe *regexp.Regexp, skip func(key string) bool) (string, string) {
	for _, d := range details {
		if d.Key == "" || d.Value == "" || !keyRe.MatchString(d.Key) || (skip != nil && skip(d.Key)) {
			continue
		}
		return d.Key, d.Value
	}
	return "", ""
}

// buildAccountView derives the card from the structured AccountStatus first
// and falls back to the parsed summary text.
func (s *Server) buildAccountView(ctx context.Context, plat platform.Platform, out *accountDTO) accountView {
	v := accountView{Details: []detailPair{}}
	st := out.Status
	switch {
	case out.StatusError != nil:
		v.State, v.Label, v.Health = "error", "异常", "状态查询失败，展开详情查看原因"
		return v
	case st == nil:
		v.State, v.Label = "unsupported", "不支持查询"
		return v
	}
	v.Details = parseSummary(st.Summary)

	if nick := strings.TrimSpace(st.Nickname); nick != "" {
		v.Account = nick
		if id := maskID(st.UserID); id != "" {
			v.Account += " · " + id
		}
	} else if id := maskID(st.UserID); id != "" {
		v.Account = "UID " + id
	} else if _, nick := detailValue(v.Details, regexp.MustCompile(`^(昵称|用户名|nickname)$`), nil); nick != "" {
		v.Account = nick
	}

	if k, val := detailValue(v.Details, tierKeyRe, func(k string) bool { return expiryKeyRe.MatchString(k) }); val != "" {
		v.Tier = val
		if !strings.Contains(val, k) && !tierKeyRe.MatchString(val) {
			v.Tier = k + " " + val
		}
	}
	if st.ExpiresAt != nil && !st.ExpiresAt.IsZero() {
		v.Expiry = st.ExpiresAt.In(time.Local).Format("2006-01-02") + " 到期"
	} else if k, val := detailValue(v.Details, expiryKeyRe, nil); val != "" {
		v.Expiry = k + " " + val
	}

	configured := false
	for _, c := range out.Credentials {
		configured = configured || c.Configured
	}
	expiredByTime := st.ExpiresAt != nil && !st.ExpiresAt.IsZero() && st.ExpiresAt.Before(s.opts.Now())
	statusLine := ""
	if len(v.Details) > 0 {
		statusLine = v.Details[0].Value
	}
	switch {
	case !st.LoggedIn && strings.Contains(st.Summary, "无法验证登录"):
		v.State, v.Label = "unverified", "无法验证"
		v.Health = "Cookie 已导入，但平台接口没有返回账号信息（可能需要签名或被风控），无法确认是否登录"
	case st.LoggedIn && !expiredByTime:
		v.State, v.Label = "logged_in", "已登录"
		parts := []string{"凭据有效"}
		if ar, ok := plat.(platform.AutoRenewer); ok {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if rs, err := ar.GetAutoRenewStatus(cctx); err == nil && rs.Enabled {
				parts = append(parts, "已开启自动续期")
			} else {
				parts = append(parts, "可自动续期（未开启）")
			}
			cancel()
		} else if _, ok := plat.(platform.CookieRenewer); ok {
			parts = append(parts, "可手动续期")
		}
		v.Health = strings.Join(parts, " · ")
	case expiredByTime || (configured || summaryMentionsCredentials(st.Summary)) && invalidRe.MatchString(st.Summary):
		v.State, v.Label = "expired", "已过期"
		v.Health = "凭据已失效，请重新登录或导入"
		if r := firstMatchingValue(v.Details, regexp.MustCompile(`抖音返回|原因|错误`)); r != "" {
			v.Health = r
		}
	default:
		v.State, v.Label = "logged_out", "未登录"
		if probe := firstMatchingValue(v.Details, regexp.MustCompile(`^(验证|探测)$`)); strings.Contains(probe, "失败") || strings.Contains(probe, "超时") {
			v.Health = probe // e.g. "InnerTube 搜索失败（…卡在 TCP 连接（远端 [2001::1]:443）…）"
		} else if invalidRe.MatchString(statusLine) && configured {
			v.Health = statusLine
		} else if configured {
			v.Health = "已配置凭据，但未登录"
		} else {
			v.Health = "未配置凭据"
		}
	}
	return v
}

func summaryMentionsCredentials(summary string) bool {
	return strings.Contains(summary, "已配置") || strings.Contains(summary, "Cookie 字段") || strings.Contains(summary, "关键字段")
}

func firstMatchingValue(details []detailPair, keyRe *regexp.Regexp) string {
	for _, d := range details {
		if d.Key != "" && keyRe.MatchString(d.Key) && d.Value != "" {
			return d.Value
		}
	}
	return ""
}
