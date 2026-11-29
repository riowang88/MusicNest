package qqmusic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// QQ Music web login by QQ mobile QR (ptlogin2), as y.qq.com does it:
//
//  1. ptqrshow returns the QR PNG and sets the qrsig cookie.
//  2. ptqrlogin is polled with ptqrtoken=hash33(qrsig); it answers
//     ptuiCB('66'..) waiting, '67' scanned, '65' expired, '0' success + a
//     check_sig URL.
//  3. check_sig sets p_skey for graph.qq.com; graph.qq.com/oauth2.0/authorize
//     (g_tk from p_skey) redirects with an OAuth code for QQ Music's appid.
//  4. musicu QQConnectLogin.LoginServer/QQLogin exchanges the code for
//     musicid + musickey (+ refresh token), stored as the plugin cookie.
const (
	qqPtloginAppID   = "716027609"
	qqPtloginDaid    = "383"
	qqMusicOAuthAID  = "100497308"
	qqPtqrshowURL    = "https://ssl.ptlogin2.qq.com/ptqrshow"
	qqPtqrloginURL   = "https://ssl.ptlogin2.qq.com/ptqrlogin"
	qqGraphAuthorize = "https://graph.qq.com/oauth2.0/authorize"
	qqGraphURL       = "https://graph.qq.com/"
	qqMusicuLoginURL = "https://u.y.qq.com/cgi-bin/musicu.fcg"
	qqQRRedirectURI  = "https://y.qq.com/portal/wx_redirect.html?login_type=1&surl=https://y.qq.com/"
	qqQRReferer      = "https://xui.ptlogin2.qq.com/"
	qqQRUserAgent    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"
)

var ptuiCBRe = regexp.MustCompile(`ptuiCB\(\s*'([^']*)'\s*,\s*'([^']*)'\s*,\s*'([^']*)'\s*,\s*'([^']*)'\s*,\s*'([^']*)'`)

type qqQRStore struct {
	mu      sync.Mutex
	next    uint64
	cancels map[string]context.CancelFunc
}

var qqQRSessions = &qqQRStore{cancels: map[string]context.CancelFunc{}}

func (s *qqQRStore) newID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	return fmt.Sprintf("qqmusic-%d", s.next)
}

func (s *qqQRStore) set(id string, cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancels[id] = cancel
	s.mu.Unlock()
}

func (s *qqQRStore) clear(id string) {
	s.mu.Lock()
	delete(s.cancels, id)
	s.mu.Unlock()
}

func (s *qqQRStore) cancel(id string) bool {
	s.mu.Lock()
	cancel, ok := s.cancels[id]
	delete(s.cancels, id)
	s.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

// hash33 is ptlogin's ptqrtoken hash of qrsig.
func hash33(s string) int64 {
	var e int64
	for _, c := range s {
		e += (e << 5) + int64(c)
	}
	return e & 2147483647
}

// gtk is the g_tk CSRF token derived from p_skey/skey.
func gtk(s string) int64 {
	var h int64 = 5381
	for _, c := range s {
		h += (h << 5) + int64(c)
	}
	return h & 0x7fffffff
}

// qrHTTPClient returns a client sharing the plugin transport (proxy settings)
// with its own cookie jar and no redirect following.
func (c *Client) qrHTTPClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	var transport http.RoundTripper
	timeout := 20 * time.Second
	if c != nil && c.httpClient != nil {
		transport = c.httpClient.Transport
		if c.httpClient.Timeout > 0 {
			timeout = c.httpClient.Timeout
		}
	}
	return &http.Client{
		Transport:     transport,
		Jar:           jar,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func qqQRGet(ctx context.Context, hc *http.Client, rawURL string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Referer", qqQRReferer)
	req.Header.Set("User-Agent", qqQRUserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp, body, err
}

func jarCookie(hc *http.Client, rawURL, name string) string {
	u, err := url.Parse(rawURL)
	if err != nil || hc.Jar == nil {
		return ""
	}
	for _, ck := range hc.Jar.Cookies(u) {
		if ck.Name == name {
			return ck.Value
		}
	}
	return ""
}

func (q *QQMusicPlatform) StartQRLogin(ctx context.Context) (*platform.QRLoginSession, error) {
	if q == nil || q.client == nil {
		return nil, fmt.Errorf("qqmusic client unavailable")
	}
	hc := q.client.qrHTTPClient()
	params := url.Values{
		"appid": {qqPtloginAppID}, "e": {"2"}, "l": {"M"}, "s": {"3"}, "d": {"72"}, "v": {"4"},
		"t": {strconv.FormatFloat(rand.Float64(), 'f', 16, 64)}, "daid": {qqPtloginDaid}, "pt_3rd_aid": {qqMusicOAuthAID},
	}
	resp, png, err := qqQRGet(ctx, hc, qqPtqrshowURL+"?"+params.Encode())
	if err != nil {
		return nil, fmt.Errorf("qqmusic qr: %w", err)
	}
	if resp.StatusCode != http.StatusOK || len(png) < 8 || string(png[1:4]) != "PNG" {
		return nil, fmt.Errorf("qqmusic qr: unexpected ptqrshow response (HTTP %d)", resp.StatusCode)
	}
	qrsig := jarCookie(hc, qqPtqrshowURL, "qrsig")
	if qrsig == "" {
		return nil, fmt.Errorf("qqmusic qr: ptqrshow did not set qrsig")
	}
	session := &platform.QRLoginSession{
		Platform: q.Name(),
		Image:    platform.QRLoginImage{PNG: png, FileName: "qqmusic_qr.png"},
		CancelID: qqQRSessions.newID(),
		Caption:  "已生成 QQ 音乐扫码二维码（用手机 QQ 扫码）",
		Timeout:  2 * time.Minute,
	}
	session.Cancel = func() { qqQRSessions.cancel(session.CancelID) }
	token := strconv.FormatInt(hash33(qrsig), 10)
	session.Poll = func(ctx context.Context, onUpdate func(platform.QRLoginUpdate, error)) {
		if onUpdate == nil {
			return
		}
		pollCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		qqQRSessions.set(session.CancelID, cancel)
		defer qqQRSessions.clear(session.CancelID)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		last := "66|"
		cancelled := platform.QRLoginUpdate{State: "cancelled", Message: "已取消 QQ 音乐二维码登录", Final: true, Caption: "已取消 QQ 音乐二维码登录"}
		for {
			code, text, jump, err := q.client.pollPtqrlogin(pollCtx, hc, token)
			if err != nil {
				if pollCtx.Err() != nil {
					onUpdate(cancelled, nil)
					return
				}
				onUpdate(platform.QRLoginUpdate{}, err)
				return
			}
			q.client.logDebug("qqmusic qr poll", "session", session.CancelID, "code", code)
			if code == "0" {
				if err := q.client.finishQRLogin(pollCtx, hc, jump); err != nil {
					onUpdate(platform.QRLoginUpdate{}, err)
					return
				}
				update := platform.QRLoginUpdate{State: "success", Message: "QQ 音乐扫码登录成功", Final: true, Caption: "QQ 音乐扫码登录成功"}
				if st, err := q.AccountStatus(context.Background()); err == nil {
					update.Status = &st
				}
				onUpdate(update, nil)
				return
			}
			update := qqQRUpdate(code, text)
			if key := code + "|" + update.Message; key != last || update.Final {
				last = key
				onUpdate(update, nil)
			}
			if update.Final {
				return
			}
			select {
			case <-pollCtx.Done():
				onUpdate(cancelled, nil)
				return
			case <-ticker.C:
			}
		}
	}
	return session, nil
}

func (q *QQMusicPlatform) CancelQRLogin(ctx context.Context, cancelID string) error {
	_ = ctx
	if !qqQRSessions.cancel(strings.TrimSpace(cancelID)) {
		return fmt.Errorf("qr login session not found")
	}
	return nil
}

func qqQRUpdate(code, text string) platform.QRLoginUpdate {
	u := platform.QRLoginUpdate{}
	switch code {
	case "66":
		u.State, u.Message = "pending", "QQ 音乐二维码等待扫码"
	case "67":
		u.State, u.Message = "scanned", "已扫码，请在手机 QQ 上确认"
	case "65":
		u.State, u.Message, u.Final = "expired", "QQ 音乐二维码已过期", true
	case "68":
		u.State, u.Message, u.Final = "failed", "已在手机上拒绝本次登录", true
	default:
		u.State = "pending"
		u.Message = strings.TrimSpace(fmt.Sprintf("二维码状态码: %s %s", code, text))
	}
	u.Caption = u.Message
	return u
}

func (c *Client) pollPtqrlogin(ctx context.Context, hc *http.Client, token string) (code, text, jump string, err error) {
	params := url.Values{
		"u1": {"https://graph.qq.com/oauth2.0/login_jump"}, "ptqrtoken": {token}, "ptredirect": {"0"},
		"h": {"1"}, "t": {"1"}, "g": {"1"}, "from_ui": {"1"}, "ptlang": {"2052"},
		"action": {fmt.Sprintf("0-0-%d", time.Now().UnixMilli())}, "js_ver": {"20102616"}, "js_type": {"1"},
		"pt_uistyle": {"40"}, "aid": {qqPtloginAppID}, "daid": {qqPtloginDaid}, "pt_3rd_aid": {qqMusicOAuthAID}, "has_onekey": {"1"},
	}
	_, body, err := qqQRGet(ctx, hc, qqPtqrloginURL+"?"+params.Encode())
	if err != nil {
		return "", "", "", fmt.Errorf("qqmusic qr poll: %w", err)
	}
	m := ptuiCBRe.FindStringSubmatch(string(body))
	if m == nil {
		return "", "", "", fmt.Errorf("qqmusic qr poll: unexpected response")
	}
	return m[1], m[5], m[3], nil
}

type qqConnectLoginResponse struct {
	Code int `json:"code"`
	Req  struct {
		Code int `json:"code"`
		Data struct {
			MusicID            json.Number `json:"musicid"`
			StrMusicID         string      `json:"str_musicid"`
			MusicKey           string      `json:"musickey"`
			MusicKeyCreateTime int64       `json:"musickeyCreateTime"`
			RefreshToken       string      `json:"refresh_token"`
			AccessToken        string      `json:"access_token"`
			ExpiredAt          int64       `json:"expired_at"`
			OpenID             string      `json:"openid"`
			UnionID            string      `json:"unionid"`
			EncryptUin         string      `json:"encryptUin"`
		} `json:"data"`
	} `json:"req"`
}

// finishQRLogin turns a confirmed ptlogin into QQ Music credentials and
// stores them exactly like a cookie import.
func (c *Client) finishQRLogin(ctx context.Context, hc *http.Client, jump string) error {
	if !strings.HasPrefix(jump, "https://") {
		return fmt.Errorf("qqmusic qr: missing check_sig url")
	}
	if _, _, err := qqQRGet(ctx, hc, jump); err != nil {
		return fmt.Errorf("qqmusic qr check_sig: %w", err)
	}
	pskey := jarCookie(hc, qqGraphURL, "p_skey")
	if pskey == "" {
		return fmt.Errorf("qqmusic qr: no p_skey after check_sig")
	}
	form := url.Values{
		"response_type": {"code"}, "client_id": {qqMusicOAuthAID}, "redirect_uri": {qqQRRedirectURI},
		"scope": {"get_user_info,get_app_friends"}, "state": {"state"}, "switch": {""}, "from_ptlogin": {"1"},
		"src": {"1"}, "update_auth": {"1"}, "openapi": {"1010_1030"}, "g_tk": {strconv.FormatInt(gtk(pskey), 10)},
		"auth_time": {strconv.FormatInt(time.Now().UnixMilli(), 10)}, "ui": {fmt.Sprintf("%08X-%04X-%04X-%04X-%012X", rand.Uint32(), rand.Uint32()&0xffff, rand.Uint32()&0xffff, rand.Uint32()&0xffff, rand.Uint64()&0xffffffffffff)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qqGraphAuthorize, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", qqQRUserAgent)
	req.Header.Set("Referer", "https://graph.qq.com/")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("qqmusic qr authorize: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	code := ""
	if loc != nil {
		code = loc.Query().Get("code")
	}
	if code == "" {
		return fmt.Errorf("qqmusic qr: authorize returned no code (HTTP %d)", resp.StatusCode)
	}

	payload := map[string]any{
		"comm": map[string]any{"g_tk": 5381, "platform": "yqq", "ct": 24, "cv": 0, "tmeLoginType": 2},
		"req":  map[string]any{"module": "QQConnectLogin.LoginServer", "method": "QQLogin", "param": map[string]any{"code": code}},
	}
	body, err := c.postJSONNoCookie(ctx, qqMusicuLoginURL, payload)
	if err != nil {
		return fmt.Errorf("qqmusic qr login: %w", err)
	}
	var lr qqConnectLoginResponse
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&lr); err != nil {
		return fmt.Errorf("qqmusic qr login: decode: %w", err)
	}
	d := lr.Req.Data
	uin := strings.TrimSpace(d.StrMusicID)
	if uin == "" {
		uin = d.MusicID.String()
	}
	if lr.Code != 0 || lr.Req.Code != 0 || d.MusicKey == "" || uin == "" || uin == "0" {
		return fmt.Errorf("qqmusic qr login failed (code %d/%d)", lr.Code, lr.Req.Code)
	}
	pairs := map[string]string{
		"uin": uin, "qqmusic_key": d.MusicKey, "qm_keyst": d.MusicKey, "login_type": "1", "tmeLoginType": "2",
		"psrf_qqopenid": d.OpenID, "psrf_qqrefresh_token": d.RefreshToken, "psrf_qqaccess_token": d.AccessToken,
		"psrf_qqunionid": d.UnionID, "euin": d.EncryptUin,
	}
	if d.MusicKeyCreateTime > 0 {
		pairs["psrf_musickey_createtime"] = strconv.FormatInt(d.MusicKeyCreateTime, 10)
	}
	if d.ExpiredAt > 0 {
		pairs["psrf_access_token_expiresAt"] = strconv.FormatInt(d.ExpiredAt, 10)
	}
	for k, v := range pairs {
		if strings.TrimSpace(v) == "" {
			delete(pairs, k)
		}
	}
	cookie := renderCookie(pairs)
	c.setCookie(cookie)
	c.persistCookie(cookie)
	c.logInfo("qqmusic: qr login stored new credentials")
	return nil
}

func (c *Client) logDebug(msg string, args ...any) {
	if c != nil && c.logger != nil {
		c.logger.Debug(msg, args...)
	}
}
