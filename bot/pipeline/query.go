package pipeline

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/util"
	"golang.org/x/sync/singleflight"
)

// Resolver turns free-form user input (a link, "platform id", or a keyword)
// into a single platform track.
type Resolver struct {
	Platforms platform.Manager
	// FallbackPlatform is searched right after the primary platform when the
	// query does not name a platform explicitly.
	FallbackPlatform string
	Logger           botpkg.Logger
}

// ResolveQuery resolves args to (platform, trackID). Links and explicit
// "platform id" forms are matched first; otherwise the keyword is searched on
// the primary platform, then the fallback, then every other searchable
// platform, within resolveTrackSearchBudget. defaultPlatform supplies the
// primary platform and is only called when a keyword search is needed; a
// trailing platform option in args overrides it. Playlist links never resolve.
func (r *Resolver) ResolveQuery(ctx context.Context, args string, defaultPlatform func() string) (string, string, bool) {
	args = strings.TrimSpace(args)
	if args == "" || r == nil || r.Platforms == nil {
		return "", "", false
	}

	baseText, platformSuffix, _ := ParseTrailingOptions(args, r.Platforms)
	baseText = strings.TrimSpace(baseText)
	if baseText == "" {
		return "", "", false
	}

	fields := strings.Fields(baseText)
	if len(fields) >= 2 {
		if platformName, ok := ResolvePlatformAlias(r.Platforms, fields[0]); ok {
			candidate := strings.TrimSpace(strings.Join(fields[1:], " "))
			if trackID, matched := MatchPlatformTrack(ctx, r.Platforms, platformName, candidate); matched {
				return platformName, trackID, true
			}
			if candidate == "" {
				return "", "", false
			}
			baseText = candidate
			platformSuffix = platformName
			fields = strings.Fields(baseText)
		}
	}
	if platformSuffix != "" && len(fields) == 1 {
		if r.Platforms.Get(platformSuffix) != nil && !IsBareNumericText(fields[0]) {
			if trackID, matched := MatchPlatformTrack(ctx, r.Platforms, platformSuffix, fields[0]); matched {
				return platformSuffix, trackID, true
			}
		}
	}

	resolvedText := ResolveShortLinkText(ctx, r.Platforms, baseText)
	if _, _, matched := MatchPlaylistURL(ctx, r.Platforms, resolvedText); matched {
		return "", "", false
	}
	if urlStr := ExtractFirstURL(resolvedText); urlStr != "" {
		if plat, id, matched := r.Platforms.MatchURL(urlStr); matched {
			return plat, id, true
		}
	}

	if plat, id, matched := MatchTextTrack(r.Platforms, resolvedText); matched {
		return plat, id, true
	}

	keyword := baseText
	if keyword == "" {
		return "", "", false
	}

	primaryPlatform := ""
	if defaultPlatform != nil {
		primaryPlatform = defaultPlatform()
	}
	if platformSuffix != "" {
		primaryPlatform = platformSuffix
	}
	fallbackPlatform := strings.TrimSpace(r.FallbackPlatform)
	if platformSuffix != "" {
		fallbackPlatform = ""
	}

	order := BuildSearchOrder(r.Platforms, primaryPlatform, fallbackPlatform)
	// The tail of this order is every remaining searchable platform, walked
	// until one answers. It runs on a detached context, so without a budget a
	// single unresolvable keyword could occupy an event worker for as long as
	// the slowest plugin's own client timeout allowed -- ten platforms deep.
	deadline := time.Now().Add(resolveTrackSearchBudget)
	for _, platformName := range order {
		plat := r.Platforms.Get(platformName)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		if time.Now().After(deadline) {
			if r.Logger != nil {
				r.Logger.Warn("keyword resolution budget exhausted", "keyword", keyword, "stopped_at", platformName)
			}
			break
		}
		tracks, err := searchForTrackResolution(ctx, plat, platformName, keyword)
		if err != nil || len(tracks) == 0 {
			continue
		}
		for _, track := range tracks {
			if strings.TrimSpace(track.ID) != "" {
				return platformName, track.ID, true
			}
		}
	}

	return "", "", false
}

// searchForTrackResolution runs one platform's search under its own deadline.
// Only the first usable ID is consumed here, so the result limit is kept small:
// some plugins page or fan out to fill a large limit (soda walks three pages,
// bilibili expands each session), which is pure waste when a single hit ends
// the search.
func searchForTrackResolution(ctx context.Context, plat platform.Platform, platformName, keyword string) ([]platform.Track, error) {
	searchCtx, cancel := context.WithTimeout(ctx, perPlatformSearchTimeout)
	defer cancel()

	limit := min(SearchLimitForPlatform(platformName), resolveTrackSearchLimit)
	return plat.Search(searchCtx, keyword, limit)
}

// BuildSearchOrder returns primary, fallback, then every other searchable
// platform, de-duplicated and with blanks dropped.
func BuildSearchOrder(manager platform.Manager, primary, fallback string) []string {
	seen := make(map[string]struct{})
	add := func(name string, order []string) []string {
		name = strings.TrimSpace(name)
		if name == "" {
			return order
		}
		if _, ok := seen[name]; ok {
			return order
		}
		seen[name] = struct{}{}
		return append(order, name)
	}

	order := make([]string, 0, 4)
	order = add(primary, order)
	order = add(fallback, order)

	for _, name := range SearchPlatforms(manager) {
		order = add(name, order)
	}

	return order
}

// SearchPlatforms lists the registered platforms that support search.
func SearchPlatforms(manager platform.Manager) []string {
	if manager == nil {
		return nil
	}
	names := manager.List()
	results := make([]string, 0, len(names))
	for _, name := range names {
		plat := manager.Get(name)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		results = append(results, name)
	}
	return results
}

const (
	// perPlatformSearchTimeout bounds a single plugin's search. Plugin clients
	// carry their own timeouts of up to 30s, which is far too long to spend on
	// one link in a fallback chain.
	perPlatformSearchTimeout = 6 * time.Second
	// resolveTrackSearchBudget bounds the whole fallback chain.
	resolveTrackSearchBudget = 25 * time.Second
	// resolveTrackSearchLimit is how many results the keyword-resolution path
	// asks for. It only ever consumes the first one with a usable ID, but keeps
	// a few in reserve for plugins that return placeholder rows.
	resolveTrackSearchLimit = 5
)

// Search result limits used by keyword resolution and the bot's search UI.
const (
	DefaultSearchLimit = 48
	NeteaseSearchLimit = 48
)

// SearchLimitForPlatform returns the search page size for a platform.
func SearchLimitForPlatform(platformName string) int {
	if strings.TrimSpace(platformName) == "netease" {
		return NeteaseSearchLimit
	}
	return DefaultSearchLimit
}

func ParseTrailingOptions(text string, manager platform.Manager) (baseText, platformName, quality string) {
	return ParseTrailingOptionsForPlatform(text, manager, "")
}

// ParseTrailingOptionsForPlatform parses the conventional trailing
// "[platform] [quality]" options. platformHint is used by provider-specific
// commands such as /applemusic, where the platform is encoded in the command
// name rather than in the argument string.
func ParseTrailingOptionsForPlatform(text string, manager platform.Manager, platformHint string) (baseText, platformName, quality string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", "", ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", "", ""
	}
	lastIdx := len(fields) - 1
	qualityToken := normalizeQualityToken(strings.ToLower(fields[lastIdx]))
	if qualityToken != "" {
		if _, err := platform.ParseQuality(qualityToken); err == nil {
			candidateFields := fields[:lastIdx]
			if qualityToken != platform.QualityAtmos.String() || atmosOptionTargetsAppleMusic(candidateFields, manager, platformHint) {
				quality = qualityToken
				fields = candidateFields
			}
		}
	}
	if len(fields) > 0 {
		last := NormalizePlatformToken(strings.ToLower(fields[len(fields)-1]))
		if mapped, ok := ResolvePlatformAlias(manager, last); ok {
			platformName = mapped
			fields = fields[:len(fields)-1]
		}
	}
	baseText = strings.TrimSpace(strings.Join(fields, " "))
	return baseText, platformName, quality
}

func atmosOptionTargetsAppleMusic(fields []string, manager platform.Manager, platformHint string) bool {
	if IsAppleMusicPlatform(platformHint) {
		return true
	}
	if resolved, ok := ResolvePlatformAlias(manager, platformHint); ok && IsAppleMusicPlatform(resolved) {
		return true
	}
	if len(fields) == 0 {
		return false
	}

	indexes := []int{0}
	if len(fields) > 1 {
		indexes = append(indexes, len(fields)-1)
	}
	for _, index := range indexes {
		token := NormalizePlatformToken(fields[index])
		if IsAppleMusicPlatform(token) {
			return true
		}
		if resolved, ok := ResolvePlatformAlias(manager, token); ok && IsAppleMusicPlatform(resolved) {
			return true
		}
	}

	if manager == nil {
		return false
	}
	candidate := strings.TrimSpace(strings.Join(fields, " "))
	if candidate == "" {
		return false
	}
	if platformName, _, matched := manager.MatchURL(candidate); matched && IsAppleMusicPlatform(platformName) {
		return true
	}
	if platformName, _, matched := manager.MatchText(candidate); matched && IsAppleMusicPlatform(platformName) {
		return true
	}
	return false
}

var urlMatcher = regexp.MustCompile(`https?://[^\s\x{00A0}\x{2000}-\x{200D}\x{202F}\x{205F}\x{3000}<>"'()（）\[\]{}【】《》「」『』]+`)

func ExtractFirstURL(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	match := urlMatcher.FindString(text)
	return trimURLCandidate(match)
}

func ExtractURLs(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	matches := urlMatcher.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	urls := make([]string, 0, len(matches))
	for _, match := range matches {
		cleaned := trimURLCandidate(match)
		if cleaned != "" {
			urls = append(urls, cleaned)
		}
	}
	return urls
}

func trimURLCandidate(candidate string) string {
	candidate = strings.TrimSpace(candidate)
	for candidate != "" {
		r, size := utf8.DecodeLastRuneInString(candidate)
		if r == utf8.RuneError && size == 1 {
			break
		}
		if !isURLTrailingRune(r) {
			break
		}
		candidate = candidate[:len(candidate)-size]
	}
	return strings.TrimSpace(candidate)
}

func isURLTrailingRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '.', ',', '!', '?', ';', ':', ')', ']', '}', '>', '"', '\'',
		'，', '。', '！', '？', '；', '：', '）', '】', '》', '」', '』', '、':
		return true
	default:
		return false
	}
}

var ShortURLResolver = ResolveShortURL

func ResolveShortLinkText(ctx context.Context, manager platform.Manager, text string) string {
	urlStr := ExtractFirstURL(text)
	if urlStr == "" {
		return text
	}
	resolved, err := ShortURLResolver(ctx, manager, urlStr)
	if err != nil || resolved == "" || resolved == urlStr {
		return text
	}
	return strings.Replace(text, urlStr, resolved, 1)
}

func ExtractResolvedURL(ctx context.Context, manager platform.Manager, text string) string {
	urlStr := ExtractFirstURL(text)
	if urlStr == "" {
		return ""
	}
	resolved, err := ShortURLResolver(ctx, manager, urlStr)
	if err != nil || resolved == "" {
		return urlStr
	}
	return resolved
}

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/132.0.0.0 Safari/537.36"

func applyBrowserHeaders(req *http.Request) {
	if req == nil {
		return
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
}

const (
	// shortURLCacheTTL bounds how long a resolved short link is reused. Short
	// link redirects are effectively immutable, so this is generous.
	shortURLCacheTTL = 30 * time.Minute
	// shortURLFailureTTL is deliberately short: a failure should not be pinned
	// for half an hour, but retrying it on every router predicate turns one
	// unreachable host into a pile-up of 8s timeouts.
	shortURLFailureTTL  = 30 * time.Second
	shortURLCacheMaxLen = 4096
)

var (
	// A single message is evaluated by several router predicates in sequence,
	// each of which re-resolves the same short link. Memoising here collapses
	// those 3-7 identical round trips into one.
	shortURLCache        = util.NewTTLCache[string](shortURLCacheTTL, shortURLCacheMaxLen)
	shortURLFailureCache = util.NewTTLCache[struct{}](shortURLFailureTTL, shortURLCacheMaxLen)
	shortURLGroup        singleflight.Group

	// Both clients rely on http.DefaultTransport, so they already share one
	// connection pool; hoisting them out of the request path just avoids
	// re-allocating the struct and the CheckRedirect closure per call.
	shortURLNoRedirectClient = &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	shortURLFollowRedirectClient = &http.Client{Timeout: 8 * time.Second}
)

// ResolveShortURL resolves a short link to its target, memoising both outcomes.
// The cache lives here rather than around ShortURLResolver so that tests which
// swap that variable keep exercising their stub on every call.
func ResolveShortURL(ctx context.Context, manager platform.Manager, urlStr string) (string, error) {
	parsed, err := url.Parse(urlStr)
	if err != nil {
		return urlStr, err
	}
	if !ShouldResolveHost(parsed.Hostname(), manager) {
		return urlStr, nil
	}
	if cached, ok := shortURLCache.Load(urlStr); ok {
		return cached, nil
	}
	if _, failed := shortURLFailureCache.Load(urlStr); failed {
		return urlStr, nil
	}

	resolved, err, _ := shortURLGroup.Do(urlStr, func() (any, error) {
		return resolveShortURLUncached(ctx, parsed, urlStr)
	})
	if err != nil {
		shortURLFailureCache.Store(urlStr, struct{}{})
		return urlStr, err
	}
	target, _ := resolved.(string)
	if target == "" {
		shortURLFailureCache.Store(urlStr, struct{}{})
		return urlStr, nil
	}
	shortURLCache.Store(urlStr, target)
	return target, nil
}

func resolveShortURLUncached(ctx context.Context, parsed *url.URL, urlStr string) (string, error) {
	client := shortURLNoRedirectClient
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return urlStr, err
	}
	applyBrowserHeaders(req)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location := strings.TrimSpace(resp.Header.Get("Location"))
			if location != "" {
				if resolved, err := parsed.Parse(location); err == nil {
					return resolved.String(), nil
				}
				return location, nil
			}
		}
		if resp.Request != nil && resp.Request.URL != nil {
			return resp.Request.URL.String(), nil
		}
	}
	client = shortURLFollowRedirectClient
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return urlStr, err
	}
	applyBrowserHeaders(req)
	req.Header.Set("Range", "bytes=0-0")
	resp, err = client.Do(req)
	if err != nil {
		return urlStr, err
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		return resp.Request.URL.String(), nil
	}
	return urlStr, nil
}

func ShouldResolveHost(host string, manager platform.Manager) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || manager == nil {
		return false
	}
	for _, name := range manager.List() {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		provider, ok := plat.(platform.ShortLinkProvider)
		if !ok {
			continue
		}
		for _, domain := range provider.ShortLinkHosts() {
			domain = strings.ToLower(strings.TrimSpace(domain))
			if domain == "" {
				continue
			}
			if host == domain || strings.HasSuffix(host, "."+domain) {
				return true
			}
		}
	}
	return false
}

func MatchPlaylistURL(ctx context.Context, manager platform.Manager, text string) (platformName, playlistID string, matched bool) {
	if manager == nil {
		return "", "", false
	}
	urlStr := ExtractResolvedURL(ctx, manager, text)
	if urlStr == "" {
		return "", "", false
	}
	for _, name := range manager.List() {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		if matcher, ok := plat.(platform.PlaylistURLMatcher); ok {
			if id, ok := matcher.MatchPlaylistURL(urlStr); ok {
				return name, id, true
			}
		}
	}
	return "", "", false
}

func MatchArtistURL(ctx context.Context, manager platform.Manager, text string) (platformName, artistID string, matched bool) {
	if manager == nil {
		return "", "", false
	}
	urlStr := ExtractResolvedURL(ctx, manager, text)
	if urlStr == "" {
		return "", "", false
	}
	for _, name := range manager.List() {
		plat := manager.Get(name)
		if plat == nil {
			continue
		}
		if matcher, ok := plat.(platform.ArtistURLMatcher); ok {
			if id, ok := matcher.MatchArtistURL(urlStr); ok {
				return name, id, true
			}
		}
	}
	return "", "", false
}

func normalizeQualityToken(token string) string {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "low":
		return "standard"
	case "standard", "high", "lossless", "hires":
		return strings.ToLower(strings.TrimSpace(token))
	case "atmos", "dolby-atmos", "dolbyatmos":
		return platform.QualityAtmos.String()
	default:
		return ""
	}
}

func NormalizePlatformToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	return strings.TrimPrefix(token, "@")
}

func IsLikelyIDToken(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	hasDigit := false
	for _, ch := range token {
		switch {
		case ch >= '0' && ch <= '9':
			hasDigit = true
		case ch >= 'a' && ch <= 'z':
		case ch >= 'A' && ch <= 'Z':
		default:
			return false
		}
	}
	return hasDigit
}

func IsBareNumericText(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	for _, ch := range text {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func MatchTextTrack(manager platform.Manager, text string) (platformName, trackID string, matched bool) {
	if manager == nil || IsBareNumericText(text) {
		return "", "", false
	}
	return manager.MatchText(text)
}

func ResolvePlatformAlias(manager platform.Manager, token string) (string, bool) {
	if manager == nil {
		return "", false
	}
	return manager.ResolveAlias(token)
}

func MatchPlatformTrack(ctx context.Context, manager platform.Manager, platformName, text string) (string, bool) {
	if manager == nil {
		return "", false
	}
	platformName = strings.TrimSpace(platformName)
	text = strings.TrimSpace(text)
	if platformName == "" || text == "" {
		return "", false
	}
	if _, _, matched := MatchPlaylistURL(ctx, manager, text); matched {
		return "", false
	}
	resolvedText := ResolveShortLinkText(ctx, manager, text)
	text = strings.TrimSpace(resolvedText)
	plat := manager.Get(platformName)
	if plat == nil {
		return "", false
	}
	if matcher, ok := plat.(platform.URLMatcher); ok {
		if id, ok := matcher.MatchURL(text); ok {
			return id, true
		}
	}
	if matcher, ok := plat.(platform.TextMatcher); ok && !IsBareNumericText(text) {
		if id, ok := matcher.MatchText(text); ok {
			return id, true
		}
	}
	if IsLikelyIDToken(text) && len(text) >= 5 && !IsBareNumericText(text) {
		return text, true
	}
	return "", false
}
