package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

type settingSpec struct {
	Key             string
	Type            string // "enum" | "platform" | "bool" | "int"
	Options         []string
	Min, Max        int
	RestartRequired bool
}

var qualityOptions = []string{"standard", "high", "lossless", "hires"}

// editableSettings is the safe subset the Web UI may change. Secrets, listen
// addresses and paths are deliberately absent.
var editableSettings = []settingSpec{
	{Key: "WebAuthMode", Type: "enum", Options: []string{authModeAll, authModeAdmin}},
	{Key: "DefaultPlatform", Type: "platform"},
	{Key: "SearchFallbackPlatform", Type: "platform"},
	{Key: "OnlinePlayQuality", Type: "enum", Options: qualityOptions},
	{Key: "WebDefaultQuality", Type: "enum", Options: qualityOptions},
	{Key: "LibraryWriteLRC", Type: "bool"},
	{Key: "LibraryLRCTranslation", Type: "bool"},
	{Key: "LibraryConcurrency", Type: "int", Min: 1, Max: 16, RestartRequired: true},
}

func findSetting(key string) (settingSpec, bool) {
	for _, s := range editableSettings {
		if s.Key == key {
			return s, true
		}
	}
	return settingSpec{}, false
}

func (s *Server) settingsSnapshot() map[string]any {
	values := map[string]any{}
	meta := map[string]any{}
	var platforms []string
	if s.opts.Platforms != nil {
		platforms = s.opts.Platforms.List()
		sort.Strings(platforms)
	}
	for _, spec := range editableSettings {
		m := map[string]any{
			"type":             spec.Type,
			"env_locked":       s.opts.EnvLocked(spec.Key),
			"restart_required": spec.RestartRequired,
		}
		switch spec.Type {
		case "bool":
			values[spec.Key] = s.opts.Config.GetBool(spec.Key)
		case "int":
			values[spec.Key] = s.opts.Config.GetInt(spec.Key)
			m["min"], m["max"] = spec.Min, spec.Max
		case "enum":
			values[spec.Key] = strings.ToLower(s.cfgString(spec.Key))
			m["options"] = spec.Options
		case "platform":
			values[spec.Key] = s.cfgString(spec.Key)
			m["type"] = "enum"
			m["options"] = platforms
		}
		meta[spec.Key] = m
	}
	return map[string]any{
		"values": values,
		"meta":   meta,
		"readonly": map[string]any{
			"web_listen_addr":       s.cfgString("WebListenAddr"),
			"library_dir":           s.cfgString("LibraryDir"),
			"telegram_enabled":      s.opts.TelegramEnabled,
			"admin_password_set":    s.cfgString("AdminPasswordHash") != "",
			"listener_password_set": s.cfgString("ListenerPassword") != "",
			"listener_api_key":      maskSecret("", s.cfgString("ListenerAPIKey")),
		},
	}
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.settingsSnapshot())
}

type settingsPatch struct {
	Values map[string]json.RawMessage `json:"values"`
}

func (s *Server) handleSettingsPatch(w http.ResponseWriter, r *http.Request) {
	var req settingsPatch
	if err := decodeJSON(r, &req); err != nil || len(req.Values) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {\"values\": {\"Key\": value}}")
		return
	}
	pairs := make(map[string]string, len(req.Values))
	keys := make([]string, 0, len(req.Values))
	for k := range req.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		spec, ok := findSetting(key)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "setting is not editable: "+key)
			return
		}
		if s.opts.EnvLocked(key) {
			writeError(w, http.StatusConflict, "setting_env_locked", key+" is set by environment variable "+envNameHint(key))
			return
		}
		value, err := s.validateSetting(spec, req.Values[key])
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", key+": "+err.Error())
			return
		}
		pairs[key] = value
	}
	if err := s.opts.Config.SetGlobalKeys(pairs); err != nil {
		s.audit(r, roleAdmin, "settings.update", strings.Join(keys, ","), map[string]any{"error": err.Error()}, false)
		writeError(w, http.StatusInternalServerError, "internal", "persist settings: "+err.Error())
		return
	}
	s.audit(r, roleAdmin, "settings.update", strings.Join(keys, ","), pairs, true)
	writeJSON(w, http.StatusOK, s.settingsSnapshot())
}

func envNameHint(key string) string { return "MUSICBOT_" + strings.ToUpper(key) }

func (s *Server) validateSetting(spec settingSpec, raw json.RawMessage) (string, error) {
	switch spec.Type {
	case "bool":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return "", fmt.Errorf("must be a boolean")
		}
		return strconv.FormatBool(b), nil
	case "int":
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return "", fmt.Errorf("must be an integer")
		}
		if n < spec.Min || n > spec.Max {
			return "", fmt.Errorf("must be between %d and %d", spec.Min, spec.Max)
		}
		return strconv.Itoa(n), nil
	case "enum":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", fmt.Errorf("must be a string")
		}
		v = strings.ToLower(strings.TrimSpace(v))
		for _, o := range spec.Options {
			if o == v {
				return v, nil
			}
		}
		return "", fmt.Errorf("must be one of %s", strings.Join(spec.Options, "/"))
	case "platform":
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", fmt.Errorf("must be a string")
		}
		name, ok := s.resolvePlatformName(v)
		if !ok {
			return "", fmt.Errorf("unknown platform %q", v)
		}
		return name, nil
	}
	return "", fmt.Errorf("unsupported setting type")
}
