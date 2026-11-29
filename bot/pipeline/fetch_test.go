package pipeline

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestFetcherCollapsesConcurrentTrackLookups(t *testing.T) {
	plat := newFakePlatform("netease")
	plat.gate = make(chan struct{})
	manager := newTestManager(plat)
	var f Fetcher

	const callers = 8
	var wg sync.WaitGroup
	results := make([]*platform.Track, callers)
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = f.Track(context.Background(), manager, "netease", "7")
		}(i)
	}
	// Let every caller join the in-flight request before releasing it.
	deadline := time.Now().Add(2 * time.Second)
	for plat.trackHits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(plat.gate)
	wg.Wait()

	for i := range callers {
		if errs[i] != nil || results[i] == nil || results[i].ID != "7" {
			t.Fatalf("caller %d: track=%+v err=%v", i, results[i], errs[i])
		}
	}
	if hits := plat.trackHits.Load(); hits != 1 {
		t.Fatalf("GetTrack called %d times, want 1", hits)
	}
}

func TestFetcherDownloadInfoReturnsIndependentCopies(t *testing.T) {
	plat := newFakePlatform("netease")
	plat.info = &platform.DownloadInfo{URL: "https://cdn.example/a.flac", Headers: map[string]string{"Referer": "x"}}
	manager := newTestManager(plat)
	var f Fetcher

	a, err := f.DownloadInfo(context.Background(), manager, "netease", "1", platform.QualityLossless)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.DownloadInfo(context.Background(), manager, "netease", "1", platform.QualityLossless)
	if err != nil {
		t.Fatal(err)
	}
	a.Headers["Referer"] = "mutated"
	if b.Headers["Referer"] != "x" {
		t.Fatalf("headers shared between callers: %v", b.Headers)
	}
}

func TestFetcherErrors(t *testing.T) {
	var f Fetcher
	if _, err := f.Track(context.Background(), nil, "netease", "1"); err == nil {
		t.Fatal("nil manager should error")
	}
	if _, err := (*Fetcher)(nil).DownloadInfo(context.Background(), newTestManager(), "netease", "1", platform.QualityHigh); err == nil {
		t.Fatal("nil fetcher should error")
	}
	if _, err := f.Track(context.Background(), newTestManager(), "missing", "1"); err == nil {
		t.Fatal("unknown platform should error")
	}
	empty := newFakePlatform("empty")
	if _, err := f.DownloadInfo(context.Background(), newTestManager(empty), "empty", "1", platform.QualityHigh); err == nil {
		t.Fatal("nil download info should error")
	}
}
