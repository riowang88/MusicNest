package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpsertGlobalINIKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.ini")
	orig := "# header\nBOT_TOKEN = x\n#OnlinePlayQuality = high\nDefaultPlatform = netease\n\n[plugins.netease]\nmusic_u = abc\nOnlinePlayQuality = keep\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := upsertGlobalINIKeys(path, map[string]string{"DefaultPlatform": "kuwo", "OnlinePlayQuality": "lossless"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := "# header\nBOT_TOKEN = x\n#OnlinePlayQuality = high\nDefaultPlatform = kuwo\nOnlinePlayQuality = lossless\n\n[plugins.netease]\nmusic_u = abc\nOnlinePlayQuality = keep\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// Second write replaces in place, no growth.
	if err := upsertGlobalINIKeys(path, map[string]string{"OnlinePlayQuality": "hires"}); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path)
	want = "# header\nBOT_TOKEN = x\n#OnlinePlayQuality = high\nDefaultPlatform = kuwo\nOnlinePlayQuality = hires\n\n[plugins.netease]\nmusic_u = abc\nOnlinePlayQuality = keep\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestUpsertGlobalINIKeysSkipsSectionIntroComment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.ini")
	orig := "BOT_TOKEN = x\n\n# PluginScriptDir = ./p\n\n# netease plugin\n[plugins.netease]\nmusic_u =\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := upsertGlobalINIKeys(path, map[string]string{"OnlinePlayQuality": "lossless"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := "BOT_TOKEN = x\n\n# PluginScriptDir = ./p\nOnlinePlayQuality = lossless\n\n# netease plugin\n[plugins.netease]\nmusic_u =\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// Brand-new file with no sections.
	path2 := filepath.Join(t.TempDir(), "n.ini")
	if err := upsertGlobalINIKeys(path2, map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path2); string(got) != "A = 1\n" {
		t.Fatalf("new file: %q", got)
	}
}
