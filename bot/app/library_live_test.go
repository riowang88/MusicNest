//go:build live

package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	_ "github.com/liuran001/MusicBot-Go/plugins/all"
)

// TestLiveLibraryDownload downloads one real track through App.Library with no
// BOT_TOKEN. Network required; run with:
//
//	MUSICNEST_E2E_DIR=/tmp/e2e go test -tags live -run TestLiveLibraryDownload -v ./bot/app
//
// Optional env: MUSICNEST_E2E_PLATFORM (default netease), MUSICNEST_E2E_TRACK
// (track id; when empty the test searches MUSICNEST_E2E_QUERY and tries the
// results in order), MUSICNEST_E2E_QUALITY (default high).
func TestLiveLibraryDownload(t *testing.T) {
	root := os.Getenv("MUSICNEST_E2E_DIR")
	if root == "" {
		root = t.TempDir()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	plat := envOr("MUSICNEST_E2E_PLATFORM", "netease")
	quality, err := platform.ParseQuality(envOr("MUSICNEST_E2E_QUALITY", "high"))
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(root, "config.ini")
	content := "WebListenAddr = 127.0.0.1:0\n" +
		"EnableRecognize = false\n" +
		"LogLevel = " + envOr("MUSICNEST_E2E_LOGLEVEL", "warn") + "\n" +
		"CacheDir = " + filepath.Join(root, "cache") + "\n" +
		"LibraryDir = " + filepath.Join(root, "music") + "\n" +
		"Database = " + filepath.Join(root, "cache.db") + "\n" +
		"DataDatabase = " + filepath.Join(root, "data.db") + "\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t.Chdir(root)
	a, err := New(ctx, cfgPath, BuildInfo{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() {
		sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = a.Shutdown(sctx)
	}()
	if a.Telegram != nil {
		t.Fatal("expected Web-only mode")
	}
	if err := a.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if a.Library == nil {
		t.Fatal("Library not built")
	}

	ids := []string{os.Getenv("MUSICNEST_E2E_TRACK")}
	if ids[0] == "" {
		query := envOr("MUSICNEST_E2E_QUERY", "陈奕迅 十年")
		results, err := a.PlatformManager.Get(plat).Search(ctx, query, 10)
		if err != nil {
			t.Fatalf("search: %v", err)
		}
		ids = ids[:0]
		for _, r := range results {
			ids = append(ids, r.ID)
		}
	}
	ch, unsub := a.Library.Subscribe(256)
	defer unsub()
	for _, id := range ids {
		job, err := a.Library.Enqueue(ctx, library.Request{Platform: plat, TrackID: id, Quality: quality})
		if err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		var last library.Event
		for ev := range ch {
			if ev.JobID != job.ID {
				continue
			}
			if ev.State != library.JobRunning || ev.Written == 0 || (ev.Total > 0 && ev.Written == ev.Total) {
				fmt.Printf("event: job=%d state=%s written=%d total=%d outcome=%s err=%q path=%q\n", ev.JobID, ev.State, ev.Written, ev.Total, ev.Outcome, ev.Error, ev.Path)
			}
			if ev.State.Terminal() {
				last = ev
				break
			}
		}
		if last.State != library.JobCompleted {
			t.Logf("track %s failed: %s", id, last.Error)
			continue
		}
		row, err := a.DB.GetLibraryTrackByID(ctx, last.LibraryTrackID)
		if err != nil || row == nil {
			t.Fatalf("row: %v", err)
		}
		fmt.Printf("library row: %+v\n", *row)
		fmt.Printf("E2E_AUDIO=%s\n", filepath.Join(a.Library.Dir(), row.RelPath))
		fmt.Printf("E2E_LIBRARY=%s\n", a.Library.Dir())
		if row.CoverRelPath == "" {
			t.Errorf("no cover.jpg written")
		}
		if row.LyricsRelPath == "" {
			t.Errorf("no .lrc written")
		}
		return
	}
	t.Fatalf("no candidate of %s could be downloaded: %s", plat, strings.Join(ids, ","))
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
