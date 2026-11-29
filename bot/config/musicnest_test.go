package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTempINI writes content to a fresh config.ini in a temp dir and chdirs
// there so relative CacheDir/LibraryDir defaults resolve inside the sandbox.
func writeTempINI(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Chdir(dir)
	return path
}

func TestValidateTokenAndWebListenAddr(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr string
		wantTG  bool
		wantWeb bool
	}{
		{name: "token only", content: "BOT_TOKEN = 123:abc\n", wantTG: true},
		{name: "web only", content: "WebListenAddr = :8080\n", wantWeb: true},
		{name: "both", content: "BOT_TOKEN = 123:abc\nWebListenAddr = 0.0.0.0:8080\n", wantTG: true, wantWeb: true},
		{name: "neither", content: "LogLevel = info\n", wantErr: "bot token is required"},
		{name: "placeholder token with web", content: "BOT_TOKEN = YOUR_BOT_TOKEN\nWebListenAddr = :8080\n", wantWeb: true},
		{name: "placeholder token without web", content: "BOT_TOKEN = YOUR_BOT_TOKEN\n", wantErr: "bot token is required"},
		{name: "bad web addr", content: "WebListenAddr = 8080\n", wantErr: "weblistenaddr must be host:port"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conf, err := Load(writeTempINI(t, tc.content))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if got := conf.TelegramEnabled(); got != tc.wantTG {
				t.Errorf("TelegramEnabled = %v, want %v", got, tc.wantTG)
			}
			if got := conf.WebEnabled(); got != tc.wantWeb {
				t.Errorf("WebEnabled = %v, want %v", got, tc.wantWeb)
			}
		})
	}
}

func TestMusicNestDefaults(t *testing.T) {
	conf, err := Load(writeTempINI(t, "BOT_TOKEN = 123:abc\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	strs := map[string]string{
		"WebListenAddr":     "",
		"AdminPasswordHash": "",
		"ListenerPassword":  "",
		"ListenerAPIKey":    "",
		"OnlinePlayQuality": "high",
		"WebDefaultQuality": "lossless",
		"WebAuthMode":       "all",
		"LibraryDir":        "./music",
	}
	for k, want := range strs {
		if got := conf.GetString(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !conf.GetBool("LibraryWriteLRC") {
		t.Errorf("LibraryWriteLRC default should be true")
	}
	if conf.GetBool("LibraryLRCTranslation") {
		t.Errorf("LibraryLRCTranslation default should be false")
	}
	if got := conf.GetInt("LibraryConcurrency"); got != 2 {
		t.Errorf("LibraryConcurrency = %d, want 2", got)
	}
}

func TestMusicNestEnvOverrides(t *testing.T) {
	// File values must lose to MUSICBOT_* env vars.
	content := strings.Join([]string{
		"WebListenAddr = :9999",
		"OnlinePlayQuality = standard",
		"LibraryDir = ./file-music",
		"LibraryWriteLRC = true",
		"LibraryConcurrency = 7",
		"",
	}, "\n")
	envs := map[string]string{
		"MUSICBOT_WEBLISTENADDR":         ":8080",
		"MUSICBOT_ADMINPASSWORDHASH":     "$2a$10$abcdefghijklmnopqrstuv",
		"MUSICBOT_LISTENERPASSWORD":      "listen",
		"MUSICBOT_LISTENERAPIKEY":        "key123",
		"MUSICBOT_ONLINEPLAYQUALITY":     "lossless",
		"MUSICBOT_WEBDEFAULTQUALITY":     "hires",
		"MUSICBOT_LIBRARYDIR":            "/music",
		"MUSICBOT_LIBRARYWRITELRC":       "false",
		"MUSICBOT_LIBRARYLRCTRANSLATION": "true",
		"MUSICBOT_LIBRARYCONCURRENCY":    "3",
	}
	for k, v := range envs {
		t.Setenv(k, v)
	}
	conf, err := Load(writeTempINI(t, content))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for key := range map[string]struct{}{"WebListenAddr": {}, "AdminPasswordHash": {}, "ListenerPassword": {}, "ListenerAPIKey": {}, "OnlinePlayQuality": {}, "WebDefaultQuality": {}, "LibraryDir": {}} {
		if got, want := conf.GetString(key), envs[EnvName(key)]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if conf.GetBool("LibraryWriteLRC") {
		t.Errorf("LibraryWriteLRC should be overridden to false")
	}
	if !conf.GetBool("LibraryLRCTranslation") {
		t.Errorf("LibraryLRCTranslation should be overridden to true")
	}
	if got := conf.GetInt("LibraryConcurrency"); got != 3 {
		t.Errorf("LibraryConcurrency = %d, want 3", got)
	}
	if conf.TelegramEnabled() {
		t.Errorf("no BOT_TOKEN: Telegram must be disabled")
	}
}

func TestEnvOverrideEnablesWebWithoutToken(t *testing.T) {
	t.Setenv("MUSICBOT_WEBLISTENADDR", ":8080")
	if _, err := Load(writeTempINI(t, "LogLevel = info\n")); err != nil {
		t.Fatalf("env-enabled web should satisfy validation without token: %v", err)
	}
}

func TestEnvOverrideEmptyClearsFileValue(t *testing.T) {
	t.Setenv("MUSICBOT_WEBLISTENADDR", "")
	conf, err := Load(writeTempINI(t, "BOT_TOKEN = 123:abc\nWebListenAddr = :8080\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if conf.WebEnabled() {
		t.Errorf("empty MUSICBOT_WEBLISTENADDR should disable web")
	}
}

func TestLibraryDirInsideCacheDirRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr bool
	}{
		{name: "nested", content: "CacheDir = ./cache\nLibraryDir = ./cache/music\n", wantErr: true},
		{name: "same dir", content: "CacheDir = ./cache\nLibraryDir = ./cache/\n", wantErr: true},
		{name: "dotdot back inside", content: "CacheDir = ./cache\nLibraryDir = ./other/../cache/lib\n", wantErr: true},
		{name: "default cache dir", content: "LibraryDir = ./cache/x\n", wantErr: true},
		{name: "sibling with prefix", content: "CacheDir = ./cache\nLibraryDir = ./cache-music\n"},
		{name: "cache inside library", content: "CacheDir = ./music/.cache\nLibraryDir = ./music\n"},
		{name: "defaults", content: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeTempINI(t, "BOT_TOKEN = 123:abc\n"+tc.content))
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "must not be inside cachedir") {
					t.Fatalf("want LibraryDir-inside-CacheDir error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v", err)
			}
		})
	}
}

func TestLibraryDirInsideSymlinkedCacheDirRejected(t *testing.T) {
	path := writeTempINI(t, "")
	dir := filepath.Dir(path)
	real := filepath.Join(dir, "realcache")
	if err := os.MkdirAll(filepath.Join(real, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	content := "BOT_TOKEN = 123:abc\nCacheDir = ./realcache\nLibraryDir = ./link/lib\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "must not be inside cachedir") {
		t.Fatalf("want rejection through symlink, got %v", err)
	}
}

func TestQualityAndConcurrencyValidation(t *testing.T) {
	cases := map[string]string{
		"OnlinePlayQuality = ultra\n": "onlineplayquality must be one of",
		"WebDefaultQuality = atmos\n": "webdefaultquality must be one of",
		"LibraryConcurrency = 0\n":    "libraryconcurrency must be greater than 0",
		"WebAuthMode = open\n":        "webauthmode must be",
	}
	for content, want := range cases {
		_, err := Load(writeTempINI(t, "BOT_TOKEN = 123:abc\n"+content))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want error %q, got %v", content, want, err)
		}
	}
}

func TestPlatformEnvOverrides(t *testing.T) {
	t.Setenv("MUSICBOT_WEBLISTENADDR", ":8080")
	t.Setenv("MUSICBOT_DEFAULTPLATFORM", "kuwo")
	t.Setenv("MUSICBOT_SEARCHFALLBACKPLATFORM", " kuwo ")
	conf, err := Load(writeTempINI(t, "DefaultPlatform = netease\nSearchFallbackPlatform = netease\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := conf.GetString("DefaultPlatform"); got != "kuwo" {
		t.Errorf("DefaultPlatform = %q, want kuwo", got)
	}
	if got := conf.GetString("SearchFallbackPlatform"); got != "kuwo" {
		t.Errorf("SearchFallbackPlatform = %q, want kuwo", got)
	}
	if !IsEnvOverridden("DefaultPlatform") {
		t.Error("DefaultPlatform should report env-locked")
	}
}

func TestPlatformEnvOverrideEmptyIsIgnored(t *testing.T) {
	t.Setenv("MUSICBOT_WEBLISTENADDR", ":8080")
	t.Setenv("MUSICBOT_DEFAULTPLATFORM", "")
	conf, err := Load(writeTempINI(t, "DefaultPlatform = qqmusic\n"))
	if err != nil {
		t.Fatalf("empty override must not break validation: %v", err)
	}
	if got := conf.GetString("DefaultPlatform"); got != "qqmusic" {
		t.Errorf("DefaultPlatform = %q, want file value qqmusic", got)
	}
	if IsEnvOverridden("DefaultPlatform") {
		t.Error("ignored empty override must not lock the setting")
	}
}
