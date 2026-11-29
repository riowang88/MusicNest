package soda

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type sodaSelfProfileResponse struct {
	StatusCode int    `json:"status_code"`
	StatusMsg  string `json:"status_msg"`
	User       struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		UniqueID string `json:"unique_id"`
	} `json:"user"`
	Data struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		UniqueID string `json:"unique_id"`
	} `json:"data"`
}

type sodaAccountInfoResponse struct {
	Data struct {
		UID      string `json:"uid"`
		Nickname string `json:"screen_name"`
		UniqueID string `json:"unique_id"`
		// Error responses: {"data":{"description":"会话过期，请重新登录","error_code":1},"message":"error"}
		Description string `json:"description"`
		ErrorCode   int    `json:"error_code"`
	} `json:"data"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

// sodaNotLoggedInError is douyin.com's own answer to the account probes:
// the session cookies are not a douyin.com login. Cookies from the 汽水音乐
// creator/partner back office or qishui.com do not authenticate here.
type sodaNotLoggedInError struct{ Reason string }

func (e *sodaNotLoggedInError) Error() string {
	return "douyin.com 未识别登录态: " + e.Reason
}

func (s *SodaPlatform) SupportedLoginMethods() []string {
	return []string{"cookie", "status"}
}

func (s *SodaPlatform) AccountStatus(ctx context.Context) (platform.AccountStatus, error) {
	status := platform.AccountStatus{
		Platform:        s.Name(),
		DisplayName:     s.Metadata().DisplayName,
		AuthMode:        "cookie",
		CanCheckCookie:  true,
		CanRenewCookie:  false,
		SupportedLogins: s.SupportedLoginMethods(),
	}
	if s == nil || s.client == nil {
		status.Summary = "- 状态: 插件未初始化"
		return status, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	fields := s.client.CookieMap()
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	core := s.client.CoreCookieSignals()
	probe, err := s.client.FetchSelfProfile(probeCtx)
	if err == nil && probe != nil {
		status.LoggedIn = true
		status.UserID = strings.TrimSpace(firstNonEmptyString(probe.User.UID, probe.Data.UID))
		status.Nickname = strings.TrimSpace(firstNonEmptyString(probe.User.Nickname, probe.Data.Nickname))
		lines := []string{"- 状态: 已登录"}
		if status.Nickname != "" {
			lines = append(lines, "- 昵称: "+status.Nickname)
		}
		if status.UserID != "" {
			lines = append(lines, "- UID: "+maskSodaValue(status.UserID))
		}
		if unique := strings.TrimSpace(firstNonEmptyString(probe.User.UniqueID, probe.Data.UniqueID)); unique != "" {
			lines = append(lines, "- UniqueID: "+maskSodaValue(unique))
		}
		if len(keys) > 0 {
			lines = append(lines, "- Cookie 字段: "+strings.Join(keys, ", "))
		}
		status.Summary = strings.Join(lines, "\n")
		return status, nil
	}
	var notLoggedIn *sodaNotLoggedInError
	var probeErr *sodaProbeError
	douyinReason := ""
	if errors.As(err, &notLoggedIn) && len(keys) > 0 {
		douyinReason = "- 抖音返回: " + notLoggedIn.Reason + "（Cookie 需来自抖音网页版 www.douyin.com 的登录；music.douyin.com 是汽水音乐合作平台，那里的登录不一定是抖音会话）"
	}
	if errors.As(err, &probeErr) && len(core) > 0 {
		lines := []string{
			"- 状态: Cookie 已导入，但抖音接口未返回账号信息，当前无法验证登录（可能需要请求签名或被风控）",
			"- 探测: " + probeErr.Diag,
			"- 关键字段: " + strings.Join(core, ", "),
		}
		status.Summary = strings.Join(lines, "\n")
		return status, nil
	}
	lines := []string{"- 状态: 未登录"}
	if len(core) > 0 {
		lines = []string{"- 状态: 已配置 Cookie，但当前不可用"}
		lines = append(lines, "- 关键字段: "+strings.Join(core, ", "))
	} else if len(keys) > 0 {
		lines = []string{"- 状态: 仅配置辅助 Cookie，未检测到核心登录字段"}
	}
	if douyinReason != "" {
		lines = append(lines, douyinReason)
	}
	if len(keys) > 0 {
		lines = append(lines, "- Cookie 字段: "+strings.Join(keys, ", "))
	}
	status.Summary = strings.Join(lines, "\n")
	return status, nil
}

func (s *SodaPlatform) ImportCookie(ctx context.Context, raw string) (platform.CookieImportResult, error) {
	_ = ctx
	if s == nil || s.client == nil {
		return platform.CookieImportResult{}, fmt.Errorf("soda client unavailable")
	}
	raw = normalizeSodaCookieString(raw)
	if raw == "" {
		return platform.CookieImportResult{}, fmt.Errorf("cookie empty")
	}
	s.client.SetCookie(raw)
	if err := s.client.persistCookie(raw); err != nil {
		return platform.CookieImportResult{}, err
	}
	core := s.client.CoreCookieSignals()
	message := "汽水音乐 Cookie 已更新"
	if len(core) > 0 {
		message += "\n检测到关键字段: " + strings.Join(core, ", ")
	} else {
		message += "\n未检测到 sessionid/sid_tt/sid_guard/uid_tt 等核心字段，可能只能访问公开内容"
	}
	return platform.CookieImportResult{Updated: true, Message: message}, nil
}

func (c *Client) SetCookie(raw string) {
	if c == nil {
		return
	}
	c.cookie = normalizeSodaCookieString(raw)
}

func (c *Client) persistCookie(raw string) error {
	if c == nil {
		return fmt.Errorf("soda client unavailable")
	}
	if c.persistFunc == nil {
		return fmt.Errorf("soda persist func unavailable")
	}
	return c.persistFunc(map[string]string{"cookie": normalizeSodaCookieString(raw)})
}

func (c *Client) Cookie() string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.cookie)
}

func (c *Client) CookieMap() map[string]string {
	result := make(map[string]string)
	raw := c.Cookie()
	raw = strings.TrimSpace(strings.Trim(raw, "`\"'"))
	for _, part := range strings.Split(raw, ";") {
		pair := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(pair) != 2 {
			continue
		}
		key := strings.TrimSpace(pair[0])
		value := strings.TrimSpace(pair[1])
		if key == "" || value == "" {
			continue
		}
		result[key] = value
	}
	return result
}

func (c *Client) CoreCookieSignals() []string {
	keys := []string{"sessionid", "sessionid_ss", "sid_tt", "sid_guard", "uid_tt", "uid_tt_ss", "ttwid", "odin_tt", "msToken", "passport_csrf_token"}
	available := make([]string, 0, len(keys))
	fields := c.CookieMap()
	for _, key := range keys {
		if strings.TrimSpace(fields[key]) != "" {
			available = append(available, key)
		}
	}
	return available
}

func (c *Client) FetchSelfProfile(ctx context.Context) (*sodaSelfProfileResponse, error) {
	if c == nil {
		return nil, fmt.Errorf("soda client unavailable")
	}
	var reasons, diags []string
	for _, probe := range []struct{ name, url string }{
		{"profile/self", "https://www.douyin.com/aweme/v1/web/user/profile/self/"},
		{"account/info", "https://www.douyin.com/passport/web/account/info/"},
	} {
		status, body, err := c.probeJSON(ctx, probe.url)
		res, reason, diag := parseSodaAccountProbe(status, body, err)
		diags = append(diags, probe.name+": "+diag)
		if c.logger != nil {
			c.logger.Info("soda account probe", "endpoint", probe.name, "result", diag)
		}
		if res != nil {
			return res, nil
		}
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if len(reasons) > 0 {
		return nil, &sodaNotLoggedInError{Reason: strings.Join(reasons, "；")}
	}
	return nil, &sodaProbeError{Diag: strings.Join(diags, "；")}
}

// sodaProbeError: douyin answered, but with nothing that says logged in or
// logged out (empty body, a verification page, unexpected JSON). Usually the
// web API wants signed parameters (a_bogus/msToken) or the egress is
// risk-controlled; the cookie may still be fine.
type sodaProbeError struct{ Diag string }

func (e *sodaProbeError) Error() string { return "douyin 账号接口无有效响应: " + e.Diag }

// probeJSON is a GET that keeps the status and (bounded) body even for
// non-200 answers, for diagnostics.
func (c *Client) probeJSON(ctx context.Context, rawURL string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", sodaUserAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Referer", "https://www.douyin.com/")
	if cookie := strings.TrimSpace(c.cookie); cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	return resp.StatusCode, body, err
}

// parseSodaAccountProbe reads either probe's answer. It returns the profile
// when a uid is present, an explicit "not logged in" reason, and always a
// short diagnostic that never contains personal data or cookie values.
func parseSodaAccountProbe(status int, body []byte, err error) (*sodaSelfProfileResponse, string, string) {
	if err != nil {
		return nil, "", "请求失败 " + truncateSoda(err.Error(), 80)
	}
	trimmed := strings.TrimSpace(string(body))
	switch {
	case status != http.StatusOK && trimmed == "":
		return nil, "", fmt.Sprintf("HTTP %d 空响应", status)
	case trimmed == "":
		return nil, "", fmt.Sprintf("HTTP %d 空响应（通常是缺少签名参数）", status)
	case !strings.HasPrefix(trimmed, "{"):
		return nil, "", fmt.Sprintf("HTTP %d 非 JSON（%d 字节，可能是验证页）", status, len(body))
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", fmt.Sprintf("HTTP %d JSON 解析失败", status)
	}
	user, _ := m["user"].(map[string]any)
	data, _ := m["data"].(map[string]any)
	uid := firstNonEmptyString(jsonText(user, "uid"), jsonText(user, "uid_str"), jsonText(data, "uid"), jsonText(data, "user_id_str"), jsonText(data, "user_id"))
	if uid != "" && uid != "0" {
		res := &sodaSelfProfileResponse{}
		res.User.UID = uid
		res.User.Nickname = firstNonEmptyString(jsonText(user, "nickname"), jsonText(data, "nickname"), jsonText(data, "screen_name"), jsonText(data, "name"))
		res.User.UniqueID = firstNonEmptyString(jsonText(user, "unique_id"), jsonText(data, "unique_id"))
		return res, "", fmt.Sprintf("HTTP %d 已登录", status)
	}
	code := firstNonEmptyString(jsonText(m, "status_code"), jsonText(data, "error_code"))
	msg := firstNonEmptyString(jsonText(m, "status_msg"), jsonText(data, "description"))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	diag := fmt.Sprintf("HTTP %d code=%s msg=%s keys=%s", status, firstNonEmptyString(code, "-"), truncateSoda(firstNonEmptyString(msg, "-"), 40), strings.Join(keys, ","))
	if strings.Contains(msg, "未登录") || strings.Contains(msg, "会话过期") || strings.Contains(msg, "重新登录") {
		reason := msg
		if code != "" {
			reason = fmt.Sprintf("%s (code=%s)", msg, code)
		}
		return nil, reason, diag
	}
	return nil, "", diag
}

func jsonText(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case json.Number:
		return v.String()
	}
	return ""
}

func truncateSoda(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

func (c *Client) CanAccessCoreContent(ctx context.Context) bool {
	if c == nil {
		return false
	}
	resp, err := c.fetchTrackWeb(ctx, "7620326800652224539")
	if err != nil {
		return false
	}
	trackData := resp.TrackInfo
	if strings.TrimSpace(trackData.ID) == "" {
		trackData = resp.Track
	}
	if strings.TrimSpace(trackData.ID) == "" {
		return false
	}
	if strings.TrimSpace(resp.TrackPlayer.URLPlayerInfo) == "" {
		return false
	}
	playInfos, err := c.fetchPlayInfos(ctx, resp.TrackPlayer.URLPlayerInfo)
	if err != nil || len(playInfos) == 0 {
		return false
	}
	best := playInfos[0]
	return strings.TrimSpace(firstNonEmptyString(best.MainPlayURL, best.BackupPlayURL)) != ""
}

func (c *Client) getJSONWithHeaders(ctx context.Context, rawURL string, extra map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", sodaUserAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if strings.TrimSpace(c.cookie) != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	for key, value := range extra {
		if strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
			continue
		}
		req.Header.Set(key, value)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("soda status request failed: %d", resp.StatusCode)
	}
	return body, nil
}

func normalizeSodaCookieString(raw string) string {
	raw = strings.TrimSpace(strings.Trim(raw, "`\"'"))
	raw = strings.TrimSpace(strings.TrimPrefix(raw, "cookie="))
	parts := strings.Split(raw, ";")
	items := make([]string, 0, len(parts))
	for _, part := range parts {
		pair := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(pair) != 2 {
			continue
		}
		key := strings.TrimSpace(pair[0])
		value := strings.TrimSpace(pair[1])
		if key == "" || value == "" {
			continue
		}
		items = append(items, key+"="+value)
	}
	return strings.Join(items, "; ")
}

func maskSodaValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if len(value) <= 4 {
		return strings.Repeat("*", len(value))
	}
	return value[:2] + strings.Repeat("*", len(value)-4) + value[len(value)-2:]
}
