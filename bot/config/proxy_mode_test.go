package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProxyModeAndDownloadProxy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.ini")
	content := `WebListenAddr = 127.0.0.1:0
ApiProxyEnabled = true
ApiProxyType = http
ApiProxyHost = global.example
ApiProxyPort = 8080
DownloadProxy = http://dl.example:3128

[plugins.legacy]
api_proxy_enabled = false

[plugins.globalmode]
proxy_mode = global
api_proxy_enabled = true
api_proxy_host = ignored.example
api_proxy_port = 1

[plugins.directmode]
proxy_mode = direct

[plugins.custommode]
proxy_mode = custom
api_proxy_type = socks5
api_proxy_host = 192.168.31.18
api_proxy_port = 7777
api_proxy_auth = user:pa ss
download_proxy = api

[plugins.dldirect]
download_proxy = direct

[plugins.dlurl]
download_proxy = socks5://10.0.0.1:1080
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ResolveAPIProxyConfig("legacy"); got.Enabled {
		t.Errorf("legacy override lost: %+v", got)
	}
	if got := c.ResolveAPIProxyConfig("globalmode"); got.Host != "global.example" || got.Port != 8080 {
		t.Errorf("global mode = %+v", got)
	}
	if got := c.ResolveAPIProxyConfig("directmode"); got.EnabledAndReady() {
		t.Errorf("direct mode = %+v", got)
	}
	if got := c.ResolveAPIProxyConfig("custommode"); got.Type != "socks5" || got.Host != "192.168.31.18" || got.Port != 7777 || got.Auth != "user:pa ss" {
		t.Errorf("custom mode = %+v", got)
	}
	if got := c.ResolveAPIProxyConfig("unknown"); got.Host != "global.example" {
		t.Errorf("unknown plugin = %+v", got)
	}

	if got := c.ResolveDownloadProxy("unknown"); got != "http://dl.example:3128" {
		t.Errorf("download default = %q", got)
	}
	if got := c.ResolveDownloadProxy("dldirect"); got != "" {
		t.Errorf("download direct = %q", got)
	}
	if got := c.ResolveDownloadProxy("dlurl"); got != "socks5://10.0.0.1:1080" {
		t.Errorf("download url = %q", got)
	}
	if got := c.ResolveDownloadProxy("custommode"); got != "socks5://user:pa%20ss@192.168.31.18:7777" {
		t.Errorf("download api = %q", got)
	}

	// Persisting a mode switch takes effect immediately.
	if err := c.PersistPluginConfig("legacy", map[string]string{"proxy_mode": "global"}); err != nil {
		t.Fatal(err)
	}
	if got := c.ResolveAPIProxyConfig("legacy"); got.Host != "global.example" {
		t.Errorf("after persist = %+v", got)
	}
}
