package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// ExportResult is a tagged audio file prepared outside the library.
type ExportResult struct {
	// Path is the absolute path of the finished file inside the export dir.
	Path string
	// Ext is the file extension without the dot (mp3, flac, ...).
	Ext string
	// Quality is the quality actually delivered by the platform.
	Quality  string
	Title    string
	Artist   string
	Album    string
	Size     int64
	Duration int
}

// Export runs the same pipeline as Download (download → normalize → cover →
// tags → full-audio verification, with the same metadata completion) but
// leaves the result in dir instead of moving it into the library. It touches
// neither LibraryDir nor the library rows; the caller owns the returned file
// and must delete it. dir must exist; all working files are created there.
//
// Unlike Download it does not short-circuit on an existing library copy:
// callers that want the library file serve it directly.
func (s *Service) Export(ctx context.Context, req Request, dir string, progress pipeline.ProgressFunc) (*ExportResult, error) {
	req.Platform = strings.TrimSpace(req.Platform)
	req.TrackID = strings.TrimSpace(req.TrackID)
	if req.Platform == "" || req.TrackID == "" {
		return nil, errors.New("library: platform and track id are required")
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("library: export dir is required")
	}
	if name, ok := s.platforms.ResolveAlias(req.Platform); ok && name != "" {
		req.Platform = name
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
	musicPath, cleanup, err := s.prepare(ctx, dir, plat, track, req.TrackID, info, songInfo, progress, func(_ *platform.Track, data *id3.TagData) {
		md.ApplyToTags(data)
	})
	defer func() {
		if cerr := pipeline.CleanupFiles(cleanup...); cerr != nil {
			s.warnf("library: cleanup export work files failed", "error", cerr)
		}
	}()
	if err != nil {
		return nil, err
	}

	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(musicPath)), ".")
	if ext == "" {
		ext = songInfo.FileExt
	}
	if ext == "" {
		ext = "bin"
	}
	// Move the finished file out of the pipeline's work paths (which the
	// deferred cleanup removes) to a stable name in dir.
	out := filepath.Join(dir, fmt.Sprintf("export-%d.%s", time.Now().UnixNano(), ext))
	if err := moveFile(musicPath, out); err != nil {
		return nil, fmt.Errorf("library: keep export file: %w", err)
	}
	res := &ExportResult{
		Path:     out,
		Ext:      ext,
		Quality:  songInfo.Quality,
		Title:    md.Title,
		Artist:   md.ArtistString(),
		Album:    md.Album,
		Duration: songInfo.Duration,
	}
	if res.Quality == "" {
		res.Quality = info.Quality.String()
	}
	if res.Duration <= 0 {
		res.Duration = int(md.Duration / time.Second)
	}
	if st, err := os.Stat(out); err == nil {
		res.Size = st.Size()
	}
	return res, nil
}
