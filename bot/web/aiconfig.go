package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/ai"
	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
)

// AI radio configuration keys (top-level INI keys, MUSICBOT_* overridable).
var aiConfigKeys = []string{"AIProvider", "AIBaseURL", "AIAPIKey", "AIModel", "AIProxy"}

const aiTimeout = 90 * time.Second

func (s *Server) aiProvider() string {
	switch p := strings.ToLower(strings.TrimSpace(s.cfgString("AIProvider"))); p {
	case ai.ProviderOpenAI, ai.ProviderAnthropic:
		return p
	}
	return ""
}

// aiHTTPClient honours AIProxy: empty follows the global API proxy, "direct"
// disables it, anything else is a proxy URL.
func (s *Server) aiHTTPClient() (*http.Client, error) {
	raw := strings.TrimSpace(s.cfgString("AIProxy"))
	var pc httpproxy.Config
	switch strings.ToLower(raw) {
	case "":
		pc = s.opts.Config.ResolveAPIProxyConfig("ai")
	case "direct":
	default:
		var err error
		if pc, err = httpproxy.ParseProxyURL(raw); err != nil {
			return nil, err
		}
	}
	client, err := httpproxy.NewHTTPClient(pc, aiTimeout)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return &http.Client{Timeout: aiTimeout}, nil
	}
	// The shared proxy transport caps ResponseHeaderTimeout at 10 s, but a
	// non-streaming completion sends its headers only after the whole answer
	// is generated (often 10–30 s). Rely on the client timeout instead.
	if tr, ok := client.Transport.(*http.Transport); ok {
		tr = tr.Clone()
		tr.ResponseHeaderTimeout = 0
		client = &http.Client{Transport: tr, Timeout: aiTimeout}
	}
	return client, nil
}

// recommender builds the configured AI client; nil, nil means AI is off.
func (s *Server) recommender() (ai.Recommender, error) {
	provider := s.aiProvider()
	if provider == "" {
		return nil, nil
	}
	client, err := s.aiHTTPClient()
	if err != nil {
		return nil, err
	}
	cfg := ai.Config{
		Provider: provider,
		BaseURL:  s.cfgString("AIBaseURL"),
		APIKey:   s.cfgString("AIAPIKey"),
		Model:    s.cfgString("AIModel"),
		HTTP:     client,
	}
	if s.opts.AIFactory != nil {
		return s.opts.AIFactory(cfg)
	}
	return ai.New(cfg)
}

func (s *Server) aiSnapshot() map[string]any {
	locked := map[string]bool{}
	for _, k := range aiConfigKeys {
		locked[k] = s.opts.EnvLocked(k)
	}
	proxy := strings.TrimSpace(s.cfgString("AIProxy"))
	if pc, err := httpproxy.ParseProxyURL(proxy); err == nil && !strings.EqualFold(proxy, "direct") && proxy != "" {
		proxy = pc.URLString() // never echo proxy credentials
	}
	provider := s.aiProvider()
	if provider == "" {
		provider = "off"
	}
	return map[string]any{
		"provider":   provider,
		"base_url":   s.cfgString("AIBaseURL"),
		"model":      s.cfgString("AIModel"),
		"proxy":      proxy,
		"api_key":    maskSecret("AIAPIKey", s.cfgString("AIAPIKey")),
		"env_locked": locked,
		"defaults": map[string]string{
			"openai_base_url": ai.DefaultOpenAIBaseURL,
			"anthropic_model": ai.DefaultAnthropicModel,
		},
	}
}

func (s *Server) handleAIConfigGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.aiSnapshot())
}

type aiConfigRequest struct {
	Provider    *string `json:"provider"`
	BaseURL     *string `json:"base_url"`
	Model       *string `json:"model"`
	Proxy       *string `json:"proxy"`
	APIKey      *string `json:"api_key"` // empty or absent keeps the stored key
	ClearAPIKey bool    `json:"clear_api_key"`
}

func (s *Server) handleAIConfigPut(w http.ResponseWriter, r *http.Request) {
	var req aiConfigRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	pairs := map[string]string{}
	set := func(key string, v *string) {
		if v != nil {
			pairs[key] = strings.TrimSpace(*v)
		}
	}
	if req.Provider != nil {
		p := strings.ToLower(strings.TrimSpace(*req.Provider))
		if p != "off" && p != ai.ProviderOpenAI && p != ai.ProviderAnthropic {
			writeError(w, http.StatusBadRequest, "bad_request", "provider must be off, openai or anthropic")
			return
		}
		pairs["AIProvider"] = p
	}
	set("AIBaseURL", req.BaseURL)
	set("AIModel", req.Model)
	if req.Proxy != nil {
		p := strings.TrimSpace(*req.Proxy)
		if p != "" && !strings.EqualFold(p, "direct") {
			pc, err := httpproxy.ParseProxyURL(p)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "proxy: "+err.Error())
				return
			}
			// Keep stored credentials when the same host is resubmitted without them.
			if old, err := httpproxy.ParseProxyURL(s.cfgString("AIProxy")); err == nil && pc.Auth == "" && old.Address() == pc.Address() {
				pc.Auth = old.Auth
			}
			p = pc.Type + "://"
			if pc.Auth != "" {
				p += pc.Auth + "@"
			}
			p += pc.Address()
		}
		pairs["AIProxy"] = p
	}
	if req.ClearAPIKey {
		pairs["AIAPIKey"] = ""
	} else if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
		pairs["AIAPIKey"] = strings.TrimSpace(*req.APIKey)
	}
	if len(pairs) == 0 {
		writeJSON(w, http.StatusOK, s.aiSnapshot())
		return
	}
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		if s.opts.EnvLocked(k) {
			writeError(w, http.StatusConflict, "setting_env_locked", k+" 由环境变量 "+envNameHint(k)+" 设置，网页修改不会生效")
			return
		}
		keys = append(keys, k)
	}
	if err := s.opts.Config.SetGlobalKeys(pairs); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "persist AI settings: "+err.Error())
		return
	}
	// Audit the key names only: values may hold the API key or proxy password.
	s.audit(r, roleAdmin, "ai.config_update", strings.Join(sortedStrings(keys), ","), nil, true)
	writeJSON(w, http.StatusOK, s.aiSnapshot())
}

func (s *Server) handleAIConfigTest(w http.ResponseWriter, r *http.Request) {
	rec, err := s.recommender()
	if err != nil {
		writeError(w, http.StatusBadRequest, "ai_disabled", err.Error())
		return
	}
	if rec == nil {
		writeError(w, http.StatusConflict, "ai_disabled", "AI 电台未开启")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), aiTimeout)
	defer cancel()
	start := time.Now()
	songs, err := rec.Suggest(ctx, radioSystemPrompt, "测试连接：随便推荐 3 首华语流行歌。")
	elapsed := time.Since(start)
	if err != nil {
		writeError(w, http.StatusBadGateway, "ai_upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "elapsed_ms": elapsed.Milliseconds(), "songs": songs})
}
