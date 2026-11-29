package web

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
)

// Network routes per platform. The plugin keys are the ones the plugins read
// at startup through config.ResolveAPIProxyConfig / ResolveDownloadProxy:
//
//	proxy_mode      global | direct | custom   (API calls)
//	api_proxy_*     the custom proxy
//	download_proxy  "" (global DownloadProxy) | direct | api | <proxy URL>
//
// Proxy credentials are secrets: they are written to the config file but
// never returned; responses carry only whether they are set.

// proxyApplier is implemented by platforms that can switch their HTTP
// clients at runtime (youtubemusic, spotify). Others need a restart.
type proxyApplier interface {
	ApplyAPIProxy(cfg httpproxy.Config) error
}

type proxyView struct {
	URL     string `json:"url"`      // scheme://host:port, no credentials; "" = none
	AuthSet bool   `json:"auth_set"` // credentials configured
}

func proxyViewOf(cfg httpproxy.Config) proxyView {
	if !cfg.EnabledAndReady() {
		return proxyView{}
	}
	return proxyView{URL: cfg.URLString(), AuthSet: strings.TrimSpace(cfg.Auth) != ""}
}

// proxyViewOfURL renders a raw proxy URL without credentials.
func proxyViewOfURL(raw string) proxyView {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return proxyView{}
	}
	cfg, err := httpproxy.ParseProxyURL(raw)
	if err != nil {
		return proxyView{URL: "(无效)"}
	}
	return proxyViewOf(cfg)
}

func routeLabel(v proxyView) string {
	if v.URL == "" {
		return "直连"
	}
	return v.URL
}

type platformProxyDTO struct {
	Mode          string    `json:"mode"` // global | direct | custom
	Custom        proxyView `json:"custom"`
	DownloadMode  string    `json:"download_mode"` // global | direct | api | custom
	DownloadProxy proxyView `json:"download_custom"`
	EffectiveAPI  string    `json:"effective_api"`
	EffectiveDL   string    `json:"effective_download"`
	RuntimeApply  bool      `json:"runtime_apply"`
}

func (s *Server) platformProxy(name string) platformProxyDTO {
	cfg, _ := s.opts.Config.GetPluginConfig(name)
	str := func(k string) string { return strings.TrimSpace(fmt.Sprint(cfg[k])) }
	has := func(k string) bool { _, ok := cfg[k]; return ok }
	out := platformProxyDTO{}
	switch strings.ToLower(str("proxy_mode")) {
	case "global", "direct", "custom":
		out.Mode = strings.ToLower(str("proxy_mode"))
	default: // legacy keys
		switch {
		case has("api_proxy_enabled") && !strings.EqualFold(str("api_proxy_enabled"), "true") && str("api_proxy_enabled") != "1":
			out.Mode = "direct"
		case has("api_proxy_host"):
			out.Mode = "custom"
		default:
			out.Mode = "global"
		}
	}
	if has("api_proxy_host") {
		port, _ := strconv.Atoi(str("api_proxy_port"))
		out.Custom = proxyViewOf(httpproxy.Config{Enabled: true, Type: str("api_proxy_type"), Host: str("api_proxy_host"), Port: port, Auth: str("api_proxy_auth")})
	}
	switch dl := str("download_proxy"); strings.ToLower(dl) {
	case "", "<nil>", "global":
		out.DownloadMode = "global"
	case "direct", "api":
		out.DownloadMode = strings.ToLower(dl)
	default:
		out.DownloadMode = "custom"
		out.DownloadProxy = proxyViewOfURL(dl)
	}
	out.EffectiveAPI = routeLabel(proxyViewOf(s.opts.Config.ResolveAPIProxyConfig(name)))
	out.EffectiveDL = routeLabel(proxyViewOfURL(s.opts.Config.ResolveDownloadProxy(name)))
	if s.opts.Platforms != nil {
		_, out.RuntimeApply = s.opts.Platforms.Get(name).(proxyApplier)
	}
	return out
}

func (s *Server) handlePlatformProxyGet(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	writeJSON(w, http.StatusOK, s.platformProxy(name))
}

type platformProxyRequest struct {
	Mode         string `json:"mode"`
	URL          string `json:"url"`
	DownloadMode string `json:"download_mode"`
	DownloadURL  string `json:"download_url"`
}

func (s *Server) handlePlatformProxyPut(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	var req platformProxyRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {mode, url, download_mode, download_url}")
		return
	}
	cur, _ := s.opts.Config.GetPluginConfig(name)
	pairs := map[string]string{}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch mode {
	case "global":
		pairs["proxy_mode"] = "global"
	case "direct":
		pairs["proxy_mode"] = "direct"
		pairs["api_proxy_enabled"] = "false"
	case "custom":
		pc, err := s.parseProxyKeepingAuth(req.URL, fmt.Sprint(cur["api_proxy_auth"]), fmt.Sprint(cur["api_proxy_host"]), fmt.Sprint(cur["api_proxy_port"]))
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		pairs["proxy_mode"] = "custom"
		pairs["api_proxy_enabled"] = "true"
		pairs["api_proxy_type"] = pc.Type
		pairs["api_proxy_host"] = pc.Host
		pairs["api_proxy_port"] = strconv.Itoa(pc.Port)
		pairs["api_proxy_auth"] = pc.Auth
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "mode must be global, direct or custom")
		return
	}
	switch dm := strings.ToLower(strings.TrimSpace(req.DownloadMode)); dm {
	case "", "global":
		pairs["download_proxy"] = "global"
	case "direct", "api":
		pairs["download_proxy"] = dm
	case "custom":
		oldURL := fmt.Sprint(cur["download_proxy"])
		oldAuth, oldHost, oldPort := "", "", ""
		if oc, err := httpproxy.ParseProxyURL(oldURL); err == nil {
			oldAuth, oldHost, oldPort = oc.Auth, oc.Host, strconv.Itoa(oc.Port)
		}
		pc, err := s.parseProxyKeepingAuth(req.DownloadURL, oldAuth, oldHost, oldPort)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "download_url: "+err.Error())
			return
		}
		pairs["download_proxy"] = proxyURLWithAuth(pc)
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "download_mode must be global, direct, api or custom")
		return
	}
	if err := s.opts.Config.PersistPluginConfig(name, pairs); err != nil {
		s.audit(r, roleAdmin, "account.proxy_update", name, map[string]any{"error": err.Error()}, false)
		writeError(w, http.StatusInternalServerError, "internal", "save proxy settings: "+err.Error())
		return
	}
	applied, applyErr := s.applyPlatformProxy(name)
	view := s.platformProxy(name)
	detail := map[string]any{"mode": view.Mode, "api": view.EffectiveAPI, "download": view.EffectiveDL, "applied": applied}
	if applyErr != nil {
		detail["apply_error"] = applyErr.Error()
	}
	s.audit(r, roleAdmin, "account.proxy_update", name, detail, applyErr == nil)
	s.statusCache.invalidate(name)
	out := map[string]any{"proxy": view, "applied": applied, "restart_required": !view.RuntimeApply}
	if applyErr != nil {
		out["apply_error"] = applyErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

// parseProxyKeepingAuth parses a proxy URL; when it has no credentials and
// points at the same host:port as before, the stored credentials are kept
// (the browser never sees them, so it cannot send them back).
func (s *Server) parseProxyKeepingAuth(raw, oldAuth, oldHost, oldPort string) (httpproxy.Config, error) {
	pc, err := httpproxy.ParseProxyURL(raw)
	if err != nil {
		return pc, err
	}
	if pc.Auth == "" && oldAuth != "" && oldAuth != "<nil>" && strings.EqualFold(pc.Host, strings.TrimSpace(oldHost)) && strconv.Itoa(pc.Port) == strings.TrimSpace(oldPort) {
		pc.Auth = oldAuth
	}
	return pc, nil
}

func proxyURLWithAuth(pc httpproxy.Config) string {
	u := &url.URL{Scheme: pc.Type, Host: pc.Address()}
	if pc.Auth != "" {
		if user, pass, ok := strings.Cut(pc.Auth, ":"); ok {
			u.User = url.UserPassword(user, pass)
		} else {
			u.User = url.User(pc.Auth)
		}
	}
	return u.String()
}

// applyPlatformProxy pushes the effective API proxy into a running plugin.
func (s *Server) applyPlatformProxy(name string) (bool, error) {
	if s.opts.Platforms == nil {
		return false, nil
	}
	ap, ok := s.opts.Platforms.Get(name).(proxyApplier)
	if !ok {
		return false, nil
	}
	if err := ap.ApplyAPIProxy(s.opts.Config.ResolveAPIProxyConfig(name)); err != nil {
		return false, err
	}
	return true, nil
}

// ---- global ----

type globalProxyDTO struct {
	API      proxyView `json:"api"`
	Download proxyView `json:"download"`
	Locked   []string  `json:"env_locked"`
}

var globalProxyKeys = []string{"ApiProxyEnabled", "ApiProxyType", "ApiProxyHost", "ApiProxyPort", "ApiProxyAuth", "DownloadProxy"}

func (s *Server) globalProxy() globalProxyDTO {
	c := s.opts.Config
	out := globalProxyDTO{
		API:      proxyViewOf(httpproxy.Config{Enabled: c.GetBool("ApiProxyEnabled"), Type: c.GetString("ApiProxyType"), Host: c.GetString("ApiProxyHost"), Port: c.GetInt("ApiProxyPort"), Auth: c.GetString("ApiProxyAuth")}),
		Download: proxyViewOfURL(c.GetString("DownloadProxy")),
		Locked:   []string{},
	}
	for _, k := range globalProxyKeys {
		if s.opts.EnvLocked(k) {
			out.Locked = append(out.Locked, k)
		}
	}
	return out
}

func (s *Server) handleGlobalProxyGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.globalProxy())
}

type globalProxyRequest struct {
	APIURL      *string `json:"api_url"`
	DownloadURL *string `json:"download_url"`
}

func (s *Server) handleGlobalProxyPut(w http.ResponseWriter, r *http.Request) {
	var req globalProxyRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {api_url?, download_url?}")
		return
	}
	c := s.opts.Config
	pairs := map[string]string{}
	if req.APIURL != nil {
		if strings.TrimSpace(*req.APIURL) == "" {
			pairs["ApiProxyEnabled"] = "false"
		} else {
			pc, err := s.parseProxyKeepingAuth(*req.APIURL, c.GetString("ApiProxyAuth"), c.GetString("ApiProxyHost"), strconv.Itoa(c.GetInt("ApiProxyPort")))
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "api_url: "+err.Error())
				return
			}
			pairs["ApiProxyEnabled"], pairs["ApiProxyType"], pairs["ApiProxyHost"] = "true", pc.Type, pc.Host
			pairs["ApiProxyPort"], pairs["ApiProxyAuth"] = strconv.Itoa(pc.Port), pc.Auth
		}
	}
	if req.DownloadURL != nil {
		if strings.TrimSpace(*req.DownloadURL) == "" {
			pairs["DownloadProxy"] = ""
		} else {
			old := c.GetString("DownloadProxy")
			oldAuth, oldHost, oldPort := "", "", ""
			if oc, err := httpproxy.ParseProxyURL(old); err == nil {
				oldAuth, oldHost, oldPort = oc.Auth, oc.Host, strconv.Itoa(oc.Port)
			}
			pc, err := s.parseProxyKeepingAuth(*req.DownloadURL, oldAuth, oldHost, oldPort)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "download_url: "+err.Error())
				return
			}
			pairs["DownloadProxy"] = proxyURLWithAuth(pc)
		}
	}
	for k := range pairs {
		if s.opts.EnvLocked(k) {
			writeError(w, http.StatusConflict, "env_locked", k+" is set by an environment variable")
			return
		}
	}
	if len(pairs) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"proxy": s.globalProxy()})
		return
	}
	if err := c.SetGlobalKeys(pairs); err != nil {
		s.audit(r, roleAdmin, "proxy.global_update", "", map[string]any{"error": err.Error()}, false)
		writeError(w, http.StatusInternalServerError, "internal", "save proxy settings: "+err.Error())
		return
	}
	// Platforms that follow the global proxy and can switch at runtime.
	applied := []string{}
	if s.opts.Platforms != nil {
		for _, name := range s.opts.Platforms.List() {
			if s.platformProxy(name).Mode == "global" {
				if ok, err := s.applyPlatformProxy(name); ok && err == nil {
					applied = append(applied, name)
				}
			}
			s.statusCache.invalidate(name)
		}
	}
	view := s.globalProxy()
	s.audit(r, roleAdmin, "proxy.global_update", "", map[string]any{"api": routeLabel(view.API), "download": routeLabel(view.Download), "applied": applied}, true)
	writeJSON(w, http.StatusOK, map[string]any{"proxy": view, "applied": applied})
}

// ---- connection test ----

// proxyTestTargets are cheap public pages per platform; the egress lookup
// goes to ipinfo.io. Nothing user-specific is sent.
var proxyTestTargets = map[string]string{
	"youtubemusic": "https://music.youtube.com/",
	"spotify":      "https://open.spotify.com/",
	"applemusic":   "https://music.apple.com/",
	"netease":      "https://music.163.com/",
	"bilibili":     "https://www.bilibili.com/",
	"kugou":        "https://www.kugou.com/",
	"qqmusic":      "https://y.qq.com/",
	"kuwo":         "https://www.kuwo.cn/",
	"soda":         "https://www.douyin.com/",
	"douyin":       "https://www.douyin.com/",
	"migu":         "https://music.migu.cn/",
	"qianqian":     "https://music.91q.com/",
	"joox":         "https://www.joox.com/",
	"jamendo":      "https://www.jamendo.com/",
	"fivesing":     "https://5sing.kugou.com/",
}

const egressURL = "https://ipinfo.io/json"

type probeResult struct {
	URL     string `json:"url"`
	Status  int    `json:"status,omitempty"`
	Millis  int64  `json:"ms"`
	Remote  string `json:"remote,omitempty"` // address actually connected to (the proxy, when proxied)
	Error   string `json:"error,omitempty"`
	StuckAt string `json:"stuck_at,omitempty"`
}

type egressResult struct {
	probeResult
	Country string `json:"country,omitempty"`
	Region  string `json:"region,omitempty"`
	Org     string `json:"org,omitempty"`
	IP      string `json:"ip,omitempty"` // masked
}

func (s *Server) handlePlatformProxyTest(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	which := r.URL.Query().Get("route")
	var hc *http.Client
	var route string
	const timeout = 8 * time.Second
	switch which {
	case "download":
		raw := s.opts.Config.ResolveDownloadProxy(name)
		route = routeLabel(proxyViewOfURL(raw))
		hc = &http.Client{Timeout: timeout, Transport: httpproxy.NewBaseTransport(timeout)}
		if raw != "" {
			pc, err := httpproxy.ParseProxyURL(raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid download proxy")
				return
			}
			hc, _ = httpproxy.NewHTTPClient(pc, timeout)
		}
	default:
		which = "api"
		pc := s.opts.Config.ResolveAPIProxyConfig(name)
		route = routeLabel(proxyViewOf(pc))
		var err error
		if hc, err = httpproxy.NewHTTPClient(pc, timeout); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		if hc == nil { // what the plugins use without a proxy
			hc = &http.Client{Timeout: timeout}
		}
	}
	if route == "直连" {
		if req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil); req != nil {
			if u, _ := http.ProxyFromEnvironment(req); u != nil && which == "api" {
				route = "直连（容器环境变量代理 " + u.Host + "）"
			}
		}
	}
	target := proxyTestTargets[name]
	out := map[string]any{"platform": name, "route_kind": which, "route": route}
	ctx, cancel := context.WithTimeout(r.Context(), 2*timeout)
	defer cancel()
	type res struct {
		p probeResult
		b []byte
	}
	tch, ech := make(chan res, 1), make(chan res, 1)
	go func() {
		if target == "" {
			tch <- res{}
			return
		}
		p, _ := probeURL(ctx, hc, target, 0)
		tch <- res{p: p}
	}()
	eURL := s.egressURL
	if eURL == "" {
		eURL = egressURL
	}
	go func() { p, b := probeURL(ctx, hc, eURL, 64<<10); ech <- res{p, b} }()
	if t := <-tch; target != "" {
		out["target"] = t.p
	}
	e := <-ech
	eg := egressResult{probeResult: e.p}
	if e.p.Error == "" && len(e.b) > 0 {
		var info struct {
			IP, Country, Region, Org string
		}
		if json.Unmarshal(e.b, &info) == nil {
			eg.Country, eg.Region, eg.Org, eg.IP = info.Country, info.Region, info.Org, maskIP(info.IP)
		}
	}
	out["egress"] = eg
	s.audit(r, roleAdmin, "account.proxy_test", name, map[string]any{"route": route, "kind": which}, true)
	writeJSON(w, http.StatusOK, out)
}

func maskIP(ip string) string {
	if i := strings.LastIndexAny(ip, ".:"); i > 0 {
		return ip[:i+1] + "*"
	}
	return ip
}

// probeURL GETs rawURL and reports status, latency, the connected address and,
// on failure, the phase the request was stuck in.
func probeURL(ctx context.Context, hc *http.Client, rawURL string, keep int64) (probeResult, []byte) {
	out := probeResult{URL: rawURL}
	phase, remote := "建连", ""
	trace := &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { phase = "DNS 解析" },
		ConnectStart:      func(_, addr string) { phase, remote = "TCP 连接", addr },
		TLSHandshakeStart: func() { phase = "TLS 握手" },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { phase = "等待响应" },
		GotConn: func(i httptrace.GotConnInfo) {
			if i.Conn != nil {
				remote = i.Conn.RemoteAddr().String()
			}
		},
		WroteRequest:         func(httptrace.WroteRequestInfo) { phase = "等待响应" },
		GotFirstResponseByte: func() { phase = "读取响应" },
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, rawURL, nil)
	if err != nil {
		out.Error = err.Error()
		return out, nil
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (MusicNest connectivity check)")
	req.Header.Set("Accept", "application/json, text/html;q=0.9")
	start := time.Now()
	resp, err := hc.Do(req)
	out.Millis = time.Since(start).Milliseconds()
	out.Remote = remote
	if err != nil {
		out.Error, out.StuckAt = sanitizeUpstreamText(err.Error()), phase
		return out, nil
	}
	defer resp.Body.Close()
	out.Status = resp.StatusCode
	var body []byte
	if keep > 0 {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, keep))
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 256<<10))
	}
	return out, body
}
