package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestWebOnlyModeStartsAndShutsDownWithoutTelegram covers Phase 5: with no
// BOT_TOKEN but WebListenAddr set, the app must build, start and shut down
// without creating a Telegram client or touching it anywhere.
func TestWebOnlyModeStartsAndShutsDownWithoutTelegram(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cfgPath := filepath.Join(dir, "config.ini")
	content := "WebListenAddr = 127.0.0.1:0\n" +
		"EnableRecognize = false\n" +
		"LogLevel = error\n" +
		"CacheDir = " + filepath.Join(dir, "cache") + "\n" +
		"LibraryDir = " + filepath.Join(dir, "music") + "\n" +
		"Database = " + filepath.Join(dir, "cache.db") + "\n" +
		"DataDatabase = " + filepath.Join(dir, "data.db") + "\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	before := runtime.NumGoroutine()
	a, err := New(ctx, cfgPath, BuildInfo{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.Telegram != nil {
		t.Fatalf("Telegram must be nil without BOT_TOKEN")
	}
	if err := a.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if a.botHandler != nil {
		t.Fatalf("no Telegram handler should be started")
	}
	// Telegram-only helpers must be safe no-ops.
	a.dropStaleBacklog(ctx)
	a.registerLocalizedCommands(ctx, false)
	a.repushProfile(ctx, "zh")

	cancel()
	shutdownCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := a.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// No Telegram goroutines (long polling, send queue) should linger.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+2 {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutines leaked: before=%d after=%d\n%s", before, n, buf[:runtime.Stack(buf, true)])
	}
}
