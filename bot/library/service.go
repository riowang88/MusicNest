// Package library puts downloaded tracks into the on-disk music library
// (LibraryDir) as <Artist>/<Album>/NN Title.ext with an album cover.jpg and an
// optional sidecar .lrc, keeps one row per source track in the data DB, and
// runs download jobs on a bounded worker pool with an in-process event stream.
//
// It has no HTTP or Telegram dependency; the web layer consumes Subscribe.
package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/lyric"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/worker"
)

// IncomingDirName is the working directory inside LibraryDir. Keeping it on
// the same filesystem as the library makes the final move a rename, which is
// atomic; a separate cache volume (common with Docker) would not be.
const IncomingDirName = ".incoming"

var lrcTimestampPattern = regexp.MustCompile(`\[\d{1,3}:\d{2}`)

// Store is the persistence the library needs; *db.Repository implements it.
type Store interface {
	GetLibraryTrack(ctx context.Context, platformName, trackID string) (*db.LibraryTrackModel, error)
	GetLibraryTrackByID(ctx context.Context, id uint) (*db.LibraryTrackModel, error)
	GetLibraryTrackByPath(ctx context.Context, relPath string) (*db.LibraryTrackModel, error)
	SaveLibraryTrack(ctx context.Context, row *db.LibraryTrackModel) error

	CreateDownloadJob(ctx context.Context, job *db.DownloadJobModel) error
	UpdateDownloadJob(ctx context.Context, job *db.DownloadJobModel) error
	GetDownloadJob(ctx context.Context, id uint) (*db.DownloadJobModel, error)
	ListDownloadJobs(ctx context.Context, states []string, limit int) ([]db.DownloadJobModel, error)
	ListQueuedDownloadJobs(ctx context.Context) ([]db.DownloadJobModel, error)
	RequeueRunningDownloadJobs(ctx context.Context) (int64, error)
}

var _ Store = (*db.Repository)(nil)

// Options configures a Service.
type Options struct {
	// Dir is LibraryDir. Required.
	Dir string
	// WriteLRC writes a sidecar .lrc next to each track when lyrics exist.
	WriteLRC bool
	// LRCTranslation merges the translation track into the .lrc.
	LRCTranslation bool
	// Concurrency is the number of jobs downloading at once (LibraryConcurrency).
	Concurrency int

	Store     Store
	Platforms platform.Manager
	Download  *download.DownloadService
	Tags      *id3.ID3Service
	// TagProviders returns the current plugin tag providers. It is a func
	// because App.ReloadAll replaces the map.
	TagProviders func() map[string]id3.ID3TagProvider
	// Fetcher dedups track/download-info lookups. Nil creates a private one;
	// SetFetcher can swap in the Telegram handler's shared instance later.
	Fetcher *pipeline.Fetcher
	Logger  botpkg.Logger
}

// Request asks for one track at one quality.
type Request struct {
	Platform string
	TrackID  string
	Quality  platform.Quality
	// Title and Artist, when known to the caller, are stored on the job row
	// at enqueue time so queued and failed jobs keep a display name (also
	// across restarts). The finished job takes the library's values.
	Title  string
	Artist string
}

// Outcome says how a request was satisfied.
type Outcome string

const (
	OutcomeDownloaded Outcome = "downloaded" // new file
	OutcomeUpgraded   Outcome = "upgraded"   // replaced a lower-quality file
	OutcomeExisting   Outcome = "existing"   // library already had it
)

// Result is a finished request.
type Result struct {
	Track   *db.LibraryTrackModel
	Outcome Outcome
	// Path is the absolute audio file path.
	Path string
}

// prepareFunc is pipeline.Preparer.Prepare with the per-call tag hook; tests
// replace it to avoid network downloads.
type prepareFunc func(ctx context.Context, cacheDir string, plat platform.Platform, track *platform.Track, trackID string, info *platform.DownloadInfo, songInfo *botpkg.SongInfo, progress pipeline.ProgressFunc, tagHook func(*platform.Track, *id3.TagData)) (musicPath string, cleanup []string, err error)

// fetchFileFunc downloads url to dest (cover art).
type fetchFileFunc func(ctx context.Context, url, dest string) error

// Service is the music library.
type Service struct {
	dir         string
	incoming    string
	writeLRC    bool
	translation bool

	store     Store
	platforms platform.Manager
	logger    botpkg.Logger
	fetcher   atomic.Pointer[pipeline.Fetcher]
	completer *completer

	prepare   prepareFunc
	fetchFile fetchFileFunc

	locks keyedMutex
	// pathMu serializes choosing a free path and claiming it, so two different
	// tracks that map to the same file name cannot both take it.
	pathMu sync.Mutex

	// job queue
	pool        *worker.Pool
	baseCtx     context.Context
	baseCancel  context.CancelFunc
	jobsMu      sync.Mutex
	jobCancels  map[uint]context.CancelFunc
	bus         eventBus
	closed      atomic.Bool
	wg          sync.WaitGroup
	progressGap time.Duration
}

// New validates options and builds a Service. Call Start to resume queued
// jobs and Close to stop workers.
func New(opts Options) (*Service, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, errors.New("library: Dir is required")
	}
	if opts.Store == nil {
		return nil, errors.New("library: Store is required")
	}
	if opts.Platforms == nil {
		return nil, errors.New("library: Platforms is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("library: resolve dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("library: create dir: %w", err)
	}
	incoming := filepath.Join(abs, IncomingDirName)
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		return nil, fmt.Errorf("library: create incoming dir: %w", err)
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = 2
	}

	s := &Service{
		dir:         abs,
		incoming:    incoming,
		writeLRC:    opts.WriteLRC,
		translation: opts.LRCTranslation,
		store:       opts.Store,
		platforms:   opts.Platforms,
		logger:      opts.Logger,
		jobCancels:  make(map[uint]context.CancelFunc),
		progressGap: 250 * time.Millisecond,
	}
	fetcher := opts.Fetcher
	if fetcher == nil {
		fetcher = &pipeline.Fetcher{}
	}
	s.fetcher.Store(fetcher)
	s.completer = &completer{
		platforms: func() []string { return pipeline.SearchPlatforms(s.platforms) },
		get:       s.platforms.Get,
		track: func(ctx context.Context, name, id string) (*platform.Track, error) {
			return s.fetcher.Load().Track(ctx, s.platforms, name, id)
		},
		logf: s.debugf,
	}

	preparer := &pipeline.Preparer{Download: opts.Download, Tags: opts.Tags, Logger: opts.Logger, CacheDir: incoming}
	tagProviders := opts.TagProviders
	s.prepare = func(ctx context.Context, cacheDir string, plat platform.Platform, track *platform.Track, trackID string, info *platform.DownloadInfo, songInfo *botpkg.SongInfo, progress pipeline.ProgressFunc, tagHook func(*platform.Track, *id3.TagData)) (string, []string, error) {
		p := *preparer
		if cacheDir != "" {
			p.CacheDir = cacheDir
		}
		if tagProviders != nil {
			p.TagProviders = tagProviders()
		}
		p.TagHook = tagHook
		musicPath, _, cleanup, err := p.Prepare(ctx, plat, track, trackID, info, songInfo, progress)
		return musicPath, cleanup, err
	}
	dl := opts.Download
	s.fetchFile = func(ctx context.Context, url, dest string) error {
		if dl == nil {
			return errors.New("download service not configured")
		}
		_, err := dl.Download(ctx, &platform.DownloadInfo{URL: url}, dest, nil)
		return err
	}

	s.baseCtx, s.baseCancel = context.WithCancel(context.Background())
	s.pool = worker.New(concurrency)
	s.pool.SetPanicHandler(func(recovered any, stack []byte) {
		s.errorf("library job panic", "panic", recovered, "stack", string(stack))
	})
	return s, nil
}

// Dir returns the absolute library root.
func (s *Service) Dir() string { return s.dir }

// AbsPath resolves a library-relative path (as stored in RelPath) to an
// absolute path, refusing anything that would escape the library root.
func (s *Service) AbsPath(rel string) (string, error) {
	rel = filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if rel == "." || rel == "" || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("library: invalid relative path %q", rel)
	}
	return filepath.Join(s.dir, rel), nil
}

// SetFetcher swaps the lookup deduplicator, e.g. to share the Telegram
// handler's instance. Nil is ignored.
func (s *Service) SetFetcher(f *pipeline.Fetcher) {
	if f != nil {
		s.fetcher.Store(f)
	}
}

// Download synchronously puts one track into the library, or returns the
// existing entry when it is already there at the requested quality or better.
// progress may be nil. Concurrent calls for the same source track are
// serialized, so the second one sees the first one's file.
func (s *Service) Download(ctx context.Context, req Request, progress pipeline.ProgressFunc) (*Result, error) {
	req.Platform = strings.TrimSpace(req.Platform)
	req.TrackID = strings.TrimSpace(req.TrackID)
	if req.Platform == "" || req.TrackID == "" {
		return nil, errors.New("library: platform and track id are required")
	}
	if name, ok := s.platforms.ResolveAlias(req.Platform); ok && name != "" {
		req.Platform = name
	}
	unlock := s.locks.lock(req.Platform + "\x00" + req.TrackID)
	defer unlock()

	existing, err := s.store.GetLibraryTrack(ctx, req.Platform, req.TrackID)
	if err != nil {
		return nil, err
	}
	existingQ, hasExisting := s.usableExisting(existing)
	if Decide(hasExisting, existingQ, req.Quality) == DecisionUseExisting {
		return s.existingResult(existing), nil
	}

	plat := s.platforms.Get(req.Platform)
	if plat == nil {
		return nil, fmt.Errorf("library: platform not found: %s", req.Platform)
	}
	if !plat.SupportsDownload() {
		return nil, fmt.Errorf("library: platform %s does not support download", req.Platform)
	}
	fetcher := s.fetcher.Load()
	track, err := fetcher.Track(ctx, s.platforms, req.Platform, req.TrackID)
	if err != nil {
		return nil, fmt.Errorf("library: get track: %w", err)
	}
	info, err := fetcher.DownloadInfo(ctx, s.platforms, req.Platform, req.TrackID, req.Quality)
	if err != nil {
		return nil, fmt.Errorf("library: get download info: %w", err)
	}
	// The platform may only offer a lower quality than requested (no VIP);
	// re-check against what will actually be downloaded so a library file is
	// not replaced by an equal or worse one.
	if Decide(hasExisting, existingQ, info.Quality) == DecisionUseExisting {
		return s.existingResult(existing), nil
	}

	md := MetadataFromTrack(track)
	s.fillAlbumTotals(ctx, plat, track, &md)
	s.completer.complete(ctx, req.Platform, &md)

	songInfo := &botpkg.SongInfo{
		Platform:    req.Platform,
		TrackID:     req.TrackID,
		SongName:    md.Title,
		SongArtists: md.ArtistString(),
		SongAlbum:   md.Album,
	}
	musicPath, cleanup, err := s.prepare(ctx, s.incoming, plat, track, req.TrackID, info, songInfo, progress, func(_ *platform.Track, data *id3.TagData) {
		md.ApplyToTags(data)
	})
	defer func() {
		if cerr := pipeline.CleanupFiles(cleanup...); cerr != nil {
			s.warnf("library: cleanup incoming files failed", "error", cerr)
		}
	}()
	if err != nil {
		return nil, err
	}

	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(musicPath)), ".")
	if ext == "" {
		ext = songInfo.FileExt
	}
	s.pathMu.Lock()
	defer s.pathMu.Unlock()
	rel, err := s.choosePath(ctx, md, ext, req, existing)
	if err != nil {
		return nil, err
	}
	abs := filepath.Join(s.dir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("library: create album dir: %w", err)
	}
	if err := moveFile(musicPath, abs); err != nil {
		return nil, fmt.Errorf("library: move into library: %w", err)
	}

	row := &db.LibraryTrackModel{}
	var oldRel, oldLyrics string
	if existing != nil {
		row = existing
		oldRel, oldLyrics = existing.RelPath, existing.LyricsRelPath
	}
	row.Platform, row.TrackID = req.Platform, req.TrackID
	row.Quality = songInfo.Quality
	if row.Quality == "" {
		row.Quality = info.Quality.String()
	}
	row.Title, row.Artist = md.Title, md.ArtistString()
	row.Album, row.AlbumArtist, row.Year = md.Album, md.AlbumArtist, md.Year
	row.TrackNumber, row.TrackTotal = md.TrackNumber, md.TrackTotal
	row.DiscNumber, row.DiscTotal = md.DiscNumber, md.DiscTotal
	row.ISRC = md.ISRC
	row.DurationSec = songInfo.Duration
	if row.DurationSec <= 0 {
		row.DurationSec = int(md.Duration / time.Second)
	}
	row.Format, row.BitRate = ext, songInfo.BitRate
	if st, err := os.Stat(abs); err == nil {
		row.SizeBytes = st.Size()
	}
	row.RelPath = filepath.ToSlash(rel)
	row.CompletedFrom = md.CompletedString()
	row.CoverRelPath = s.ensureCover(ctx, md, rel)
	row.LyricsRelPath = s.writeLyrics(ctx, plat, req.TrackID, rel)

	if err := s.store.SaveLibraryTrack(ctx, row); err != nil {
		// Keep the old file when it lives elsewhere; drop the orphan new one.
		if oldRel == "" || filepath.ToSlash(rel) != oldRel {
			_ = os.Remove(abs)
		}
		return nil, fmt.Errorf("library: save track: %w", err)
	}

	outcome := OutcomeDownloaded
	if hasExisting {
		outcome = OutcomeUpgraded
	}
	if oldRel != "" && oldRel != row.RelPath {
		s.removeRel(oldRel)
	}
	if oldLyrics != "" && oldLyrics != row.LyricsRelPath {
		s.removeRel(oldLyrics)
	}
	return &Result{Track: row, Outcome: outcome, Path: abs}, nil
}

// usableExisting returns the stored quality when the row's file still exists.
func (s *Service) usableExisting(row *db.LibraryTrackModel) (platform.Quality, bool) {
	if row == nil || row.RelPath == "" {
		return platform.QualityStandard, false
	}
	abs, err := s.AbsPath(row.RelPath)
	if err != nil {
		return platform.QualityStandard, false
	}
	if st, err := os.Stat(abs); err != nil || st.IsDir() || st.Size() == 0 {
		return platform.QualityStandard, false
	}
	q, ok := ParseStoredQuality(row.Quality)
	if !ok {
		// Unknown stored quality: treat as the lowest tier so any explicit
		// request can upgrade it.
		return platform.QualityStandard, true
	}
	return q, true
}

func (s *Service) existingResult(row *db.LibraryTrackModel) *Result {
	abs, _ := s.AbsPath(row.RelPath)
	return &Result{Track: row, Outcome: OutcomeExisting, Path: abs}
}

// choosePath returns the relative path for the new file. When the natural
// path is taken by another library row or by a file the library does not own
// (the same song from another platform, or the user's own file), a suffix with
// the platform (then platform and track id) is added instead of overwriting.
func (s *Service) choosePath(ctx context.Context, md Metadata, ext string, req Request, existing *db.LibraryTrackModel) (string, error) {
	candidates := []string{
		TrackRelPath(md, ext),
		trackRelPathWithSuffix(md, ext, "("+req.Platform+")"),
		trackRelPathWithSuffix(md, ext, "("+req.Platform+" "+req.TrackID+")"),
	}
	for _, rel := range candidates {
		slash := filepath.ToSlash(rel)
		if existing != nil && existing.RelPath == slash {
			return rel, nil
		}
		owner, err := s.store.GetLibraryTrackByPath(ctx, slash)
		if err != nil {
			return "", err
		}
		if owner != nil {
			continue
		}
		if _, err := os.Lstat(filepath.Join(s.dir, rel)); err == nil {
			continue
		}
		return rel, nil
	}
	return "", fmt.Errorf("library: no free path for %s", candidates[0])
}

// fillAlbumTotals asks the source platform for the album when the track does
// not carry the album's track count.
func (s *Service) fillAlbumTotals(ctx context.Context, plat platform.Platform, track *platform.Track, md *Metadata) {
	if md.TrackTotal > 0 || track == nil || track.Album == nil || strings.TrimSpace(track.Album.ID) == "" {
		return
	}
	actx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	album, err := plat.GetAlbum(actx, track.Album.ID)
	if err != nil || album == nil {
		if err != nil && !errors.Is(err, platform.ErrUnsupported) {
			s.debugf("library: album lookup failed", "platform", plat.Name(), "albumID", track.Album.ID, "error", err)
		}
		return
	}
	if album.TrackCount > 0 {
		md.TrackTotal = album.TrackCount
	}
	if md.AlbumArtist == "" {
		md.AlbumArtist = strings.Join(artistNames(album.Artists), ", ")
	}
	if md.Year <= 0 {
		md.Year = albumYear(album)
	}
	if md.CoverURL == "" {
		md.CoverURL = album.CoverURL
	}
}

// ensureCover writes <album dir>/cover.jpg once per album and returns its
// relative path, or "" when no cover is available.
func (s *Service) ensureCover(ctx context.Context, md Metadata, audioRel string) string {
	coverRel := filepath.Join(filepath.Dir(audioRel), CoverFileName)
	coverAbs := filepath.Join(s.dir, coverRel)
	if st, err := os.Stat(coverAbs); err == nil && st.Size() > 0 {
		return filepath.ToSlash(coverRel)
	}
	if md.CoverURL == "" || s.fetchFile == nil {
		return ""
	}
	tmp := filepath.Join(s.incoming, fmt.Sprintf("cover-%d.img", time.Now().UnixNano()))
	defer os.Remove(tmp)
	if err := s.fetchFile(ctx, md.CoverURL, tmp); err != nil {
		s.warnf("library: cover download failed", "url", pipeline.DownloadURLForLog(md.CoverURL), "error", pipeline.DownloadErrorForLog(err))
		return ""
	}
	if err := writeCoverJPEG(tmp, coverAbs); err != nil {
		s.warnf("library: write cover failed", "path", coverAbs, "error", err)
		return ""
	}
	return filepath.ToSlash(coverRel)
}

// writeLyrics writes the sidecar .lrc and returns its relative path, or "".
func (s *Service) writeLyrics(ctx context.Context, plat platform.Platform, trackID, audioRel string) string {
	if !s.writeLRC || plat == nil || !plat.SupportsLyrics() {
		return ""
	}
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lyrics, err := plat.GetLyrics(lctx, trackID)
	if err != nil || lyrics == nil {
		if err != nil {
			s.debugf("library: lyrics unavailable", "platform", plat.Name(), "trackID", trackID, "error", err)
		}
		return ""
	}
	text := RenderLRC(lyrics, plat.Name(), s.translation)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	rel := LyricsRelPath(audioRel)
	if err := writeFileAtomic(filepath.Join(s.dir, rel), []byte(text)); err != nil {
		s.warnf("library: write lrc failed", "path", rel, "error", err)
		return ""
	}
	return filepath.ToSlash(rel)
}

// RenderLRC converts platform lyrics to LRC text, merging the translation
// track when translation is true.
//
// Some platforms (kuwo) put untimed text in Plain and the timing only in
// Timestamped; the timed lines win then, so the sidecar stays a synced LRC.
func RenderLRC(lyrics *platform.Lyrics, platformName string, translation bool) string {
	if lyrics == nil {
		return ""
	}
	if len(lyrics.Timestamped) > 0 && !lrcTimestampPattern.MatchString(lyrics.Plain) {
		timed := *lyrics
		timed.Plain = ""
		lyrics = &timed
	}
	payload := lyric.PayloadFrom(lyrics, platformName)
	if strings.TrimSpace(payload.Lyric) == "" {
		return ""
	}
	include := translation
	return lyric.Convert(payload, "lrc", lyric.Options{IncludeTranslation: &include})
}

func (s *Service) removeRel(rel string) {
	abs, err := s.AbsPath(rel)
	if err != nil {
		return
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.warnf("library: remove replaced file failed", "path", abs, "error", err)
	}
}

// moveFile renames src to dst, falling back to copy+rename when they are on
// different filesystems. dst is replaced atomically either way.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	tmp := dst + ".part"
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	_ = os.Remove(src)
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".part"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Service) debugf(msg string, args ...any) {
	if s.logger != nil {
		s.logger.Debug(msg, args...)
	}
}

func (s *Service) warnf(msg string, args ...any) {
	if s.logger != nil {
		s.logger.Warn(msg, args...)
	}
}

func (s *Service) errorf(msg string, args ...any) {
	if s.logger != nil {
		s.logger.Error(msg, args...)
	}
}

// keyedMutex serializes work per key.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedEntry
}

type keyedEntry struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*keyedEntry)
	}
	e := k.locks[key]
	if e == nil {
		e = &keyedEntry{}
		k.locks[key] = e
	}
	e.refs++
	k.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}
