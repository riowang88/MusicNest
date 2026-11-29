package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// ProgressFunc receives download progress in bytes. total is <= 0 when the
// size is unknown. It is called from the download goroutine.
type ProgressFunc func(written, total int64)

// Preparer turns a resolved track plus download descriptor into a finished,
// tagged and verified local audio file. It has no knowledge of any front end.
type Preparer struct {
	Download     *download.DownloadService
	Tags         *id3.ID3Service
	TagProviders map[string]id3.ID3TagProvider
	Logger       botpkg.Logger
	// CacheDir is where working files and the final per-track directory are
	// created.
	CacheDir string
	// TagHook, when set, may amend the tag data right before it is embedded
	// (after the platform tag provider or the fallback builder produced it).
	// Front ends that leave it nil get the tags unchanged.
	TagHook func(track *platform.Track, data *id3.TagData)
}

// Prepare runs download -> container normalisation -> cover -> tags ->
// full-audio verification. songInfo is both input (display names, quality,
// platform) and output (file ext, size, bitrate, duration, validation flags).
//
// On success musicPath is the verified audio file, picPath the thumbnail
// (resized cover when available) and cleanupList every path the caller must
// remove once it is done with the files. On failure the working files have
// already been removed where possible; cleanupList is still returned.
func (p *Preparer) Prepare(ctx context.Context, plat platform.Platform, track *platform.Track, trackID string, info *platform.DownloadInfo, songInfo *botpkg.SongInfo, progress ProgressFunc) (musicPath string, picPath string, cleanupList []string, retErr error) {
	cleanupList = make([]string, 0, 4)
	defer func() {
		if recovered := recover(); recovered != nil {
			retErr = fmt.Errorf("prepare media panic: %v", recovered)
			musicPath = ""
			picPath = ""
			if cleanupErr := CleanupFiles(cleanupList...); cleanupErr != nil && p.Logger != nil {
				p.Logger.Warn("failed to clean media after prepare panic", "trackID", trackID, "error", cleanupErr)
			}
			if p.Logger != nil {
				p.Logger.Error("prepare media panic", "trackID", trackID, "error", recovered, "stack", string(debug.Stack()))
			}
		}
	}()
	if p.Download == nil {
		return "", "", cleanupList, errors.New("download service not configured")
	}
	if info == nil || info.URL == "" {
		return "", "", cleanupList, errors.New("download info unavailable")
	}
	if track == nil || songInfo == nil || track.Duration <= 0 {
		return "", "", cleanupList, fmt.Errorf("%w: missing catalog duration", platform.ErrIncompleteAudio)
	}
	songInfo.AudioValidated = false

	if info.Format == "" {
		info.Format = "mp3"
	}

	songInfo.FileExt = info.Format
	songInfo.MusicSize = 0
	songInfo.BitRate = info.Bitrate * 1000
	if songInfo.Quality == "" {
		songInfo.Quality = info.Quality.String()
		songInfo.QualityVerified = plat == nil || !NeedsPreparedAudioQualityVerification(plat.Name(), songInfo.Quality)
	}

	stamp := time.Now().UnixMicro()
	musicFileName := fmt.Sprintf("%d-%s.%s", stamp, SanitizeFileName(track.Title), info.Format)
	filePath := filepath.Join(p.CacheDir, musicFileName)
	cleanupList = append(cleanupList, preparedAudioCleanupPaths(filePath)...)

	downloadProgress := func(written, total int64) {
		if progress != nil {
			progress(written, total)
		}
	}

	dlCtx := ctx
	if plat != nil {
		// Media downloads use the platform's own download proxy when one is
		// configured (download_proxy), else the global DownloadProxy.
		dlCtx = download.WithPlatform(ctx, plat.Name())
	}
	if _, err := p.Download.Download(dlCtx, info, filePath, downloadProgress); err != nil {
		if cleanupErr := CleanupFiles(cleanupList...); cleanupErr != nil && p.Logger != nil {
			p.Logger.Warn("failed to clean download artifacts", "path", filePath, "error", cleanupErr)
		}
		return "", "", cleanupList, err
	}
	if p != nil && p.Logger != nil {
		p.Logger.Debug("prepared media downloaded", "initial_path", filePath, "initial_ext", songInfo.FileExt, "info_format", info.Format)
	}
	filePath, songInfo.FileExt = normalizeExtractedAudioPath(filePath, songInfo.FileExt)
	if songInfo.FileExt != "" {
		info.Format = songInfo.FileExt
	}
	if p != nil && p.Logger != nil {
		p.Logger.Debug("prepared media normalized", "normalized_path", filePath, "normalized_ext", songInfo.FileExt, "info_format", info.Format)
	}

	// Derive bitrate from actual file size + duration (from track or FLAC streaminfo)
	deriveBitrateFromFile(filePath, songInfo)
	p.verifyPreparedAppleMusicQuality(plat, filePath, songInfo, trackID)

	picPath, resizePicPath := p.prepareCoverFiles(ctx, track, trackID, stamp, songInfo, &cleanupList)

	embedPicPath := picPath
	thumbPicPath := picPath
	if picPath != "" {
		if stat, err := os.Stat(picPath); err == nil {
			if stat.Size() > 2*1024*1024 && resizePicPath != "" {
				embedPicPath = resizePicPath
				if embStat, err := os.Stat(resizePicPath); err == nil {
					songInfo.EmbPicSize = int(embStat.Size())
				}
			} else {
				songInfo.EmbPicSize = int(stat.Size())
			}
		}
	}
	if resizePicPath != "" {
		thumbPicPath = resizePicPath
	}

	finalDir := filepath.Join(p.CacheDir, fmt.Sprintf("%d", stamp))
	_ = os.Mkdir(finalDir, os.ModePerm)
	fileName := SanitizeFileName(fmt.Sprintf("%v - %v.%v", strings.ReplaceAll(songInfo.SongArtists, "/", ","), songInfo.SongName, songInfo.FileExt))
	finalPath := filepath.Join(finalDir, fileName)
	if err := os.Rename(filePath, finalPath); err == nil {
		filePath = finalPath
	}
	if p != nil && p.Logger != nil {
		p.Logger.Debug("prepared media final path", "final_path", filePath, "final_ext", songInfo.FileExt)
	}
	cleanupList = append(cleanupList, filePath, finalDir)

	p.embedTrackTags(ctx, plat, track, trackID, info, filePath, embedPicPath)
	songInfo.AudioLanguage = ""
	if IsAppleMusicPlatform(songInfo.Platform) && songInfo.MetadataLanguage != "" {
		if p.Tags == nil {
			return "", "", cleanupList, errors.New("tag service unavailable")
		}
		if err := p.Tags.RewriteLocalizedNames(filePath, songInfo.SongName, songInfo.SongArtists, songInfo.SongAlbum); err != nil {
			return "", "", cleanupList, err
		}
		songInfo.AudioLanguage = songInfo.MetadataLanguage
	}

	// Validate the final bytes, after normalization and tag writers have finished.
	// Only this file is allowed to establish a reusable audio cache entry.
	duration, err := download.VerifyFullAudio(ctx, filePath, track.Duration)
	if err != nil {
		if cleanupErr := CleanupFiles(cleanupList...); cleanupErr != nil && p.Logger != nil {
			p.Logger.Warn("failed to clean rejected audio", "error", cleanupErr)
		}
		return "", "", cleanupList, err
	}
	songInfo.AudioValidated = true
	songInfo.Duration = int(duration.Round(time.Second) / time.Second)

	return filePath, thumbPicPath, cleanupList, nil
}

func DownloadURLForLog(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed == nil {
		return "[redacted]"
	}
	scheme := strings.ToLower(parsed.Scheme)
	if parsed.Host == "" || (scheme != "http" && scheme != "https") {
		return "[redacted]"
	}
	return scheme + "://" + parsed.Host + "/[redacted]"
}

func DownloadErrorForLog(err error) string {
	if err == nil {
		return ""
	}
	return downloadURLPattern.ReplaceAllString(err.Error(), "[redacted-url]")
}

func IsAppleMusicEnhancedQuality(quality string) bool {
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "lossless", "hires", "atmos":
		return true
	default:
		return false
	}
}

func NeedsPreparedAudioQualityVerification(platformName, quality string) bool {
	return strings.EqualFold(strings.TrimSpace(platformName), "applemusic") && IsAppleMusicEnhancedQuality(quality)
}

func NormalizeCleanupPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	result := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		result = append(result, p)
	}
	return result
}

func preparedAudioCleanupPaths(initialPath string) []string {
	initialPath = strings.TrimSpace(initialPath)
	if initialPath == "" {
		return nil
	}
	base := strings.TrimSuffix(initialPath, filepath.Ext(initialPath))
	return NormalizeCleanupPaths([]string{
		initialPath,
		initialPath + ".parts",
		initialPath + ".prog.m4a",
		base + ".flac",
		base + ".m4a",
		base + ".mp4",
		base + ".mp3",
		base + ".extracting.flac",
		base + ".rewritten.flac",
	})
}

// CoverFileName derives a local file name from a cover URL. Query strings
// (Douyin's "?from=...") and CDN transform suffixes containing ':' (Soda's
// "~tplv-...-resize:960:960.png") are not valid in Windows file names.
func CoverFileName(coverURL string) string {
	name := coverURL
	if parsed, err := url.Parse(coverURL); err == nil {
		name = parsed.Path
	}
	name = path.Base(name)
	if name == "." || name == "/" {
		return "cover"
	}
	return SanitizeFileName(name)
}

func (p *Preparer) prepareCoverFiles(ctx context.Context, track *platform.Track, trackID string, stamp int64, songInfo *botpkg.SongInfo, cleanupList *[]string) (string, string) {
	if p == nil || track == nil || p.Download == nil {
		return "", ""
	}
	coverURL := ""
	if track.CoverURL != "" {
		coverURL = track.CoverURL
	} else if track.Album != nil && track.Album.CoverURL != "" {
		coverURL = track.Album.CoverURL
	}
	if coverURL == "" {
		return "", ""
	}

	picPath := filepath.Join(p.CacheDir, fmt.Sprintf("%d-%s", stamp, CoverFileName(coverURL)))
	if _, err := p.Download.Download(ctx, &platform.DownloadInfo{URL: coverURL, Size: 0}, picPath, nil); err != nil {
		_ = os.Remove(picPath)
		if p.Logger != nil {
			p.Logger.Warn("failed to download cover", "track", trackID, "url", DownloadURLForLog(coverURL), "error", DownloadErrorForLog(err))
		}
		return "", ""
	}

	stat, statErr := os.Stat(picPath)
	if statErr != nil || stat.Size() <= 0 {
		if p.Logger != nil {
			if statErr != nil {
				p.Logger.Warn("failed to stat cover file", "track", trackID, "error", statErr)
			} else {
				p.Logger.Warn("cover file is empty", "track", trackID)
			}
		}
		_ = os.Remove(picPath)
		return "", ""
	}

	songInfo.PicSize = int(stat.Size())
	if cleanupList != nil {
		*cleanupList = append(*cleanupList, picPath)
	}

	resizePicPath := ""
	if resized, err := resizeImg(picPath); err == nil {
		resizePicPath = resized
		if cleanupList != nil {
			*cleanupList = append(*cleanupList, resizePicPath)
		}
	} else if p.Logger != nil {
		p.Logger.Warn("failed to resize cover image", "track", trackID, "error", err)
	}

	return picPath, resizePicPath
}

func (p *Preparer) embedTrackTags(ctx context.Context, plat platform.Platform, track *platform.Track, trackID string, info *platform.DownloadInfo, filePath, embedPicPath string) {
	if p == nil || p.Tags == nil {
		return
	}

	var tagData *id3.TagData
	if p.TagProviders != nil {
		if provider, ok := p.TagProviders[plat.Name()]; ok && provider != nil {
			var tagErr error
			tagData, tagErr = provider.GetTagData(ctx, track, info)
			if tagErr != nil {
				if p.Logger != nil {
					p.Logger.Error("failed to get tag data", "platform", plat.Name(), "trackID", trackID, "error", tagErr)
				}
				tagData = nil
			}
		}
	}

	if tagData == nil {
		tagData = p.buildFallbackTagData(ctx, plat, track, embedPicPath)
	}
	if tagData == nil {
		return
	}
	if p.TagHook != nil {
		p.TagHook(track, tagData)
	}
	if err := p.Tags.EmbedTags(filePath, tagData, embedPicPath); err != nil && p.Logger != nil {
		errText := strings.ToLower(strings.TrimSpace(err.Error()))
		if strings.Contains(errText, "unsupported ftyp") || strings.Contains(errText, "unsupported audio format for tags") {
			p.Logger.Warn("skip unsupported tag embedding", "platform", plat.Name(), "trackID", trackID, "error", err)
			return
		}
		p.Logger.Error("failed to embed tags", "platform", plat.Name(), "trackID", trackID, "error", err)
	}
}

func (p *Preparer) buildFallbackTagData(ctx context.Context, plat platform.Platform, track *platform.Track, picPath string) *id3.TagData {
	if track == nil {
		return nil
	}

	tagData := &id3.TagData{
		Title:    track.Title,
		CoverURL: track.CoverURL,
	}

	if len(track.Artists) > 0 {
		artists := make([]string, len(track.Artists))
		for i, a := range track.Artists {
			artists[i] = a.Name
		}
		tagData.Artist = strings.Join(artists, ", ")
	}

	if track.Album != nil {
		tagData.Album = track.Album.Title
		if track.Album.Year > 0 && tagData.Year == "" {
			tagData.Year = strconv.Itoa(track.Album.Year)
		}
		if track.Album.ReleaseDate != nil && !track.Album.ReleaseDate.IsZero() && tagData.Year == "" {
			tagData.Year = strconv.Itoa(track.Album.ReleaseDate.Year())
		}
		if len(track.Album.Artists) > 0 {
			artists := make([]string, len(track.Album.Artists))
			for i, a := range track.Album.Artists {
				artists[i] = a.Name
			}
			tagData.AlbumArtist = strings.Join(artists, ", ")
		}
	}

	if track.Year > 0 {
		tagData.Year = strconv.Itoa(track.Year)
	}
	if track.TrackNumber > 0 {
		tagData.TrackNumber = track.TrackNumber
	}
	if track.DiscNumber > 0 {
		tagData.DiscNumber = track.DiscNumber
	}

	if plat.SupportsLyrics() {
		if lyrics, err := plat.GetLyrics(ctx, track.ID); err == nil && lyrics != nil {
			if strings.TrimSpace(lyrics.Plain) != "" {
				tagData.Lyrics = lyrics.Plain
			}
		}
	}

	return tagData
}

func (p *Preparer) verifyPreparedAppleMusicQuality(plat platform.Platform, filePath string, songInfo *botpkg.SongInfo, trackID string) {
	if plat == nil || plat.Name() != "applemusic" || songInfo == nil || strings.TrimSpace(filePath) == "" {
		return
	}
	probe, err := probePreparedAudioStream(filePath)
	if err != nil {
		if p != nil && p.Logger != nil {
			p.Logger.Warn("applemusic: failed to verify prepared audio quality", "trackID", trackID, "error", err)
		}
		return
	}
	actualQuality, ok := classifyPreparedAppleMusicQuality(probe, songInfo.Quality)
	if !ok {
		return
	}
	previousQuality := songInfo.Quality
	songInfo.Quality = actualQuality
	songInfo.QualityVerified = true
	songInfo.QualityRevision = botpkg.AppleMusicQualityRevision
	songInfo.AudioCodec = probe.Codec
	songInfo.SampleRate = probe.SampleRate
	songInfo.BitDepth = probe.BitsPerRaw
	if songInfo.BitDepth <= 0 {
		songInfo.BitDepth = probe.BitsPerSample
	}
	if p != nil && p.Logger != nil && previousQuality != actualQuality {
		p.Logger.Warn("applemusic: corrected prepared audio quality",
			"trackID", trackID,
			"old_quality", previousQuality,
			"quality", actualQuality,
			"codec", probe.Codec,
			"sample_rate", probe.SampleRate,
			"bits_per_raw_sample", probe.BitsPerRaw,
			"bits_per_sample", probe.BitsPerSample)
	}
}
