package library

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"gorm.io/gorm/logger"
)

// fakePlatform is a network-free platform.Platform.
type fakePlatform struct {
	name    string
	search  bool
	results []platform.Track
	tracks  map[string]*platform.Track
	albums  map[string]*platform.Album
	lyrics  *platform.Lyrics
	// offered maps requested quality -> quality actually offered; identity when absent.
	offered map[platform.Quality]platform.Quality
	format  map[platform.Quality]string

	searchHits atomic.Int64
	infoHits   atomic.Int64
}

func (p *fakePlatform) Name() string              { return p.name }
func (p *fakePlatform) SupportsDownload() bool    { return true }
func (p *fakePlatform) SupportsSearch() bool      { return p.search }
func (p *fakePlatform) SupportsLyrics() bool      { return p.lyrics != nil }
func (p *fakePlatform) SupportsRecognition() bool { return false }
func (p *fakePlatform) Capabilities() platform.Capabilities {
	return platform.Capabilities{Download: true, Search: p.search, Lyrics: p.lyrics != nil}
}

func (p *fakePlatform) GetDownloadInfo(ctx context.Context, trackID string, q platform.Quality) (*platform.DownloadInfo, error) {
	p.infoHits.Add(1)
	if off, ok := p.offered[q]; ok {
		q = off
	}
	format := "mp3"
	if f, ok := p.format[q]; ok {
		format = f
	}
	return &platform.DownloadInfo{URL: "https://cdn.example/" + trackID, Format: format, Quality: q, Bitrate: q.Bitrate()}, nil
}

func (p *fakePlatform) Search(ctx context.Context, query string, limit int) ([]platform.Track, error) {
	p.searchHits.Add(1)
	return p.results, nil
}

func (p *fakePlatform) GetLyrics(ctx context.Context, trackID string) (*platform.Lyrics, error) {
	if p.lyrics == nil {
		return nil, platform.ErrUnsupported
	}
	return p.lyrics, nil
}

func (p *fakePlatform) RecognizeAudio(ctx context.Context, r io.Reader) (*platform.Track, error) {
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) GetTrack(ctx context.Context, trackID string) (*platform.Track, error) {
	if t, ok := p.tracks[trackID]; ok {
		c := *t
		return &c, nil
	}
	return nil, platform.ErrNotFound
}

func (p *fakePlatform) GetArtist(ctx context.Context, id string) (*platform.Artist, error) {
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) GetAlbum(ctx context.Context, id string) (*platform.Album, error) {
	if a, ok := p.albums[id]; ok {
		return a, nil
	}
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) GetPlaylist(ctx context.Context, id string) (*platform.Playlist, error) {
	return nil, platform.ErrUnsupported
}

func newTestStore(t *testing.T) *db.Repository {
	t.Helper()
	dir := t.TempDir()
	repo, err := db.NewSQLiteRepository(filepath.Join(dir, "cache.db"), filepath.Join(dir, "data.db"), logger.Default.LogMode(logger.Silent))
	if err != nil {
		t.Fatalf("repo: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	return repo
}

// fakePrepare records calls and writes a small file whose content names the
// quality, so tests can tell which rendition is on disk.
type fakePrepare struct {
	mu    sync.Mutex
	calls int
	// tags captures the last tag data after the hook ran.
	tags id3.TagData
	// block, when set, waits until closed or ctx is done.
	block chan struct{}
	err   error
	// progress bytes reported
	total int64
	// steps, when > 0, reports progress in that many equal increments
	// (instead of half + full).
	steps int
}

func (f *fakePrepare) fn(dir string) prepareFunc {
	return func(ctx context.Context, cacheDir string, plat platform.Platform, track *platform.Track, trackID string, info *platform.DownloadInfo, songInfo *botpkg.SongInfo, progress pipeline.ProgressFunc, hook func(*platform.Track, *id3.TagData)) (string, []string, error) {
		f.mu.Lock()
		f.calls++
		block, ferr, total, steps := f.block, f.err, f.total, f.steps
		f.mu.Unlock()
		if block != nil {
			select {
			case <-block:
			case <-ctx.Done():
				return "", nil, ctx.Err()
			}
		}
		if ferr != nil {
			return "", nil, ferr
		}
		if progress != nil && total > 0 && steps > 0 {
			for i := 1; i <= steps; i++ {
				progress(total*int64(i)/int64(steps), total)
			}
		} else if progress != nil && total > 0 {
			progress(total/2, total)
			progress(total, total)
		}
		tags := &id3.TagData{Title: track.Title}
		if hook != nil {
			hook(track, tags)
		}
		f.mu.Lock()
		f.tags = *tags
		f.mu.Unlock()
		if cacheDir == "" {
			cacheDir = dir
		}
		path := filepath.Join(cacheDir, time.Now().Format("150405.000000000")+"."+info.Format)
		if err := os.WriteFile(path, []byte("audio:"+info.Quality.String()), 0o644); err != nil {
			return "", nil, err
		}
		songInfo.FileExt = info.Format
		songInfo.Quality = info.Quality.String()
		songInfo.Duration = int(track.Duration / time.Second)
		return path, []string{path}, nil
	}
}

func (f *fakePrepare) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.NRGBA{R: 255, A: 128})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type testEnv struct {
	svc     *Service
	store   *db.Repository
	src     *fakePlatform
	prep    *fakePrepare
	manager *platform.DefaultManager
}

func newTestEnv(t *testing.T, platforms ...*fakePlatform) *testEnv {
	t.Helper()
	manager := platform.NewManager()
	for _, p := range platforms {
		manager.Register(p)
	}
	store := newTestStore(t)
	svc, err := New(Options{Dir: t.TempDir(), WriteLRC: true, Concurrency: 2, Store: store, Platforms: manager})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.progressGap = 0
	prep := &fakePrepare{}
	svc.prepare = prep.fn(svc.incoming)
	cover := pngBytes(t)
	svc.fetchFile = func(ctx context.Context, url, dest string) error {
		if url == "" {
			return errors.New("no url")
		}
		return os.WriteFile(dest, cover, 0o644)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Close(ctx)
	})
	return &testEnv{svc: svc, store: store, src: platforms[0], prep: prep, manager: manager}
}

func sampleTrack(platformName, id string) *platform.Track {
	return &platform.Track{
		ID:       id,
		Platform: platformName,
		Title:    "Song: One?",
		Artists:  []platform.Artist{{Name: "Alice"}, {Name: "Bob"}},
		Album: &platform.Album{
			ID:       "al1",
			Title:    "First Album",
			Artists:  []platform.Artist{{Name: "Alice"}},
			CoverURL: "https://img.example/cover.png",
			Year:     2020,
		},
		Duration:    200 * time.Second,
		TrackNumber: 3,
		DiscNumber:  1,
	}
}
