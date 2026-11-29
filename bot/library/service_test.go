package library

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestDownloadLayoutCoverLyricsAndRow(t *testing.T) {
	src := &fakePlatform{
		name:   "netease",
		tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")},
		albums: map[string]*platform.Album{"al1": {ID: "al1", TrackCount: 12}},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello\n[00:02.00]world", Translation: "[00:01.00]你好"},
		format: map[platform.Quality]string{platform.QualityLossless: "flac"},
	}
	env := newTestEnv(t, src)
	ctx := context.Background()

	res, err := env.svc.Download(ctx, Request{Platform: "netease", TrackID: "1", Quality: platform.QualityLossless}, nil)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if res.Outcome != OutcomeDownloaded {
		t.Fatalf("outcome = %s", res.Outcome)
	}
	wantRel := "Alice/First Album/03 Song One.flac"
	if res.Track.RelPath != wantRel {
		t.Fatalf("RelPath = %q, want %q", res.Track.RelPath, wantRel)
	}
	if got := readFile(t, filepath.Join(env.svc.Dir(), wantRel)); got != "audio:lossless" {
		t.Fatalf("audio content = %q", got)
	}
	cover := readFile(t, filepath.Join(env.svc.Dir(), "Alice/First Album/cover.jpg"))
	if !bytes.HasPrefix([]byte(cover), []byte{0xFF, 0xD8}) {
		t.Fatal("cover.jpg is not a JPEG (png was not converted)")
	}
	lrc := readFile(t, filepath.Join(env.svc.Dir(), "Alice/First Album/03 Song One.lrc"))
	if !strings.Contains(lrc, "hello") || strings.Contains(lrc, "你好") {
		t.Fatalf("lrc content (translation off) = %q", lrc)
	}
	row := res.Track
	if row.ID == 0 || row.Quality != "lossless" || row.TrackTotal != 12 || row.AlbumArtist != "Alice" || row.Year != 2020 ||
		row.LyricsRelPath != "Alice/First Album/03 Song One.lrc" || row.CoverRelPath != "Alice/First Album/cover.jpg" || row.Format != "flac" {
		t.Fatalf("unexpected row: %+v", row)
	}
	// Tag hook filled TrackTotal from the album lookup.
	if env.prep.tags.TrackTotal != 12 || env.prep.tags.Album != "First Album" {
		t.Fatalf("tags = %+v", env.prep.tags)
	}
	// Incoming dir is cleaned.
	entries, _ := os.ReadDir(filepath.Join(env.svc.Dir(), IncomingDirName))
	if len(entries) != 0 {
		t.Fatalf("incoming not cleaned: %d entries", len(entries))
	}
}

func TestDownloadTranslationLRC(t *testing.T) {
	src := &fakePlatform{
		name:   "netease",
		tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")},
		lyrics: &platform.Lyrics{Plain: "[00:01.00]hello", Translation: "[00:01.00]你好"},
	}
	env := newTestEnv(t, src)
	env.svc.translation = true
	res, err := env.svc.Download(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lrc := readFile(t, filepath.Join(env.svc.Dir(), res.Track.LyricsRelPath))
	if !strings.Contains(lrc, "你好") {
		t.Fatalf("translation missing: %q", lrc)
	}
}

func TestDownloadDedupAndUpgrade(t *testing.T) {
	src := &fakePlatform{
		name:   "netease",
		tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")},
		format: map[platform.Quality]string{platform.QualityLossless: "flac", platform.QualityHiRes: "flac"},
	}
	env := newTestEnv(t, src)
	ctx := context.Background()
	req := func(q platform.Quality) Request { return Request{Platform: "netease", TrackID: "1", Quality: q} }

	first, err := env.svc.Download(ctx, req(platform.QualityHigh), nil)
	if err != nil {
		t.Fatal(err)
	}
	mp3Abs := first.Path

	// Same or lower quality: existing, no download, no download-info call.
	infoBefore := src.infoHits.Load()
	for _, q := range []platform.Quality{platform.QualityHigh, platform.QualityStandard} {
		res, err := env.svc.Download(ctx, req(q), nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Outcome != OutcomeExisting || res.Track.ID != first.Track.ID {
			t.Fatalf("q=%s outcome=%s", q, res.Outcome)
		}
	}
	if env.prep.count() != 1 || src.infoHits.Load() != infoBefore {
		t.Fatalf("dedup still downloaded: prepare=%d info=%d->%d", env.prep.count(), infoBefore, src.infoHits.Load())
	}

	// Higher quality: replaced, same row, old mp3 gone.
	up, err := env.svc.Download(ctx, req(platform.QualityLossless), nil)
	if err != nil {
		t.Fatal(err)
	}
	if up.Outcome != OutcomeUpgraded || up.Track.ID != first.Track.ID || up.Track.Quality != "lossless" {
		t.Fatalf("upgrade result: outcome=%s row=%+v", up.Outcome, up.Track)
	}
	if !strings.HasSuffix(up.Track.RelPath, ".flac") {
		t.Fatalf("RelPath = %q", up.Track.RelPath)
	}
	if _, err := os.Stat(mp3Abs); !os.IsNotExist(err) {
		t.Fatalf("old mp3 still present: %v", err)
	}
	row, _ := env.store.GetLibraryTrack(ctx, "netease", "1")
	if row == nil || row.RelPath != up.Track.RelPath || row.Quality != "lossless" {
		t.Fatalf("db row not updated: %+v", row)
	}

	// Platform only offers lossless when hires is requested: no re-download.
	src.offered = map[platform.Quality]platform.Quality{platform.QualityHiRes: platform.QualityLossless}
	calls := env.prep.count()
	res, err := env.svc.Download(ctx, req(platform.QualityHiRes), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeExisting || env.prep.count() != calls {
		t.Fatalf("offered-quality recheck failed: outcome=%s prepare=%d", res.Outcome, env.prep.count())
	}

	// Same-path upgrade (flac -> flac): file replaced in place.
	src.offered = nil
	res, err = env.svc.Download(ctx, req(platform.QualityHiRes), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeUpgraded || res.Track.RelPath != up.Track.RelPath {
		t.Fatalf("in-place upgrade: %s %q", res.Outcome, res.Track.RelPath)
	}
	if got := readFile(t, res.Path); got != "audio:hires" {
		t.Fatalf("content = %q", got)
	}

	// File deleted behind the library's back: re-download, same row.
	if err := os.Remove(res.Path); err != nil {
		t.Fatal(err)
	}
	res, err = env.svc.Download(ctx, req(platform.QualityStandard), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Track.ID != first.Track.ID || res.Outcome != OutcomeDownloaded {
		t.Fatalf("missing file not re-downloaded: %s id=%d", res.Outcome, res.Track.ID)
	}
}

func TestDownloadPathCollisionAcrossPlatforms(t *testing.T) {
	a := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")}}
	b := &fakePlatform{name: "kuwo", tracks: map[string]*platform.Track{"77": sampleTrack("kuwo", "77")}}
	env := newTestEnv(t, a, b)
	ctx := context.Background()
	r1, err := env.svc.Download(ctx, Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := env.svc.Download(ctx, Request{Platform: "kuwo", TrackID: "77", Quality: platform.QualityHigh}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Track.RelPath == r2.Track.RelPath {
		t.Fatal("second platform overwrote the first file")
	}
	if r2.Track.RelPath != "Alice/First Album/03 Song One (kuwo).mp3" {
		t.Fatalf("collision path = %q", r2.Track.RelPath)
	}
	if _, err := os.Stat(r1.Path); err != nil {
		t.Fatalf("first file gone: %v", err)
	}
}

func TestDownloadCompletesMissingFieldsFromOtherPlatform(t *testing.T) {
	bare := &platform.Track{ID: "5", Platform: "netease", Title: "Lonely", Artists: []platform.Artist{{Name: "Z"}}, Duration: 180 * time.Second}
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"5": bare}}
	other := &fakePlatform{name: "kuwo", search: true, results: []platform.Track{{
		ID: "k5", Platform: "kuwo", Title: "Lonely", Duration: 181 * time.Second, Year: 2015, TrackNumber: 2,
		Album: &platform.Album{Title: "Night", Artists: []platform.Artist{{Name: "Z"}}},
	}}}
	env := newTestEnv(t, src, other)
	res, err := env.svc.Download(context.Background(), Request{Platform: "netease", TrackID: "5", Quality: platform.QualityHigh}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Track.RelPath != "Z/Night/02 Lonely.mp3" || res.Track.Year != 2015 {
		t.Fatalf("completion not applied: %+v", res.Track)
	}
	if !strings.Contains(res.Track.CompletedFrom, "album=kuwo:k5") {
		t.Fatalf("CompletedFrom = %q", res.Track.CompletedFrom)
	}
	if env.prep.tags.Album != "Night" || env.prep.tags.TrackNumber != 2 || env.prep.tags.Year != "2015" {
		t.Fatalf("tags not completed: %+v", env.prep.tags)
	}
}

func TestAbsPathRejectsEscapes(t *testing.T) {
	env := newTestEnv(t, &fakePlatform{name: "netease"})
	for _, bad := range []string{"", ".", "..", "../x", "/etc/passwd", "a/../../x"} {
		if _, err := env.svc.AbsPath(bad); err == nil {
			t.Errorf("AbsPath(%q) accepted", bad)
		}
	}
	if p, err := env.svc.AbsPath("A/B/01 x.mp3"); err != nil || !strings.HasPrefix(p, env.svc.Dir()) {
		t.Fatalf("AbsPath valid: %q %v", p, err)
	}
}

func TestRenderLRCPrefersTimedLines(t *testing.T) {
	untimed := &platform.Lyrics{
		Plain:       "line one\nline two",
		Timestamped: []platform.LyricLine{{Time: 1500 * time.Millisecond, Text: "line one"}, {Time: 3 * time.Second, Text: "line two"}},
	}
	got := RenderLRC(untimed, "kuwo", false)
	if !strings.Contains(got, "[00:01.50]line one") || !strings.Contains(got, "[00:03.00]line two") {
		t.Fatalf("timed lines not used: %q", got)
	}
	timed := &platform.Lyrics{Plain: "[00:02.00]plain wins", Timestamped: []platform.LyricLine{{Time: time.Second, Text: "other"}}}
	if got := RenderLRC(timed, "netease", false); !strings.Contains(got, "plain wins") {
		t.Fatalf("timed Plain should be kept: %q", got)
	}
	if RenderLRC(nil, "x", false) != "" || RenderLRC(&platform.Lyrics{}, "x", false) != "" {
		t.Fatal("empty lyrics should render empty")
	}
}
