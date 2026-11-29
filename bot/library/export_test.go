package library

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestExportLeavesLibraryUntouched(t *testing.T) {
	src := &fakePlatform{
		name:   "netease",
		tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello"},
		format: map[platform.Quality]string{platform.QualityLossless: "flac"},
	}
	env := newTestEnv(t, src)
	ctx := context.Background()
	exportDir := t.TempDir()

	var lastWritten int64
	res, err := env.svc.Export(ctx, Request{Platform: "netease", TrackID: "1", Quality: platform.QualityLossless}, exportDir, func(w, _ int64) { lastWritten = w })
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if res.Ext != "flac" || res.Quality != "lossless" || res.Title != "Song: One?" || res.Artist != "Alice, Bob" || res.Album != "First Album" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if filepath.Dir(res.Path) != exportDir || !strings.HasSuffix(res.Path, ".flac") {
		t.Fatalf("export path %q not in %q", res.Path, exportDir)
	}
	if got := readFile(t, res.Path); got != "audio:lossless" || res.Size != int64(len(got)) {
		t.Fatalf("export content = %q size=%d", got, res.Size)
	}
	_ = lastWritten

	// No library row, and nothing but the empty work dir in LibraryDir.
	if row, err := env.store.GetLibraryTrack(ctx, "netease", "1"); err != nil || row != nil {
		t.Fatalf("library row created: %+v err=%v", row, err)
	}
	var files []string
	_ = filepath.WalkDir(env.svc.Dir(), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if len(files) != 0 {
		t.Fatalf("files written to LibraryDir: %v", files)
	}
	// Only the finished file stays in the export dir.
	entries, _ := os.ReadDir(exportDir)
	if len(entries) != 1 {
		t.Fatalf("export dir entries = %d, want 1", len(entries))
	}
}

func TestExportUnknownPlatform(t *testing.T) {
	env := newTestEnv(t, &fakePlatform{name: "netease"})
	if _, err := env.svc.Export(context.Background(), Request{Platform: "nope", TrackID: "1"}, t.TempDir(), nil); err == nil {
		t.Fatal("expected error")
	}
}
