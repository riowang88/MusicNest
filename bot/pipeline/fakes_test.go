package pipeline

import (
	"context"
	"io"
	"strings"
	"sync/atomic"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// fakePlatform is a network-free platform.Platform for pipeline tests.
type fakePlatform struct {
	name       string
	search     bool
	results    []platform.Track
	searchHits atomic.Int64
	trackHits  atomic.Int64
	infoHits   atomic.Int64
	// gate, when set, blocks GetTrack/GetDownloadInfo until closed so tests can
	// pile up concurrent callers behind one in-flight request.
	gate    chan struct{}
	urlRule func(string) (string, bool)
	track   *platform.Track
	info    *platform.DownloadInfo
}

func newFakePlatform(name string) *fakePlatform { return &fakePlatform{name: name} }

func (p *fakePlatform) Name() string              { return p.name }
func (p *fakePlatform) SupportsDownload() bool    { return true }
func (p *fakePlatform) SupportsSearch() bool      { return p.search }
func (p *fakePlatform) SupportsLyrics() bool      { return false }
func (p *fakePlatform) SupportsRecognition() bool { return false }
func (p *fakePlatform) Capabilities() platform.Capabilities {
	return platform.Capabilities{Download: true, Search: p.search}
}

func (p *fakePlatform) GetDownloadInfo(ctx context.Context, trackID string, quality platform.Quality) (*platform.DownloadInfo, error) {
	p.infoHits.Add(1)
	if p.gate != nil {
		<-p.gate
	}
	if p.info == nil {
		return nil, nil
	}
	clone := *p.info
	return &clone, nil
}

func (p *fakePlatform) Search(ctx context.Context, query string, limit int) ([]platform.Track, error) {
	p.searchHits.Add(1)
	return p.results, nil
}

func (p *fakePlatform) GetLyrics(ctx context.Context, trackID string) (*platform.Lyrics, error) {
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) RecognizeAudio(ctx context.Context, audioData io.Reader) (*platform.Track, error) {
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) GetTrack(ctx context.Context, trackID string) (*platform.Track, error) {
	p.trackHits.Add(1)
	if p.gate != nil {
		<-p.gate
	}
	if p.track == nil {
		return &platform.Track{ID: trackID, Platform: p.name, Title: "t" + trackID}, nil
	}
	clone := *p.track
	return &clone, nil
}

// MatchURL makes fakePlatform a platform.URLMatcher when urlRule is set.
func (p *fakePlatform) MatchURL(rawURL string) (string, bool) {
	if p.urlRule == nil {
		return "", false
	}
	return p.urlRule(rawURL)
}

// shortLinkTestPlatform additionally declares short-link hosts.
type shortLinkTestPlatform struct {
	*fakePlatform
	hosts []string
}

func (p *shortLinkTestPlatform) ShortLinkHosts() []string { return append([]string(nil), p.hosts...) }

func newTestManager(plats ...platform.Platform) platform.Manager {
	m := platform.NewManager()
	for _, p := range plats {
		m.Register(p)
	}
	return m
}

func hostRule(host, prefix string) func(string) (string, bool) {
	return func(raw string) (string, bool) {
		if strings.Contains(raw, host) {
			if i := strings.LastIndex(raw, prefix); i >= 0 {
				return raw[i+len(prefix):], true
			}
		}
		return "", false
	}
}

func (p *fakePlatform) GetArtist(ctx context.Context, artistID string) (*platform.Artist, error) {
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) GetAlbum(ctx context.Context, albumID string) (*platform.Album, error) {
	return nil, platform.ErrUnsupported
}

func (p *fakePlatform) GetPlaylist(ctx context.Context, playlistID string) (*platform.Playlist, error) {
	return nil, platform.ErrUnsupported
}

// MatchText makes fakePlatform a platform.TextMatcher. DefaultManager.MatchURL
// goes through the registry's URL patterns, so tests drive link matching
// through the text matcher instead.
func (p *fakePlatform) MatchText(text string) (string, bool) {
	return p.MatchURL(text)
}
