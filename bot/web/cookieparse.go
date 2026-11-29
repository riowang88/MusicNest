package web

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Smart cookie paste: one textbox accepts a raw Cookie header, DevTools "Copy
// as cURL" (bash or cmd), a Cookie-Editor / EditThisCookie JSON export, or a
// Netscape cookies.txt. The server extracts the pairs, keeps those for the
// platform's domains, and reports cookie NAMES only (never values).

type parsedCookie struct {
	Name   string
	Value  string
	Domain string // "" when the format carries no domain
}

const (
	cookieFormatHeader   = "header"
	cookieFormatCurl     = "curl"
	cookieFormatJSON     = "json"
	cookieFormatNetscape = "netscape"
	cookieFormatRaw      = "raw" // no name=value structure (e.g. a bare token)
)

// cookieSpec describes what a platform needs and how to get it.
type cookieSpec struct {
	Domains []string
	// Required lists alternatives groups: every group needs at least one
	// present name.
	Required [][]string
	Optional []string
	// ValueOnly: the plugin expects the bare value of Required[0][0] (Apple
	// Music's media-user-token), not a cookie string.
	ValueOnly bool
	// WrongDomainHint is shown when cookies from other sites were dropped.
	WrongDomainHint string
	// HostHints warn (without rejecting) about cURL copied from a host that
	// shares the cookie domain but is the wrong site.
	HostHints map[string]string
	Guide     cookieGuide
}

type cookieGuide struct {
	LoginURL string   `json:"login_url"`
	Needed   []string `json:"needed"`
	Steps    []string `json:"steps"`
}

var cookieSpecs = map[string]cookieSpec{
	"netease": {
		Domains:  []string{"163.com"},
		Required: [][]string{{"MUSIC_U"}},
		Optional: []string{"__csrf", "MUSIC_A_T", "MUSIC_R_T", "NMTID"},
		Guide: cookieGuide{LoginURL: "https://music.163.com/", Needed: []string{"MUSIC_U"}, Steps: []string{
			"电脑浏览器打开 music.163.com 并登录（推荐直接用上面的扫码登录）。",
			"按 F12 → 网络(Network)，刷新页面，右键任一 music.163.com 请求 → 复制 → 复制为 cURL，整段粘贴到这里。",
			"或在 应用(Application) → Cookie 里找到 MUSIC_U，粘贴 MUSIC_U=值。",
		}},
	},
	"bilibili": {
		Domains:  []string{"bilibili.com"},
		Required: [][]string{{"SESSDATA"}, {"bili_jct"}, {"DedeUserID"}},
		Optional: []string{"DedeUserID__ckMd5", "buvid3", "buvid4", "sid", "ac_time_value"},
		Guide: cookieGuide{LoginURL: "https://www.bilibili.com/", Needed: []string{"SESSDATA", "bili_jct", "DedeUserID"}, Steps: []string{
			"电脑浏览器打开 bilibili.com 并登录（推荐直接用上面的扫码登录）。",
			"F12 → 网络(Network)，刷新，右键任一 api.bilibili.com 请求 → 复制为 cURL，整段粘贴；或用 Cookie-Editor 扩展导出 JSON 粘贴。",
		}},
	},
	"qqmusic": {
		Domains:  []string{"qq.com"},
		Required: [][]string{{"uin", "wxuin", "p_uin"}, {"qqmusic_key", "qm_keyst"}},
		Optional: []string{"psrf_qqaccess_token", "psrf_qqrefresh_token", "psrf_qqopenid", "psrf_qqunionid", "psrf_musickey_createtime", "euin", "login_type"},
		Guide: cookieGuide{LoginURL: "https://y.qq.com/", Needed: []string{"uin", "qqmusic_key（或 qm_keyst）"}, Steps: []string{
			"电脑浏览器打开 y.qq.com，右上角登录（QQ 或微信扫码）。",
			"F12 → 网络(Network)，刷新，右键任一 u.y.qq.com 请求 → 复制为 cURL，整段粘贴到这里。",
			"qqmusic_key 约一周过期，过期后重新登录再导入。",
		}},
	},
	"soda": {
		// The plugin authenticates against www.douyin.com, so it needs a
		// 抖音网页版 (www.douyin.com) session. music.douyin.com is the
		// 汽水音乐合作平台 (creator back office), not a web player, and
		// qishui.com is a landing page.
		Domains:         []string{"douyin.com"},
		Required:        [][]string{{"sessionid", "sessionid_ss", "sid_tt", "sid_guard"}},
		Optional:        []string{"uid_tt", "uid_tt_ss", "ttwid", "odin_tt", "msToken", "passport_csrf_token"},
		WrongDomainHint: "汽水需要抖音网页版（www.douyin.com）的登录 Cookie；qishui.com 的 Cookie 在抖音接口上无效。请在 www.douyin.com 用抖音 App 扫码登录后再复制。",
		HostHints: map[string]string{
			"music.douyin.com": "这段 cURL 来自 music.douyin.com（汽水音乐合作平台 / 创作者后台）。建议改从 www.douyin.com 的请求复制：插件用抖音网页版接口验证登录。",
		},
		Guide: cookieGuide{LoginURL: "https://www.douyin.com/", Needed: []string{"sessionid（或 sid_tt / sid_guard）"}, Steps: []string{
			"电脑浏览器打开抖音网页版 www.douyin.com，用抖音 App 扫码登录（汽水音乐和抖音是同一个账号）。不要用 music.douyin.com，那是「汽水音乐合作平台」创作者后台。",
			"F12 → 网络(Network)，刷新，右键任一 www.douyin.com 请求 → 复制为 cURL，整段粘贴到这里。",
			"导入后点「检查」：显示昵称即成功；提示「用户未登录」说明 Cookie 不是抖音登录态；提示「无法验证」说明抖音接口要求签名或风控，Cookie 可能仍然有效。",
		}},
	},
	"spotify": {
		Domains:   []string{"spotify.com"},
		Required:  [][]string{{"sp_dc"}},
		ValueOnly: true,
		Guide: cookieGuide{LoginURL: "https://open.spotify.com/", Needed: []string{"sp_dc"}, Steps: []string{
			"电脑浏览器打开 open.spotify.com 并登录（Premium 账号可下载 AAC 256k，免费账号 128k）。",
			"F12 → 应用(Application) → Cookie → https://open.spotify.com，复制 sp_dc 的值粘贴；也可整段粘贴 cURL 或 Cookie-Editor JSON，会自动提取。",
			"sp_dc 有效期约一年；退出网页登录会让它失效。",
		}},
	},
	"youtubemusic": {
		Domains:  []string{"youtube.com"},
		Required: [][]string{{"__Secure-3PSID", "SID", "__Secure-1PSID"}, {"__Secure-3PAPISID", "SAPISID", "__Secure-1PAPISID"}},
		Optional: []string{"HSID", "SSID", "APISID", "LOGIN_INFO", "PREF", "VISITOR_INFO1_LIVE", "__Secure-3PSIDTS", "__Secure-3PSIDCC"},
		Guide: cookieGuide{LoginURL: "https://music.youtube.com/", Needed: []string{"SID（或 __Secure-3PSID）", "SAPISID（或 __Secure-3PAPISID）"}, Steps: []string{
			"电脑浏览器打开 music.youtube.com 并登录 Google 账号（可选：不配置也能匿名下载，配置后更稳、少被限流）。",
			"F12 → 网络(Network)，刷新，右键任一 music.youtube.com/youtubei 请求 → 复制为 cURL，整段粘贴；或用 Cookie-Editor 导出 JSON。",
			"导入后点「检查」验证下载链路。",
		}},
	},
	"applemusic": {
		Domains:   []string{"apple.com"},
		Required:  [][]string{{"media-user-token"}},
		ValueOnly: true,
		Guide: cookieGuide{LoginURL: "https://music.apple.com/", Needed: []string{"media-user-token"}, Steps: []string{
			"电脑浏览器打开 music.apple.com 并登录 Apple ID。",
			"F12 → 应用(Application) → Cookie → https://music.apple.com，复制 media-user-token 的值粘贴；也可粘贴 cURL 或 Cookie-Editor JSON，会自动提取。",
		}},
	},
}

var (
	curlHeaderRe = regexp.MustCompile(`(?is)(?:-H|--header)\s+(\$?'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")`)
	curlCookieRe = regexp.MustCompile(`(?is)(?:-b|--cookie)\s+(\$?'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")`)
	curlURLRe    = regexp.MustCompile(`(?i)\bcurl\s+(?:\^?["'])?(https?://[^\s"'^]+)`)
)

// parseCookieInput detects the format and returns the cookies in input order.
func parseCookieInput(raw string) ([]parsedCookie, string) {
	text := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
	switch {
	case text == "":
		return nil, cookieFormatRaw
	case strings.HasPrefix(strings.ToLower(text), "curl "):
		return parseCurlCookies(text), cookieFormatCurl
	case strings.HasPrefix(text, "[") || strings.HasPrefix(text, "{"):
		if cs, ok := parseJSONCookies(text); ok {
			return cs, cookieFormatJSON
		}
	}
	if cs, ok := parseNetscapeCookies(text); ok {
		return cs, cookieFormatNetscape
	}
	// A pasted block of request headers: use the Cookie line.
	if strings.Contains(text, "\n") {
		for _, line := range strings.Split(text, "\n") {
			if l := strings.TrimSpace(line); strings.HasPrefix(strings.ToLower(l), "cookie:") {
				text = l
				break
			}
		}
	}
	if strings.HasPrefix(strings.ToLower(text), "cookie:") {
		text = strings.TrimSpace(text[len("cookie:"):])
	}
	cs := parseCookieHeader(text, "")
	if len(cs) == 0 {
		return nil, cookieFormatRaw
	}
	return cs, cookieFormatHeader
}

func parseCookieHeader(header, domain string) []parsedCookie {
	var out []parsedCookie
	for _, part := range strings.Split(header, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || strings.ContainsAny(name, " \t\r\n\"'{}") {
			continue
		}
		out = append(out, parsedCookie{Name: name, Value: strings.Trim(strings.TrimSpace(value), `"`), Domain: domain})
	}
	return out
}

// unquoteShell undoes bash ('...', $'...') and cmd (^"...^") quoting enough
// for header values.
func unquoteShell(s string) string {
	switch {
	case strings.HasPrefix(s, "$'") && strings.HasSuffix(s, "'"):
		s = s[2 : len(s)-1]
		s = strings.NewReplacer(`\'`, `'`, `\\`, `\`, `\"`, `"`).Replace(s)
	case strings.HasPrefix(s, "'") && strings.HasSuffix(s, "'"):
		s = s[1 : len(s)-1]
	case strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`):
		s = s[1 : len(s)-1]
		s = strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`, "\\`", "`").Replace(s)
	}
	return s
}

func parseCurlCookies(text string) []parsedCookie {
	// "Copy as cURL (cmd)" escapes with ^ (^" ^% ^&); undo it first.
	if strings.Contains(text, `^"`) {
		text = strings.NewReplacer(`^\^"`, `"`, `^"`, `"`, `^^`, `^`, `^%`, `%`, `^&`, `&`, `^<`, `<`, `^>`, `>`, `^|`, `|`, "^\r\n", " ", "^\n", " ").Replace(text)
	}
	text = strings.NewReplacer("\\\r\n", " ", "\\\n", " ").Replace(text)
	domain := ""
	if m := curlURLRe.FindStringSubmatch(text); m != nil {
		if u, err := url.Parse(m[1]); err == nil {
			domain = u.Hostname()
		}
	}
	var out []parsedCookie
	for _, m := range curlHeaderRe.FindAllStringSubmatch(text, -1) {
		h := unquoteShell(m[1])
		name, value, ok := strings.Cut(h, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "cookie") {
			out = append(out, parseCookieHeader(value, domain)...)
		}
	}
	for _, m := range curlCookieRe.FindAllStringSubmatch(text, -1) {
		out = append(out, parseCookieHeader(unquoteShell(m[1]), domain)...)
	}
	return out
}

func parseJSONCookies(text string) ([]parsedCookie, bool) {
	type jsonCookie struct {
		Name   string `json:"name"`
		Value  string `json:"value"`
		Domain string `json:"domain"`
	}
	var list []jsonCookie
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		var wrapped struct {
			Cookies []jsonCookie `json:"cookies"`
		}
		if err := json.Unmarshal([]byte(text), &wrapped); err != nil || len(wrapped.Cookies) == 0 {
			return nil, false
		}
		list = wrapped.Cookies
	}
	out := make([]parsedCookie, 0, len(list))
	for _, c := range list {
		if name := strings.TrimSpace(c.Name); name != "" {
			out = append(out, parsedCookie{Name: name, Value: strings.TrimSpace(c.Value), Domain: strings.TrimSpace(c.Domain)})
		}
	}
	return out, len(out) > 0
}

func parseNetscapeCookies(text string) ([]parsedCookie, bool) {
	var out []parsedCookie
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#HttpOnly_") {
			line = strings.TrimPrefix(line, "#HttpOnly_")
		} else if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 {
			continue
		}
		if name := strings.TrimSpace(f[5]); name != "" {
			out = append(out, parsedCookie{Name: name, Value: strings.TrimSpace(strings.Join(f[6:], "\t")), Domain: strings.TrimSpace(f[0])})
		}
	}
	return out, len(out) > 0
}

func domainMatches(cookieDomain string, domains []string) bool {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookieDomain)), ".")
	if d == "" || len(domains) == 0 {
		return true
	}
	for _, want := range domains {
		if d == want || strings.HasSuffix(d, "."+want) {
			return true
		}
	}
	return false
}

// cookieAnalysis is what the browser sees: names only.
type cookieAnalysis struct {
	Format     string   `json:"format"`
	Recognized []string `json:"recognized"`
	Missing    []string `json:"missing"`
	Others     []string `json:"others"`
	Ignored    int      `json:"ignored_other_domains"`
	// IgnoredDomains lists the other sites (host names, not values).
	IgnoredDomains []string `json:"ignored_domains"`
	Warnings       []string `json:"warnings"`
	// ValueOnly: only the required value is handed to the plugin; "others"
	// are dropped, not imported.
	ValueOnly bool `json:"value_only"`
	OK        bool `json:"ok"`

	normalized string // what goes to the plugin; never serialized
}

// analyzeCookieInput parses raw for the platform and builds the string the
// plugin's ImportCookie expects.
func analyzeCookieInput(platformName, raw string) cookieAnalysis {
	spec, hasSpec := cookieSpecs[platformName]
	cookies, format := parseCookieInput(raw)
	a := cookieAnalysis{Format: format, Recognized: []string{}, Missing: []string{}, Others: []string{}, IgnoredDomains: []string{}, Warnings: []string{}}

	if format == cookieFormatRaw {
		// A bare value: only meaningful for ValueOnly platforms (or unknown
		// ones, which get the legacy pass-through).
		v := strings.Trim(strings.TrimSpace(raw), "`\"'")
		switch {
		case hasSpec && spec.ValueOnly && v != "" && !strings.ContainsAny(v, " \t\n;"):
			a.ValueOnly = true
			a.Recognized = append(a.Recognized, spec.Required[0][0])
			a.normalized, a.OK = v, true
		case !hasSpec && v != "":
			a.normalized, a.OK = v, true
		default:
			for _, g := range spec.Required {
				a.Missing = append(a.Missing, strings.Join(g, " 或 "))
			}
		}
		return a
	}

	// Keep the platform's cookies; first non-empty value per name wins.
	values := map[string]string{}
	var order []string
	for _, c := range cookies {
		if hasSpec && !domainMatches(c.Domain, spec.Domains) {
			a.Ignored++
			if d := strings.TrimPrefix(strings.ToLower(c.Domain), "."); d != "" && !slices.Contains(a.IgnoredDomains, d) && len(a.IgnoredDomains) < 10 {
				a.IgnoredDomains = append(a.IgnoredDomains, d)
			}
			continue
		}
		if _, seen := values[c.Name]; seen {
			if values[c.Name] == "" {
				values[c.Name] = c.Value
			}
			continue
		}
		values[c.Name] = c.Value
		order = append(order, c.Name)
	}
	present := func(n string) bool { return strings.TrimSpace(values[n]) != "" }

	known := map[string]bool{}
	if hasSpec {
		a.OK = true
		for _, g := range spec.Required {
			found := false
			for _, n := range g {
				known[n] = true
				if present(n) {
					a.Recognized = append(a.Recognized, n)
					found = true
				}
			}
			if !found {
				a.OK = false
				a.Missing = append(a.Missing, strings.Join(g, " 或 "))
			}
		}
		for _, n := range spec.Optional {
			known[n] = true
			if present(n) {
				a.Recognized = append(a.Recognized, n)
			}
		}
	} else {
		a.OK = len(order) > 0
	}
	if a.Ignored > 0 && len(a.Recognized) == 0 {
		msg := "这些 Cookie 来自 " + strings.Join(a.IgnoredDomains, "、") + "，不是 " + strings.Join(spec.Domains, " / ") + " 的。"
		if spec.WrongDomainHint != "" {
			msg += spec.WrongDomainHint
		}
		a.Warnings = append(a.Warnings, msg)
	} else if a.Ignored > 0 && spec.WrongDomainHint != "" && slices.ContainsFunc(a.IgnoredDomains, func(d string) bool { return strings.Contains(d, "qishui") }) {
		a.Warnings = append(a.Warnings, "已忽略 qishui.com 的 Cookie。"+spec.WrongDomainHint)
	}
	if format == cookieFormatCurl && len(cookies) > 0 {
		if hint, ok := spec.HostHints[strings.ToLower(cookies[0].Domain)]; ok {
			a.Warnings = append(a.Warnings, hint)
		}
	}
	for _, n := range order {
		if !known[n] {
			a.Others = append(a.Others, n)
		}
	}
	sort.Strings(a.Others)
	if len(a.Others) > 40 {
		a.Others = a.Others[:40]
	}

	if hasSpec && spec.ValueOnly {
		a.ValueOnly = true
		a.normalized = strings.TrimSpace(values[spec.Required[0][0]])
		return a
	}
	pairs := make([]string, 0, len(order))
	for _, n := range order {
		if v := values[n]; v != "" {
			pairs = append(pairs, n+"="+v)
		}
	}
	a.normalized = strings.Join(pairs, "; ")
	if !hasSpec && a.normalized == "" {
		a.OK = false
	}
	return a
}

// cookieValues returns every value analyzeCookieInput might have seen, so the
// caller can scrub them from plugin messages.
func cookieValues(raw string) []string {
	cookies, _ := parseCookieInput(raw)
	out := make([]string, 0, len(cookies)+1)
	for _, c := range cookies {
		out = append(out, c.Value)
	}
	return append(out, raw)
}
