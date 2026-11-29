package handler

import (
	"context"
	"fmt"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/telegram"
	"github.com/mymmrac/telego"
)

// This file adapts the Telegram handler to the front-end-agnostic
// bot/pipeline package. Handler-side names are kept as thin forwarders so the
// rest of the handler (and its tests) did not have to change.

// SharedFetcher exposes the handler's singleflight fetcher so other front ends
// in the same process can deduplicate against Telegram traffic.
func (h *MusicHandler) SharedFetcher() *pipeline.Fetcher {
	if h == nil {
		return nil
	}
	return &h.fetcher
}

func (h *MusicHandler) getTrackSingleflight(ctx context.Context, platformName, trackID string) (*platform.Track, error) {
	if h == nil {
		return (*pipeline.Fetcher)(nil).Track(ctx, nil, platformName, trackID)
	}
	return h.fetcher.Track(ctx, h.PlatformManager, platformName, trackID)
}

func (h *MusicHandler) getDownloadInfoSingleflight(ctx context.Context, platformName, trackID string, quality platform.Quality) (*platform.DownloadInfo, error) {
	if h == nil {
		return (*pipeline.Fetcher)(nil).DownloadInfo(ctx, nil, platformName, trackID, quality)
	}
	return h.fetcher.DownloadInfo(ctx, h.PlatformManager, platformName, trackID, quality)
}

func (h *MusicHandler) resolveTrackFromQuery(ctx context.Context, message *telego.Message, args string) (string, string, bool) {
	if h == nil {
		return "", "", false
	}
	resolver := pipeline.Resolver{Platforms: h.PlatformManager, FallbackPlatform: h.FallbackPlatform, Logger: h.Logger}
	return resolver.ResolveQuery(ctx, args, func() string {
		return h.resolveDefaultPlatform(ctx, message)
	})
}

func (h *MusicHandler) searchPlatforms() []string {
	if h == nil {
		return nil
	}
	return pipeline.SearchPlatforms(h.PlatformManager)
}

func (h *MusicHandler) preparer() *pipeline.Preparer {
	return &pipeline.Preparer{
		Download:     h.DownloadService,
		Tags:         h.ID3Service,
		TagProviders: h.TagProviders,
		Logger:       h.Logger,
		CacheDir:     h.CacheDir,
	}
}

// downloadAndPrepareFromPlatform runs pipeline.Prepare and mirrors download
// progress into the Telegram status message msg (when non-nil).
func (h *MusicHandler) downloadAndPrepareFromPlatform(ctx context.Context, plat platform.Platform, track *platform.Track, trackID string, info *platform.DownloadInfo, msg *telego.Message, b *telego.Bot, message *telego.Message, songInfo *botpkg.SongInfo, externalProgress func(written, total int64)) (musicPath string, picPath string, cleanupList []string, retErr error) {
	lastProgressText := ""
	lastProgressAt := time.Time{}
	minInterval := downloadProgressMinInterval
	progress := func(written, total int64) {
		if externalProgress != nil {
			externalProgress(written, total)
		}
		if msg == nil {
			return
		}
		now := time.Now()
		if !lastProgressAt.IsZero() && now.Sub(lastProgressAt) < minInterval {
			return
		}
		writtenMB := float64(written) / 1024 / 1024
		text := ""
		if total <= 0 {
			text = tr(ctx, "downloading_named", map[string]any{"Title": track.Title, "WrittenMB": fmt.Sprintf("%.2f", writtenMB)})
		} else {
			if songInfo != nil && total > 0 {
				songInfo.MusicSize = int(total)
			}
			totalMB := float64(total) / 1024 / 1024
			progressPct := float64(written) * 100 / float64(total)
			text = tr(ctx, "downloading_progress", map[string]any{"Title": track.Title, "Percent": fmt.Sprintf("%.2f", progressPct), "WrittenMB": fmt.Sprintf("%.2f", writtenMB), "TotalMB": fmt.Sprintf("%.2f", totalMB)})
		}
		if total > 0 && written >= total && lastProgressText != "" {
			return
		}
		if msg.Text == text || lastProgressText == text {
			lastProgressText = text
			return
		}
		lastProgressText = text
		lastProgressAt = now
		editParams := &telego.EditMessageTextParams{
			ChatID:    telego.ChatID{ID: msg.Chat.ID},
			MessageID: msg.MessageID,
			Text:      text,
		}
		if h.RateLimiter != nil {
			if editedMsg, err := telegram.EditMessageTextBestEffort(ctx, h.RateLimiter, b, editParams); err == nil {
				if editedMsg != nil {
					msg = editedMsg
				} else {
					msg.Text = text
				}
			}
		} else {
			if editedMsg, err := b.EditMessageText(ctx, editParams); err == nil {
				if editedMsg != nil {
					msg = editedMsg
				} else {
					msg.Text = text
				}
			}
		}
	}

	return h.preparer().Prepare(ctx, plat, track, trackID, info, songInfo, progress)
}

// Forwarders for helpers that moved to bot/pipeline.

func sanitizeFileName(name string) string             { return pipeline.SanitizeFileName(name) }
func truncateUTF8Bytes(s string, maxBytes int) string { return pipeline.TruncateUTF8Bytes(s, maxBytes) }
func cleanupFiles(paths ...string) error              { return pipeline.CleanupFiles(paths...) }
func normalizeCleanupPaths(paths []string) []string   { return pipeline.NormalizeCleanupPaths(paths) }
func coverFileName(coverURL string) string            { return pipeline.CoverFileName(coverURL) }
func isAppleMusicPlatform(platformName string) bool {
	return pipeline.IsAppleMusicPlatform(platformName)
}
func isAppleMusicEnhancedQuality(quality string) bool {
	return pipeline.IsAppleMusicEnhancedQuality(quality)
}
func downloadURLForLog(rawURL string) string     { return pipeline.DownloadURLForLog(rawURL) }
func downloadErrorForLog(err error) string       { return pipeline.DownloadErrorForLog(err) }
func extractFirstURL(text string) string         { return pipeline.ExtractFirstURL(text) }
func extractURLs(text string) []string           { return pipeline.ExtractURLs(text) }
func isBareNumericText(text string) bool         { return pipeline.IsBareNumericText(text) }
func isLikelyIDToken(token string) bool          { return pipeline.IsLikelyIDToken(token) }
func normalizePlatformToken(token string) string { return pipeline.NormalizePlatformToken(token) }
func shouldResolveHost(host string, m platform.Manager) bool {
	return pipeline.ShouldResolveHost(host, m)
}

func cloneDownloadInfo(info *platform.DownloadInfo) *platform.DownloadInfo {
	return pipeline.CloneDownloadInfo(info)
}

func needsPreparedAudioQualityVerification(platformName, quality string) bool {
	return pipeline.NeedsPreparedAudioQualityVerification(platformName, quality)
}

func metadataRequestKey(ctx context.Context, platformName, key string) string {
	return pipeline.MetadataRequestKey(ctx, platformName, key)
}

func parseTrailingOptions(text string, manager platform.Manager) (baseText, platformName, quality string) {
	return pipeline.ParseTrailingOptions(text, manager)
}

func parseTrailingOptionsForPlatform(text string, manager platform.Manager, platformHint string) (baseText, platformName, quality string) {
	return pipeline.ParseTrailingOptionsForPlatform(text, manager, platformHint)
}

func resolveShortURL(ctx context.Context, manager platform.Manager, urlStr string) (string, error) {
	return pipeline.ResolveShortURL(ctx, manager, urlStr)
}

func resolveShortLinkText(ctx context.Context, manager platform.Manager, text string) string {
	return pipeline.ResolveShortLinkText(ctx, manager, text)
}

func extractResolvedURL(ctx context.Context, manager platform.Manager, text string) string {
	return pipeline.ExtractResolvedURL(ctx, manager, text)
}

func matchPlaylistURL(ctx context.Context, manager platform.Manager, text string) (platformName, playlistID string, matched bool) {
	return pipeline.MatchPlaylistURL(ctx, manager, text)
}

func matchArtistURL(ctx context.Context, manager platform.Manager, text string) (platformName, artistID string, matched bool) {
	return pipeline.MatchArtistURL(ctx, manager, text)
}

func matchTextTrack(manager platform.Manager, text string) (platformName, trackID string, matched bool) {
	return pipeline.MatchTextTrack(manager, text)
}

func resolvePlatformAlias(manager platform.Manager, token string) (string, bool) {
	return pipeline.ResolvePlatformAlias(manager, token)
}

func matchPlatformTrack(ctx context.Context, manager platform.Manager, platformName, text string) (string, bool) {
	return pipeline.MatchPlatformTrack(ctx, manager, platformName, text)
}
