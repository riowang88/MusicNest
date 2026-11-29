package handler

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/util"
	"github.com/mymmrac/telego"
)

func extractPlatformTrack(ctx context.Context, message *telego.Message, manager platform.Manager) (platformName, trackID string, found bool) {
	if message == nil || message.Text == "" {
		return "", "", false
	}

	text := message.Text
	if looksLikeCookiePayload(text) {
		return "", "", false
	}
	args := commandArguments(message.Text)
	if args != "" {
		text = args
		if looksLikeCookiePayload(text) {
			return "", "", false
		}
		fields := strings.Fields(args)
		if len(fields) >= 3 {
			if parsedQuality, err := platform.ParseQuality(fields[2]); err == nil {
				platformName := fields[0]
				if resolved, ok := resolvePlatformAlias(manager, fields[0]); ok {
					platformName = resolved
				}
				if parsedQuality == platform.QualityAtmos && !isAppleMusicPlatform(platformName) {
					return "", "", false
				}
				if trackID, matched := matchPlatformTrack(ctx, manager, platformName, fields[1]); matched {
					return platformName, trackID, true
				}
			}
		}
	}
	text, _, _ = parseTrailingOptions(text, manager)

	if manager != nil {
		if _, _, hasSuffix := parseSearchKeywordPlatform(text, manager); hasSuffix {
			return "", "", false
		}
		if _, _, matched := matchPlaylistURL(ctx, manager, text); matched {
			return "", "", false
		}
		resolvedText := resolveShortLinkText(ctx, manager, text)
		if plat, id, matched := manager.MatchURL(resolvedText); matched {
			return plat, id, true
		}
		if plat, id, matched := matchTextTrack(manager, resolvedText); matched {
			return plat, id, true
		}
		if extractedURL := extractFirstURL(resolvedText); extractedURL != "" && extractedURL != resolvedText {
			if plat, id, matched := manager.MatchURL(extractedURL); matched {
				return plat, id, true
			}
			if plat, id, matched := matchTextTrack(manager, extractedURL); matched {
				return plat, id, true
			}
		}
	}

	return "", "", false
}

func looksLikeCookiePayload(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	if strings.Count(text, "=") >= 3 && strings.Count(text, ";") >= 2 {
		return true
	}
	markers := []string{
		"sessionid=",
		"sessionid_ss=",
		"sid_tt=",
		"sid_guard=",
		"uid_tt=",
		"passport_csrf_token=",
		"cookie=",
		"ttwid=",
		"odin_tt=",
		"uifid=",
	}
	matched := 0
	for _, marker := range markers {
		if strings.Contains(lower, marker) {
			matched++
		}
		if matched >= 2 {
			return true
		}
	}
	return false
}

func extractQualityOverride(message *telego.Message, manager platform.Manager) string {
	if message == nil || message.Text == "" {
		return ""
	}
	args := commandArguments(message.Text)
	if args == "" {
		args = message.Text
	}
	_, _, quality := parseTrailingOptions(args, manager)
	return quality
}

func commandArguments(text string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return ""
	}
	parts := strings.SplitN(text, " ", 2)
	if len(parts) < 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func commandName(text, botName string) string {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return ""
	}
	parts := strings.SplitN(text, " ", 2)
	command := strings.TrimPrefix(parts[0], "/")
	if command == "" {
		return ""
	}
	if strings.Contains(command, "@") {
		seg := strings.SplitN(command, "@", 2)
		command = seg[0]
		if botName != "" && len(seg) > 1 && seg[1] != "" && seg[1] != botName {
			return ""
		}
	}
	return command
}

type searchLimitFunc func(platformName string) int

// searchRequesterID extracts the initiating user's ID from a message for
// per-user search rate limiting. Returns 0 when the sender is unknown, which
// the limiter treats as a single shared bucket.
func searchRequesterID(message *telego.Message) int64 {
	if message == nil || message.From == nil {
		return 0
	}
	return message.From.ID
}

// searchTracksWithFallback runs search on primary platform and optionally falls back
// to another searchable platform when primary fails (or returns empty, when enabled).
// Returns tracks, matched platform name, whether fallback was used, and terminal error.
func searchTracksWithFallback(ctx context.Context, manager platform.Manager, primaryPlatform, fallbackPlatform, keyword string, limitFn searchLimitFunc, fallbackOnEmpty bool) ([]platform.Track, string, bool, error) {
	return searchTracksWithFallbackLimited(ctx, manager, nil, 0, primaryPlatform, fallbackPlatform, keyword, limitFn, fallbackOnEmpty)
}

// searchTracksWithFallbackLimited is searchTracksWithFallback with an optional
// rate limiter. A user-initiated search counts once (against the intended
// primary platform) regardless of whether it later falls back to another
// platform. When the limiter rejects the search it returns platform.ErrRateLimited
// before any platform API call is made; a nil limiter disables throttling.
func searchTracksWithFallbackLimited(ctx context.Context, manager platform.Manager, limiter *ResourceRateLimiter, userID int64, primaryPlatform, fallbackPlatform, keyword string, limitFn searchLimitFunc, fallbackOnEmpty bool) ([]platform.Track, string, bool, error) {
	return searchTracksWithFallbackLimitedFor(ctx, manager, limiter, userID, 0, primaryPlatform, fallbackPlatform, keyword, limitFn, fallbackOnEmpty)
}

func searchTracksWithFallbackLimitedFor(ctx context.Context, manager platform.Manager, limiter *ResourceRateLimiter, userID, chatID int64, primaryPlatform, fallbackPlatform, keyword string, limitFn searchLimitFunc, fallbackOnEmpty bool) ([]platform.Track, string, bool, error) {
	primaryPlatform = strings.TrimSpace(primaryPlatform)
	fallbackPlatform = strings.TrimSpace(fallbackPlatform)
	if manager == nil {
		return nil, primaryPlatform, false, platform.ErrUnavailable
	}
	if !limiter.AllowFor(ActionSearch, userID, chatID, primaryPlatform) {
		return nil, primaryPlatform, false, platform.ErrRateLimited
	}
	plat := manager.Get(primaryPlatform)
	if plat == nil || !plat.SupportsSearch() {
		if fallbackPlatform != "" && fallbackPlatform != primaryPlatform {
			fallbackPlat := manager.Get(fallbackPlatform)
			if fallbackPlat != nil && fallbackPlat.SupportsSearch() {
				fallbackLimit := defaultSearchLimit
				if limitFn != nil {
					if v := limitFn(fallbackPlatform); v > 0 {
						fallbackLimit = v
					}
				}
				fallbackTracks, fallbackErr := fallbackPlat.Search(ctx, keyword, fallbackLimit)
				if fallbackErr == nil && len(fallbackTracks) > 0 {
					return fallbackTracks, fallbackPlatform, true, nil
				}
				if fallbackErr != nil {
					return fallbackTracks, fallbackPlatform, true, fallbackErr
				}
			}
		}
		return nil, primaryPlatform, false, platform.ErrUnsupported
	}

	limit := defaultSearchLimit
	if limitFn != nil {
		if v := limitFn(primaryPlatform); v > 0 {
			limit = v
		}
	}
	tracks, err := plat.Search(ctx, keyword, limit)

	shouldFallback := err != nil || (fallbackOnEmpty && len(tracks) == 0)
	if shouldFallback && fallbackPlatform != "" && fallbackPlatform != primaryPlatform {
		fallbackPlat := manager.Get(fallbackPlatform)
		if fallbackPlat != nil && fallbackPlat.SupportsSearch() {
			fallbackLimit := limit
			if limitFn != nil {
				if v := limitFn(fallbackPlatform); v > 0 {
					fallbackLimit = v
				}
			}
			fallbackTracks, fallbackErr := fallbackPlat.Search(ctx, keyword, fallbackLimit)
			if fallbackErr == nil && len(fallbackTracks) > 0 {
				return fallbackTracks, fallbackPlatform, true, nil
			}
		}
	}

	if err != nil {
		return tracks, primaryPlatform, false, err
	}
	return tracks, primaryPlatform, false, nil
}

func isNumeric(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

func ensureDir(path string) {
	_, err := os.Stat(path)
	if err == nil {
		return
	}
	if os.IsNotExist(err) {
		_ = os.MkdirAll(path, os.ModePerm)
	}
}

func buildMusicInfoText(ctx context.Context, songName, songAlbum, fileInfo, suffix string) string {
	songName = strings.TrimSpace(songName)
	fileInfo = strings.TrimSpace(fileInfo)
	songAlbum = strings.TrimSpace(songAlbum)

	var builder strings.Builder
	builder.WriteString(songName)
	builder.WriteString("\n")
	if songAlbum != "" {
		builder.WriteString(tr(ctx, "album_label"))
		builder.WriteString(songAlbum)
		builder.WriteString("\n")
	}
	builder.WriteString(fileInfo)
	builder.WriteString("\n")
	builder.WriteString(suffix)
	return builder.String()
}

// userVisibleDownloadError maps a download/upload pipeline error to a localized,
// user-facing message for the request language in ctx. Matching is done against
// language-neutral signals (sentinel errors via errors.Is and lowercase English
// substrings emitted by the download package), so localizing the DISPLAY text
// never breaks the classification.
func userVisibleDownloadError(ctx context.Context, err error) string {
	if err != nil {
		var verificationErr *platform.VerificationRequiredError
		if errors.As(err, &verificationErr) {
			if verificationURL := safeVerificationURL(verificationErr, time.Now()); verificationURL != "" {
				return tr(ctx, "err_verification_required", map[string]any{"URL": verificationURL})
			}
			return tr(ctx, "err_verification_link_unavailable")
		}
		errText := fmt.Sprintf("%v", err)
		errLower := strings.ToLower(errText)
		if strings.Contains(errLower, "md5 verification failed") {
			return tr(ctx, "md5_ver_failed")
		}
		if strings.Contains(errLower, "download timed out") || strings.Contains(errLower, "download timeout") {
			return tr(ctx, "download_timeout")
		}
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(errLower, "context deadline exceeded") {
			return tr(ctx, "err_process_timeout")
		}
		if errors.Is(err, context.Canceled) || strings.Contains(errLower, "context canceled") {
			return tr(ctx, "err_task_canceled")
		}
		if errors.Is(err, errDownloadQueueOverloaded) || strings.Contains(errLower, "download queue overloaded") {
			return tr(ctx, "err_download_overloaded")
		}
		if strings.Contains(errLower, "upload queue is full") {
			return tr(ctx, "err_upload_overloaded")
		}
		if errors.Is(err, platform.ErrRateLimited) || strings.Contains(errText, "Too Many Requests") || strings.Contains(errLower, "retry after") {
			return tr(ctx, "err_rate_limited")
		}
		if errors.Is(err, platform.ErrAuthRequired) {
			return tr(ctx, "err_auth_required")
		}
		if errors.Is(err, platform.ErrIncompleteAudio) {
			return tr(ctx, "err_incomplete_audio")
		}
		if errors.Is(err, platform.ErrUnavailable) {
			return tr(ctx, "err_unavailable")
		}
	}
	return tr(ctx, "err_download_failed")
}

func isVerificationRequiredError(err error) bool {
	if err == nil {
		return false
	}
	var verificationErr *platform.VerificationRequiredError
	return errors.As(err, &verificationErr) && verificationErr != nil
}

func safeVerificationURL(err *platform.VerificationRequiredError, now time.Time) string {
	if err == nil || (!err.ExpiresAt.IsZero() && !now.Before(err.ExpiresAt)) {
		return ""
	}
	rawURL := strings.TrimSpace(err.URL)
	if rawURL == "" || strings.ContainsAny(rawURL, "\r\n\t") {
		return ""
	}
	parsed, parseErr := url.Parse(rawURL)
	if parseErr != nil || parsed == nil || parsed.Opaque != "" || parsed.User != nil ||
		!strings.EqualFold(parsed.Scheme, "https") || strings.TrimSpace(parsed.Hostname()) == "" {
		return ""
	}
	return parsed.String()
}

func userVisibleSearchError(ctx context.Context, err error) string {
	if err == nil {
		return tr(ctx, "no_results")
	}
	if errors.Is(err, platform.ErrUnsupported) {
		return tr(ctx, "err_search_unsupported")
	}
	if errors.Is(err, platform.ErrRateLimited) {
		return tr(ctx, "err_rate_limited")
	}
	if errors.Is(err, platform.ErrUnavailable) {
		return tr(ctx, "err_search_unavailable")
	}
	return tr(ctx, "no_results")
}

func userVisiblePlaylistError(ctx context.Context, err error) string {
	if err == nil {
		return tr(ctx, "no_results")
	}
	if errors.Is(err, platform.ErrUnsupported) {
		return tr(ctx, "err_playlist_unsupported")
	}
	if errors.Is(err, platform.ErrRateLimited) {
		return tr(ctx, "err_rate_limited")
	}
	if errors.Is(err, platform.ErrUnavailable) {
		return tr(ctx, "err_playlist_unavailable")
	}
	if errors.Is(err, platform.ErrNotFound) {
		return tr(ctx, "err_playlist_not_found")
	}
	return tr(ctx, "no_results")
}

func isTelegramFileIDInvalid(err error) bool {
	if err == nil {
		return false
	}
	errText := strings.ToLower(fmt.Sprintf("%v", err))
	return strings.Contains(errText, "wrong file identifier") ||
		strings.Contains(errText, "file_id_invalid") ||
		strings.Contains(errText, "invalid file id") ||
		strings.Contains(errText, "wrong remote file identifier")
}

func buildMusicCaption(ctx context.Context, manager platform.Manager, songInfo *botpkg.SongInfo, botName string) string {
	if songInfo == nil {
		return ""
	}

	songNameText := html.EscapeString(songInfo.SongName)
	artistsText := html.EscapeString(songInfo.SongArtists)
	albumText := html.EscapeString(songInfo.SongAlbum)
	songNameHTML := songNameText
	artistsHTML := artistsText
	albumHTML := albumText
	infoParts := make([]string, 0, 2)
	if sizeText := formatFileSize(songInfo.MusicSize + songInfo.EmbPicSize); sizeText != "" {
		infoParts = append(infoParts, sizeText)
	}
	if bitrateText := formatBitrate(songInfo.BitRate); bitrateText != "" {
		infoParts = append(infoParts, bitrateText)
	}
	infoLine := strings.Join(infoParts, " ")
	if infoLine != "" {
		infoLine += "\n"
	}
	tags := strings.Join(formatInfoTags(ctx, manager, songInfo.Platform, songInfo.Quality, songInfo.FileExt), " ")

	if strings.TrimSpace(songInfo.TrackURL) != "" {
		songNameHTML = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(songInfo.TrackURL), songNameText)
	}

	if strings.TrimSpace(songInfo.SongArtistsURLs) != "" {
		artistURLs := strings.Split(songInfo.SongArtistsURLs, ",")
		artists := strings.Split(songInfo.SongArtists, "/")
		var parts []string
		for i, artist := range artists {
			artist = html.EscapeString(strings.TrimSpace(artist))
			if i < len(artistURLs) && strings.TrimSpace(artistURLs[i]) != "" {
				parts = append(parts, fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(strings.TrimSpace(artistURLs[i])), artist))
				continue
			}
			parts = append(parts, artist)
		}
		artistsHTML = strings.Join(parts, " / ")
	}

	if strings.TrimSpace(songInfo.AlbumURL) != "" {
		albumHTML = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(songInfo.AlbumURL), albumText)
	}
	albumLine := ""
	if strings.TrimSpace(songInfo.SongAlbum) != "" {
		albumLine = fmt.Sprintf("%s%s\n", tr(ctx, "album_label"), albumHTML)
	}

	return fmt.Sprintf("<b>「%s」- %s</b>\n%s<blockquote>%s%s\n</blockquote>via @%s",
		songNameHTML,
		artistsHTML,
		albumLine,
		infoLine,
		tags,
		botName,
	)
}

func buildForwardQuery(trackURL, platformName, trackID string) string {
	if strings.TrimSpace(trackURL) != "" {
		return strings.TrimSpace(trackURL)
	}
	trackID = strings.TrimSpace(trackID)
	if trackID == "" {
		return ""
	}
	if strings.TrimSpace(platformName) == "qqmusic" {
		return "qqmusic:" + trackID
	}
	return trackID
}

func buildForwardKeyboard(ctx context.Context, trackURL, platformName, trackID string) *telego.InlineKeyboardMarkup {
	query := buildForwardQuery(trackURL, platformName, trackID)
	if query == "" {
		return nil
	}
	return &telego.InlineKeyboardMarkup{InlineKeyboard: [][]telego.InlineKeyboardButton{
		{{Text: tr(ctx, "send_me_to"), SwitchInlineQuery: &query}},
	}}
}

func buildInlineSendKeyboard(ctx context.Context, platformName, trackID, qualityValue string, requesterID int64) *telego.InlineKeyboardMarkup {
	callbackData := buildInlineSendCallbackData(platformName, trackID, qualityValue, requesterID)
	if callbackData == "" {
		return nil
	}
	return &telego.InlineKeyboardMarkup{InlineKeyboard: [][]telego.InlineKeyboardButton{{
		{Text: tr(ctx, "inline_tap_to_send"), CallbackData: callbackData},
	}}}
}

func buildInlineCollectionOpenKeyboard(ctx context.Context, token string, requesterID int64) *telego.InlineKeyboardMarkup {
	token = strings.TrimSpace(token)
	if token == "" || requesterID == 0 || !isInlineStartToken(token) {
		return nil
	}
	callbackData := fmt.Sprintf("ipl %s open %d", token, requesterID)
	if len(callbackData) > 64 {
		return nil
	}
	return &telego.InlineKeyboardMarkup{InlineKeyboard: [][]telego.InlineKeyboardButton{{
		{Text: tr(ctx, "inline_tap_to_send"), CallbackData: callbackData},
	}}}
}

func buildInlineRandomSendKeyboard(ctx context.Context, requesterID int64) *telego.InlineKeyboardMarkup {
	if requesterID == 0 {
		return nil
	}
	callbackData := fmt.Sprintf("music i random %d", requesterID)
	if len(callbackData) > 64 {
		return nil
	}
	return &telego.InlineKeyboardMarkup{InlineKeyboard: [][]telego.InlineKeyboardButton{{
		{Text: tr(ctx, "inline_tap_to_send"), CallbackData: callbackData},
	}}}
}

func buildInlineSendCallbackData(platformName, trackID, qualityValue string, requesterID int64) string {
	platformName = strings.TrimSpace(platformName)
	trackID = strings.TrimSpace(trackID)
	qualityValue = strings.TrimSpace(qualityValue)
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if requesterID == 0 || !isInlineStartToken(platformName) || !isInlineStartToken(trackID) || !isInlineStartToken(qualityValue) {
		return ""
	}
	data := fmt.Sprintf("music i %s %s %s %d", platformName, trackID, qualityValue, requesterID)
	if len(data) <= 64 {
		return data
	}
	if token := storeInlineCallbackPayload(inlineCallbackPayload{platformName: platformName, trackID: trackID, qualityValue: qualityValue, requesterID: requesterID}); token != "" {
		data = fmt.Sprintf("music it %s", token)
		if len(data) <= 64 {
			return data
		}
	}
	return ""
}

// buildMusicSendCallbackData 构造非 inline 的 "music <platform> <trackID> <quality> <requesterID>"
// 回调数据。直接拼接仅在所有字段都是安全 token(无空格/特殊字符,isInlineStartToken)
// 且总长不超过 Telegram 64 字节上限时使用;否则回退到带 TTL 的 payload store
// (music mt <token>),避免含空格的 trackID 被 strings.Split 错位解析、或超长 trackID
// 静默生成失效按钮(与 inline 路径 buildInlineSendCallbackData 对称)。
func buildMusicSendCallbackData(platformName, trackID, qualityValue string, requesterID int64) string {
	platformName = strings.TrimSpace(platformName)
	trackID = strings.TrimSpace(trackID)
	qualityValue = strings.TrimSpace(qualityValue)
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if platformName == "" || trackID == "" {
		return ""
	}
	if isInlineStartToken(platformName) && isInlineStartToken(trackID) && isInlineStartToken(qualityValue) {
		data := fmt.Sprintf("music %s %s %s %d", platformName, trackID, qualityValue, requesterID)
		if len(data) <= 64 {
			return data
		}
	}
	if token := storeInlineCallbackPayload(inlineCallbackPayload{platformName: platformName, trackID: trackID, qualityValue: qualityValue, requesterID: requesterID}); token != "" {
		data := fmt.Sprintf("music mt %s", token)
		if len(data) <= 64 {
			return data
		}
	}
	return ""
}

func parseEpisodeTrackID(manager platform.Manager, platformName, trackID string) (baseTrackID string, page int, hasExplicitPage bool, ok bool) {
	platformName = strings.TrimSpace(platformName)
	trackID = strings.TrimSpace(trackID)
	if manager == nil || platformName == "" || trackID == "" {
		return "", 0, false, false
	}
	plat := manager.Get(platformName)
	if plat == nil {
		return "", 0, false, false
	}
	resolver, ok := plat.(platform.EpisodeTrackIDResolver)
	if !ok {
		return "", 0, false, false
	}
	baseTrackID, page, hasExplicitPage = resolver.ParseEpisodeTrackID(trackID)
	baseTrackID = strings.TrimSpace(baseTrackID)
	if baseTrackID == "" {
		return "", 0, false, false
	}
	if page <= 0 {
		page = 1
	}
	return baseTrackID, page, hasExplicitPage, true
}

func buildEpisodeTrackID(manager platform.Manager, platformName, baseTrackID string, page int, explicit bool) string {
	platformName = strings.TrimSpace(platformName)
	baseTrackID = strings.TrimSpace(baseTrackID)
	if manager == nil || platformName == "" || baseTrackID == "" {
		return ""
	}
	plat := manager.Get(platformName)
	if plat == nil {
		return ""
	}
	resolver, ok := plat.(platform.EpisodeTrackIDResolver)
	if !ok {
		return ""
	}
	return strings.TrimSpace(resolver.BuildEpisodeTrackID(baseTrackID, page, explicit))
}

func buildEpisodeCollectionID(manager platform.Manager, platformName, baseTrackID string) string {
	platformName = strings.TrimSpace(platformName)
	baseTrackID = strings.TrimSpace(baseTrackID)
	if manager == nil || platformName == "" || baseTrackID == "" {
		return ""
	}
	plat := manager.Get(platformName)
	if plat == nil {
		return ""
	}
	provider, ok := plat.(platform.EpisodeCollectionProvider)
	if !ok {
		return ""
	}
	return strings.TrimSpace(provider.BuildEpisodeCollectionID(baseTrackID))
}

func parseEpisodeCollectionID(manager platform.Manager, platformName, collectionID string) (baseTrackID string, ok bool) {
	platformName = strings.TrimSpace(platformName)
	collectionID = strings.TrimSpace(collectionID)
	if manager == nil || platformName == "" || collectionID == "" {
		return "", false
	}
	plat := manager.Get(platformName)
	if plat == nil {
		return "", false
	}
	provider, ok := plat.(platform.EpisodeCollectionProvider)
	if !ok {
		return "", false
	}
	baseTrackID, ok = provider.ParseEpisodeCollectionID(collectionID)
	baseTrackID = strings.TrimSpace(baseTrackID)
	return baseTrackID, ok && baseTrackID != ""
}

func getSearchFilterProvider(manager platform.Manager, platformName string) (platform.SearchFilterProvider, bool) {
	platformName = strings.TrimSpace(platformName)
	if manager == nil || platformName == "" {
		return nil, false
	}
	plat := manager.Get(platformName)
	if plat == nil {
		return nil, false
	}
	provider, ok := plat.(platform.SearchFilterProvider)
	return provider, ok
}

func resolveSearchFilterEnabled(ctx context.Context, manager platform.Manager, repo botpkg.SongRepository, platformName string, scopeType string, scopeID int64) (enabled bool, supported bool, label string) {
	provider, ok := getSearchFilterProvider(manager, platformName)
	if !ok {
		return false, false, ""
	}
	enabled = provider.SearchFilterDefaultEnabled()
	label = strings.TrimSpace(provider.SearchFilterButtonLabel())
	if repo != nil && scopeID != 0 {
		if val, err := repo.GetPluginSetting(ctx, scopeType, scopeID, strings.TrimSpace(platformName), provider.SearchFilterSettingKey()); err == nil && val != "" {
			enabled = strings.TrimSpace(strings.ToLower(val)) == "on"
		}
	}
	return enabled, true, label
}

func withSearchFilterContext(ctx context.Context, manager platform.Manager, platformName string, enabled bool) context.Context {
	provider, ok := getSearchFilterProvider(manager, platformName)
	if !ok {
		return ctx
	}
	return provider.WithSearchFilter(ctx, enabled)
}

func buildInlineEpisodeShowCallbackData(platformName, trackID, qualityValue string, requesterID int64, page int) string {
	return buildInlineEpisodeCallbackData("s", platformName, trackID, qualityValue, requesterID, page)
}

func buildInlineEpisodeSelectCallbackData(platformName, trackID, qualityValue string, requesterID int64, page int) string {
	return buildInlineEpisodeCallbackData("p", platformName, trackID, qualityValue, requesterID, page)
}

func buildInlineEpisodeNavCallbackData(platformName, trackID, qualityValue string, requesterID int64, page int) string {
	return buildInlineEpisodeCallbackData("n", platformName, trackID, qualityValue, requesterID, page)
}

func buildInlineEpisodeCallbackData(action, platformName, trackID, qualityValue string, requesterID int64, page int) string {
	action = strings.TrimSpace(strings.ToLower(action))
	platformName = strings.TrimSpace(platformName)
	trackID = strings.TrimSpace(trackID)
	qualityValue = strings.TrimSpace(qualityValue)
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if page <= 0 {
		page = 1
	}
	if requesterID == 0 || !isInlineStartToken(action) || !isInlineStartToken(platformName) || !isInlineStartToken(trackID) || !isInlineStartToken(qualityValue) {
		return ""
	}
	data := fmt.Sprintf("music iep %s %s %s %s %d %d", action, platformName, trackID, qualityValue, requesterID, page)
	if len(data) <= 64 {
		return data
	}
	if token := storeInlineCallbackPayload(inlineCallbackPayload{action: action, platformName: platformName, trackID: trackID, qualityValue: qualityValue, requesterID: requesterID, page: page}); token != "" {
		data = fmt.Sprintf("music iet %s", token)
		if len(data) <= 64 {
			return data
		}
	}
	return ""
}

type inlineCallbackPayload struct {
	platformName string
	trackID      string
	qualityValue string
	requesterID  int64
	action       string
	page         int
	storedAt     time.Time
}

type inlineResultPayload struct {
	platformName string
	trackID      string
	qualityValue string
	collectionID string
	storedAt     time.Time
}

// ttlStore is the handler-local spelling of util.TTLCache. It used to be a
// separate map that rescanned every entry under its lock on each Load and
// Store; the shared implementation makes lookups O(1) and bounds the entry
// count, which matters because inline result and favourite tokens mint a fresh
// key on every render and never reuse one.
type ttlStore[V any] = util.TTLCache[V]

func newTTLStore[V any](ttl time.Duration) *ttlStore[V] {
	return util.NewTTLCache[V](ttl, util.TTLCacheDefaultMaxEntries)
}

func newTTLStoreWithCap[V any](ttl time.Duration, maxEntries int) *ttlStore[V] {
	return util.NewTTLCache[V](ttl, maxEntries)
}

type inlineMessageLockEntry struct {
	mu   sync.Mutex
	refs int
}

var inlineMessageLockStore = struct {
	mu    sync.Mutex
	locks map[string]*inlineMessageLockEntry
}{locks: make(map[string]*inlineMessageLockEntry)}

var callbackInFlightStore = struct {
	mu      sync.Mutex
	entries map[string]time.Time
}{entries: make(map[string]time.Time)}

var inlineCallbackPayloads = newTTLStore[inlineCallbackPayload](30 * time.Minute)
var inlineResultPayloads = newTTLStore[inlineResultPayload](30 * time.Minute)

var inlineCallbackTokenCounter uint64
var inlineResultTokenCounter uint64

func withInlineMessageLock(inlineMessageID string, fn func()) {
	if fn == nil {
		return
	}
	inlineMessageID = strings.TrimSpace(inlineMessageID)
	if inlineMessageID == "" {
		fn()
		return
	}

	inlineMessageLockStore.mu.Lock()
	entry := inlineMessageLockStore.locks[inlineMessageID]
	if entry == nil {
		entry = &inlineMessageLockEntry{}
		inlineMessageLockStore.locks[inlineMessageID] = entry
	}
	entry.refs++
	inlineMessageLockStore.mu.Unlock()

	entry.mu.Lock()
	defer func() {
		entry.mu.Unlock()
		inlineMessageLockStore.mu.Lock()
		entry.refs--
		if entry.refs <= 0 {
			delete(inlineMessageLockStore.locks, inlineMessageID)
		}
		inlineMessageLockStore.mu.Unlock()
	}()

	fn()
}

func tryAcquireCallbackInFlight(key string, ttl time.Duration) (release func(), ok bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return func() {}, true
	}
	if ttl <= 0 {
		ttl = 3 * time.Second
	}
	now := time.Now()
	until := now.Add(ttl)

	callbackInFlightStore.mu.Lock()
	for k, exp := range callbackInFlightStore.entries {
		if !exp.After(now) {
			delete(callbackInFlightStore.entries, k)
		}
	}
	if exp, exists := callbackInFlightStore.entries[key]; exists && exp.After(now) {
		callbackInFlightStore.mu.Unlock()
		return nil, false
	}
	callbackInFlightStore.entries[key] = until
	callbackInFlightStore.mu.Unlock()

	released := false
	return func() {
		callbackInFlightStore.mu.Lock()
		defer callbackInFlightStore.mu.Unlock()
		if released {
			return
		}
		released = true
		delete(callbackInFlightStore.entries, key)
	}, true
}

func storeInlineCallbackPayload(payload inlineCallbackPayload) string {
	payload.platformName = strings.TrimSpace(payload.platformName)
	payload.trackID = strings.TrimSpace(payload.trackID)
	payload.qualityValue = strings.TrimSpace(payload.qualityValue)
	payload.action = strings.TrimSpace(strings.ToLower(payload.action))
	if payload.qualityValue == "" {
		payload.qualityValue = "hires"
	}
	if payload.page <= 0 {
		payload.page = 1
	}
	if payload.platformName == "" || payload.trackID == "" || payload.requesterID == 0 {
		return ""
	}
	payload.storedAt = time.Now()
	token := strconv.FormatUint(uint64(time.Now().UnixNano()), 36) + strconv.FormatUint(atomic.AddUint64(&inlineCallbackTokenCounter, 1), 36)
	inlineCallbackPayloads.Store(token, payload)
	return token
}

func storeInlineResultPayload(payload inlineResultPayload) string {
	payload.platformName = strings.TrimSpace(payload.platformName)
	payload.trackID = strings.TrimSpace(payload.trackID)
	payload.qualityValue = strings.TrimSpace(payload.qualityValue)
	payload.collectionID = strings.TrimSpace(payload.collectionID)
	if payload.qualityValue == "" {
		payload.qualityValue = "hires"
	}
	if payload.platformName == "" || (payload.trackID == "" && payload.collectionID == "") {
		return ""
	}
	payload.storedAt = time.Now()
	token := strconv.FormatUint(uint64(time.Now().UnixNano()), 36) + strconv.FormatUint(atomic.AddUint64(&inlineResultTokenCounter, 1), 36)
	inlineResultPayloads.Store(token, payload)
	return token
}

func getInlineCallbackPayload(token string) (inlineCallbackPayload, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return inlineCallbackPayload{}, false
	}
	return inlineCallbackPayloads.Load(token)
}

func getInlineResultPayload(token string) (inlineResultPayload, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return inlineResultPayload{}, false
	}
	return inlineResultPayloads.Load(token)
}

func isAutoLinkDetectEnabled(ctx context.Context, repo botpkg.SongRepository, message *telego.Message) bool {
	if message == nil {
		return true
	}
	if isCommandMessage(message) {
		return true
	}
	if repo == nil {
		return true
	}
	if message.Chat.Type != "private" {
		settings, err := repo.GetGroupSettings(ctx, message.Chat.ID)
		if err != nil || settings == nil {
			return true
		}
		return settings.AutoLinkDetect
	}
	if message.From == nil {
		return true
	}
	settings, err := repo.GetUserSettings(ctx, message.From.ID)
	if err != nil || settings == nil {
		return true
	}
	return settings.AutoLinkDetect
}

func buildInlinePendingResultID(platformName, trackID, qualityValue string) string {
	platformName = strings.TrimSpace(platformName)
	trackID = strings.TrimSpace(trackID)
	qualityValue = strings.TrimSpace(qualityValue)
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if !isInlineStartToken(platformName) || !isInlineStartToken(trackID) || !isInlineStartToken(qualityValue) {
		if token := storeInlineResultPayload(inlineResultPayload{platformName: platformName, trackID: trackID, qualityValue: qualityValue}); token != "" {
			return "pt_" + token
		}
		return fmt.Sprintf("r_%d", time.Now().UnixMicro())
	}
	payload := platformName + "|" + trackID + "|" + qualityValue
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	if encoded == "" {
		if token := storeInlineResultPayload(inlineResultPayload{platformName: platformName, trackID: trackID, qualityValue: qualityValue}); token != "" {
			return "pt_" + token
		}
		return fmt.Sprintf("r_%d", time.Now().UnixMicro())
	}
	id := "p_" + encoded
	if len(id) > 64 {
		if token := storeInlineResultPayload(inlineResultPayload{platformName: platformName, trackID: trackID, qualityValue: qualityValue}); token != "" {
			return "pt_" + token
		}
		return fmt.Sprintf("r_%d", time.Now().UnixMicro())
	}
	return id
}

func buildInlineCachedResultID(platformName, trackID, qualityValue string) string {
	pendingID := buildInlinePendingResultID(platformName, trackID, qualityValue)
	if strings.HasPrefix(pendingID, "p_") {
		return "c_" + strings.TrimPrefix(pendingID, "p_")
	}
	if strings.HasPrefix(pendingID, "r_") {
		return "c_" + strings.TrimPrefix(pendingID, "r_")
	}
	return "c_" + pendingID
}

func buildInlineCollectionResultID(platformName, collectionID, qualityValue string) string {
	platformName = strings.TrimSpace(platformName)
	collectionID = strings.TrimSpace(collectionID)
	qualityValue = strings.TrimSpace(qualityValue)
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if platformName == "" || collectionID == "" {
		return fmt.Sprintf("l_%d", time.Now().UnixMicro())
	}
	payload := platformName + "|" + collectionID + "|" + qualityValue
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	if encoded == "" {
		if token := storeInlineResultPayload(inlineResultPayload{platformName: platformName, collectionID: collectionID, qualityValue: qualityValue}); token != "" {
			return "lt_" + token
		}
		return fmt.Sprintf("l_%d", time.Now().UnixMicro())
	}
	id := "l_" + encoded
	if len(id) > 64 {
		if token := storeInlineResultPayload(inlineResultPayload{platformName: platformName, collectionID: collectionID, qualityValue: qualityValue}); token != "" {
			return "lt_" + token
		}
		return fmt.Sprintf("l_%d", time.Now().UnixMicro())
	}
	return id
}

func parseInlinePendingResultID(resultID string) (platformName, trackID, qualityValue string, ok bool) {
	resultID = strings.TrimSpace(resultID)
	if strings.HasPrefix(resultID, "pt_") {
		payload, found := getInlineResultPayload(strings.TrimPrefix(resultID, "pt_"))
		if !found {
			return "", "", "", false
		}
		qualityValue = strings.TrimSpace(payload.qualityValue)
		if qualityValue == "" {
			qualityValue = "hires"
		}
		platformName = strings.TrimSpace(payload.platformName)
		trackID = strings.TrimSpace(payload.trackID)
		if platformName == "" || trackID == "" {
			return "", "", "", false
		}
		return platformName, trackID, qualityValue, true
	}
	if !strings.HasPrefix(resultID, "p_") {
		return "", "", "", false
	}
	encoded := strings.TrimPrefix(resultID, "p_")
	if encoded == "" {
		return "", "", "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", "", "", false
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) < 2 {
		return "", "", "", false
	}
	platformName = strings.TrimSpace(parts[0])
	trackID = strings.TrimSpace(parts[1])
	if len(parts) >= 3 {
		qualityValue = strings.TrimSpace(parts[2])
	}
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if !isInlineStartToken(platformName) || !isInlineStartToken(trackID) || !isInlineStartToken(qualityValue) {
		return "", "", "", false
	}
	return platformName, trackID, qualityValue, true
}

func parseInlineCollectionResultID(resultID string) (platformName, collectionID, qualityValue string, ok bool) {
	resultID = strings.TrimSpace(resultID)
	if strings.HasPrefix(resultID, "lt_") {
		payload, found := getInlineResultPayload(strings.TrimPrefix(resultID, "lt_"))
		if !found {
			return "", "", "", false
		}
		qualityValue = strings.TrimSpace(payload.qualityValue)
		if qualityValue == "" {
			qualityValue = "hires"
		}
		platformName = strings.TrimSpace(payload.platformName)
		collectionID = strings.TrimSpace(payload.collectionID)
		if platformName == "" || collectionID == "" {
			return "", "", "", false
		}
		return platformName, collectionID, qualityValue, true
	}
	if !strings.HasPrefix(resultID, "l_") {
		return "", "", "", false
	}
	encoded := strings.TrimPrefix(resultID, "l_")
	if encoded == "" {
		return "", "", "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", "", "", false
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) < 2 {
		return "", "", "", false
	}
	platformName = strings.TrimSpace(parts[0])
	collectionID = strings.TrimSpace(parts[1])
	if len(parts) >= 3 {
		qualityValue = strings.TrimSpace(parts[2])
	}
	if qualityValue == "" {
		qualityValue = "hires"
	}
	if platformName == "" || collectionID == "" {
		return "", "", "", false
	}
	return platformName, collectionID, qualityValue, true
}

func formatInfoTags(ctx context.Context, manager platform.Manager, platformName, quality, fileExt string) []string {
	tags := []string{"#" + platformTag(ctx, manager, platformName)}
	if qt := qualityTag(ctx, quality); qt != "" {
		tags = append(tags, "#"+qt)
	}
	if strings.TrimSpace(fileExt) != "" {
		tags = append(tags, "#"+fileExt)
	}
	return tags
}

// qualityTag maps a quality value to its localized hashtag label. Hi-Res uses
// "HiRes" (no hyphen) because Telegram terminates a hashtag at "-". Catalog
// values are single tokens (no spaces) so they stay valid hashtags. Returns ""
// for empty/unknown quality so no tag is emitted.
func qualityTag(ctx context.Context, quality string) string {
	switch strings.TrimSpace(strings.ToLower(quality)) {
	case "standard":
		return tr(ctx, "quality_tag_standard")
	case "high":
		return tr(ctx, "quality_tag_high")
	case "lossless":
		return tr(ctx, "quality_tag_lossless")
	case "hires":
		return "HiRes"
	case "atmos":
		return "DolbyAtmos"
	default:
		return ""
	}
}

func formatFileSize(musicSize int) string {
	if musicSize <= 0 {
		return ""
	}
	return fmt.Sprintf("%.2fMB", float64(musicSize)/1024/1024)
}

func formatBitrate(bitRate int) string {
	if bitRate <= 0 {
		return ""
	}
	return fmt.Sprintf("%.2fkbps", float64(bitRate)/1000)
}

func formatFileInfo(fileExt string, musicSize int) string {
	if musicSize <= 0 || strings.TrimSpace(fileExt) == "" {
		return ""
	}
	return fmt.Sprintf("%s %.2fMB", fileExt, float64(musicSize)/1024/1024)
}

func platformEmoji(manager platform.Manager, platformName string) string {
	meta := resolvePlatformMeta(manager, platformName)
	if strings.TrimSpace(meta.Emoji) != "" {
		return meta.Emoji
	}
	return "🎵"
}

func platformDisplayName(ctx context.Context, manager platform.Manager, platformName string) string {
	if localized := localizedPlatformName(ctx, manager, platformName, "platform_name_"); localized != "" {
		return localized
	}
	meta := resolvePlatformMeta(manager, platformName)
	if strings.TrimSpace(meta.DisplayName) != "" {
		return meta.DisplayName
	}
	return platformName
}

func platformButtonName(ctx context.Context, manager platform.Manager, platformName string) string {
	if localized := localizedPlatformName(ctx, manager, platformName, "platform_button_name_"); localized != "" {
		return localized
	}
	return platformDisplayName(ctx, manager, platformName)
}

func localizedPlatformName(ctx context.Context, manager platform.Manager, platformName, keyPrefix string) string {
	meta := resolvePlatformMeta(manager, platformName)
	canonicalName := strings.ToLower(strings.TrimSpace(meta.Name))
	if canonicalName == "" {
		canonicalName = strings.ToLower(strings.TrimSpace(platformName))
	}
	if canonicalName != "" {
		messageID := keyPrefix + canonicalName
		if localized := strings.TrimSpace(tr(ctx, messageID)); localized != "" && localized != messageID {
			return localized
		}
	}
	return ""
}

func platformTag(ctx context.Context, manager platform.Manager, platformName string) string {
	display := strings.TrimSpace(platformDisplayName(ctx, manager, platformName))
	if display == "" {
		return "music"
	}
	// A hashtag cannot contain spaces — Telegram would cut "#Apple Music" at the
	// space and render "Music" as plain text. Strip internal whitespace so the
	// whole name stays in one tag (e.g. "Apple Music" -> "AppleMusic").
	return strings.Join(strings.Fields(display), "")
}

func resolvePlatformMeta(manager platform.Manager, platformName string) platform.Meta {
	trimmed := strings.TrimSpace(platformName)
	if trimmed == "" {
		return platform.Meta{Name: "", DisplayName: "", Emoji: "🎵"}
	}
	if manager == nil {
		return platform.Meta{Name: trimmed, DisplayName: trimmed, Emoji: "🎵"}
	}
	if meta, ok := manager.Meta(trimmed); ok {
		return meta
	}
	return platform.Meta{Name: trimmed, DisplayName: trimmed, Emoji: "🎵"}
}

func fillSongInfoFromTrack(songInfo *botpkg.SongInfo, track *platform.Track, platformName, trackID string, message *telego.Message) {
	songInfo.Platform = platformName
	songInfo.TrackID = trackID

	if platformName == "netease" {
		if id, err := strconv.Atoi(trackID); err == nil {
			songInfo.MusicID = id
		}
	} else {
		songInfo.MusicID = 0
	}

	songInfo.Duration = int(track.Duration.Seconds())
	songInfo.SongName = track.Title
	songInfo.MetadataLanguage = track.MetadataLanguage

	artistNames := make([]string, 0, len(track.Artists))
	artistIDs := make([]string, 0, len(track.Artists))
	artistURLs := make([]string, 0, len(track.Artists))
	for _, artist := range track.Artists {
		artistNames = append(artistNames, artist.Name)
		artistIDs = append(artistIDs, artist.ID)
		if strings.TrimSpace(artist.URL) != "" {
			artistURLs = append(artistURLs, artist.URL)
		} else {
			artistURLs = append(artistURLs, "")
		}
	}
	songInfo.SongArtists = strings.Join(artistNames, "/")
	songInfo.SongArtistsIDs = strings.Join(artistIDs, ",")
	songInfo.SongArtistsURLs = strings.Join(artistURLs, ",")

	if track.Album != nil {
		songInfo.SongAlbum = track.Album.Title
		if strings.TrimSpace(track.Album.URL) != "" {
			songInfo.AlbumURL = track.Album.URL
		}
		if id, err := strconv.Atoi(track.Album.ID); err == nil {
			songInfo.AlbumID = id
		}
	}
	if strings.TrimSpace(track.URL) != "" {
		songInfo.TrackURL = track.URL
	}
	songInfo.LyricsAvailable = track.LyricsAvailable

	if message != nil {
		songInfo.FromChatID = message.Chat.ID
		if message.Chat.Type == "private" {
			songInfo.FromChatName = message.Chat.Username
		} else {
			songInfo.FromChatName = message.Chat.Title
		}
		if message.From != nil {
			songInfo.FromUserID = message.From.ID
			songInfo.FromUserName = message.From.Username
		}
	}
}

// verifyCachedNeteaseQuality validates a netease cached track's stored quality
// against the live platform API before the cached file is reused.
//
// It is a no-op for non-netease platforms, already-verified records, or when the
// platform/repository are not configured. The live GetDownloadInfo call is
// best-effort: any failure leaves the cache untouched so the caller still sends
// the existing file. When the reported quality matches the cached label the
// record is simply flagged verified; when it differs but the file sizes are
// within 5% (i.e. the same file with a wrong label) the label is corrected and
// flagged verified. A genuine size mismatch is left alone — it likely needs a
// real re-download elsewhere.
func verifyCachedNeteaseQuality(ctx context.Context, manager platform.Manager, repo botpkg.SongRepository, logger botpkg.Logger, cached *botpkg.SongInfo, platformName, trackID, cacheQuality string) {
	if manager == nil || repo == nil || cached == nil {
		return
	}
	if platformName != "netease" || cached.QualityVerified {
		return
	}
	plat := manager.Get("netease")
	if plat == nil {
		return
	}
	q, err := platform.ParseQuality(cacheQuality)
	if err != nil {
		return
	}
	info, err := plat.GetDownloadInfo(ctx, trackID, q)
	if err != nil || info == nil {
		// Best-effort: do not block sending the cached file on a probe failure.
		return
	}
	actualQuality := info.Quality.String()
	if actualQuality == "" || actualQuality == "unknown" {
		return
	}
	if actualQuality == cached.Quality {
		if vErr := repo.VerifyAndUpdateQuality(ctx, platformName, trackID, cached.Quality, cached.Quality); vErr != nil && logger != nil {
			logger.Warn("failed to mark cached quality verified", "platform", platformName, "trackID", trackID, "quality", cached.Quality, "error", vErr)
		}
		cached.QualityVerified = true
		return
	}
	// Quality label differs: when the file sizes are close (<5%) it is the same
	// audio file with a mislabeled quality, so just relabel it. Otherwise the
	// cached file genuinely differs and we leave it for a real re-download.
	cachedSize := int64(cached.MusicSize)
	if info.Size <= 0 || cachedSize <= 0 {
		return
	}
	diff := info.Size - cachedSize
	if diff < 0 {
		diff = -diff
	}
	if float64(diff) >= float64(cachedSize)*0.05 {
		return
	}
	if vErr := repo.VerifyAndUpdateQuality(ctx, platformName, trackID, cached.Quality, actualQuality); vErr != nil {
		if logger != nil {
			logger.Warn("failed to update cached quality", "platform", platformName, "trackID", trackID, "old", cached.Quality, "new", actualQuality, "error", vErr)
		}
		return
	}
	cached.Quality = actualQuality
	cached.QualityVerified = true
}
