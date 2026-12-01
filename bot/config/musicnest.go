package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
)

// EnvPrefix is the prefix for environment variables that override MusicNest
// config keys, e.g. MUSICBOT_WEBLISTENADDR overrides WebListenAddr.
const EnvPrefix = "MUSICBOT_"

// botTokenPlaceholder is the value shipped in config_example.ini. A config
// generated from the template on first start must not count as a real token,
// otherwise a Web-only deployment would try to log in to Telegram with it.
const botTokenPlaceholder = "YOUR_BOT_TOKEN"

// envOverridableKeys lists the keys that can be overridden by a MUSICBOT_*
// environment variable. Unlike viper's AutomaticEnv (MUSIC163BOT_* prefix,
// which only fills keys absent from the INI file), these overrides win over
// the config file so a container can be configured entirely from compose.
var envOverridableKeys = []string{
	"WebListenAddr",
	"AdminPasswordHash",
	"ListenerPassword",
	"ListenerAPIKey",
	"WebAuthMode",
	"WebTrustedProxies",
	"OnlinePlayQuality",
	"WebDefaultQuality",
	"LibraryDir",
	"LibraryWriteLRC",
	"LibraryLRCTranslation",
	"LibraryConcurrency",
	"DefaultPlatform",
	"SearchFallbackPlatform",
	"AIProvider",
	"AIBaseURL",
	"AIAPIKey",
	"AIModel",
	"AIProxy",
}

// envSkipEmptyKeys must not be blank (Validate rejects them), so an empty
// MUSICBOT_* value for them is ignored instead of clearing the file value.
var envSkipEmptyKeys = map[string]struct{}{
	"DefaultPlatform":        {},
	"SearchFallbackPlatform": {},
}

// validQualityNames mirrors the selectable tiers of platform.ParseQuality.
// Atmos is a separate resource type, not a default tier, so it is excluded.
var validQualityNames = map[string]struct{}{
	"standard": {},
	"high":     {},
	"lossless": {},
	"hires":    {},
}

// WebAuthMode values. WebAuthAll requires a login for every page and API;
// WebAuthAdmin lets anyone who can reach the server use the listener features
// (search, play, download, playlists) and only asks for the admin password
// on admin pages.
const (
	WebAuthAll   = "all"
	WebAuthAdmin = "admin"
)

// EnvName returns the environment variable that overrides key.
func EnvName(key string) string {
	return EnvPrefix + strings.ToUpper(key)
}

// applyEnvOverrides copies set MUSICBOT_* variables over file values. A
// variable that is present but empty is applied too, so it can clear a value
// set in the file (e.g. MUSICBOT_WEBLISTENADDR= disables the Web server).
func applyEnvOverrides(v *viper.Viper) {
	for _, key := range envOverridableKeys {
		if value, ok := os.LookupEnv(EnvName(key)); ok {
			value = strings.TrimSpace(value)
			if _, skip := envSkipEmptyKeys[key]; skip && value == "" {
				continue
			}
			v.Set(key, value)
		}
	}
}

// TelegramEnabled reports whether a usable Telegram bot token is configured.
// When false the app runs in Web/API-only mode.
func (c *Config) TelegramEnabled() bool {
	if c == nil || c.v == nil {
		return false
	}
	token := strings.TrimSpace(c.GetString("BOT_TOKEN"))
	return token != "" && token != botTokenPlaceholder
}

// WebEnabled reports whether the Web/API listener is configured.
func (c *Config) WebEnabled() bool {
	if c == nil || c.v == nil {
		return false
	}
	return strings.TrimSpace(c.GetString("WebListenAddr")) != ""
}

func (c *Config) validateMusicNest() error {
	if addr := strings.TrimSpace(c.GetString("WebListenAddr")); addr != "" {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return fmt.Errorf("weblistenaddr must be host:port (e.g. :8080), got %q: %w", addr, err)
		}
	}

	switch mode := strings.ToLower(strings.TrimSpace(c.GetString("WebAuthMode"))); mode {
	case WebAuthAll, WebAuthAdmin:
	default:
		return fmt.Errorf("webauthmode must be %q or %q, got %q", WebAuthAll, WebAuthAdmin, c.GetString("WebAuthMode"))
	}

	for _, key := range []string{"OnlinePlayQuality", "WebDefaultQuality"} {
		q := strings.ToLower(strings.TrimSpace(c.GetString(key)))
		if _, ok := validQualityNames[q]; !ok {
			return fmt.Errorf("%s must be one of standard/high/lossless/hires, got %q", strings.ToLower(key), c.GetString(key))
		}
	}

	if c.GetInt("LibraryConcurrency") <= 0 {
		return fmt.Errorf("libraryconcurrency must be greater than 0")
	}

	libraryDir := strings.TrimSpace(c.GetString("LibraryDir"))
	if libraryDir == "" {
		return fmt.Errorf("librarydir cannot be empty")
	}
	cacheDir := strings.TrimSpace(c.GetString("CacheDir"))
	if cacheDir == "" {
		cacheDir = "./cache"
	}
	inside, err := pathWithin(libraryDir, cacheDir)
	if err != nil {
		return fmt.Errorf("check librarydir: %w", err)
	}
	if inside {
		return fmt.Errorf("librarydir %q must not be inside cachedir %q: cache cleanup deletes everything under CacheDir", libraryDir, cacheDir)
	}
	return nil
}

// pathWithin reports whether child equals parent or lies beneath it. Both are
// made absolute and, where they exist, symlink-resolved so "./cache/../cache/x"
// or a symlinked cache directory cannot slip past the check.
func pathWithin(child, parent string) (bool, error) {
	c, err := canonicalPath(child)
	if err != nil {
		return false, err
	}
	p, err := canonicalPath(parent)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(p, c)
	if err != nil {
		return false, nil
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))), nil
}

// canonicalPath returns an absolute, cleaned path with symlinks resolved for
// the longest existing prefix (the leaf may not exist yet on first start).
func canonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	existing := abs
	var rest []string
	for {
		if resolved, err := filepath.EvalSymlinks(existing); err == nil {
			parts := append([]string{resolved}, rest...)
			return filepath.Join(parts...), nil
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return abs, nil
		}
		rest = append([]string{filepath.Base(existing)}, rest...)
		existing = parent
	}
}
