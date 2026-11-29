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
