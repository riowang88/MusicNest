package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestWebOnlyModeBuildsLibrary checks that without BOT_TOKEN the download/tag
// services and the library service exist after Start and are released by
// Shutdown.
func TestWebOnlyModeBuildsLibrary(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	musicDir := filepath.Join(dir, "music")
	cfgPath := filepath.Join(dir, "config.ini")
	content := "WebListenAddr = 127.0.0.1:0\n" +
		"EnableRecognize = false\n" +
		"LogLevel = error\n" +
		"CacheDir = " + filepath.Join(dir, "cache") + "\n" +
		"LibraryDir = " + musicDir + "\n" +
		"LibraryConcurrency = 3\n" +
		"Database = " + filepath.Join(dir, "cache.db") + "\n" +
		"DataDatabase = " + filepath.Join(dir, "data.db") + "\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := New(ctx, cfgPath, BuildInfo{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if a.downloadService == nil || a.id3Service == nil {
		t.Fatal("download/id3 services must exist in Web-only mode")
	}
	if a.Library == nil {
		t.Fatal("Library must exist in Web-only mode")
	}
	if got, _ := filepath.EvalSymlinks(a.Library.Dir()); got != mustEval(t, musicDir) {
		t.Fatalf("Library.Dir = %q, want %q", a.Library.Dir(), musicDir)
	}
	jobs, err := a.Library.Jobs(ctx, nil, 10)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("Jobs = %v, %v", jobs, err)
	}
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := a.Shutdown(sctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if a.Library != nil {
		t.Fatal("Shutdown must release Library")
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	got, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
