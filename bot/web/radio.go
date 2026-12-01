package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/liuran001/MusicBot-Go/bot/ai"
	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const radioSystemPrompt = `你是一个私人音乐电台的 DJ。根据给出的种子歌曲和听众口味，推荐风格相近、真实存在的歌曲。
规则：
- 只推荐你确定真实存在、能在网易云、QQ音乐、酷狗、酷我或 YouTube Music 搜到的歌曲。拿不准就不要写。
- 歌名和歌手名用原始语言、准确写法：华语歌用中文原名，不要翻译；外语歌用原文。歌名不要加「(Live)」等后缀，除非只有这个版本。
- 不要推荐「已播放 / 要避开」里出现的歌。
- 同一位歌手最多 2 首，整体要有新鲜感，不要全是最热门的几首。
- reason 用一句中文说明为什么推荐（不超过 20 字）。
- 只输出 JSON：{"songs":[{"title":"歌名","artist":"歌手","reason":"理由"}]}`

type radioSeed struct {
	Type     string `json:"type"` // track | playlist | chart | library | history
	Platform string `json:"platform"`
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
}

type radioRequest struct {
	Seed    radioSeed       `json:"seed"`
	Count   int             `json:"count"`
	Exclude []ai.Suggestion `json:"exclude"`
}

type radioTrack struct {
	Track  trackDTO `json:"track"`
	Reason string   `json:"reason,omitempty"`
	Source string   `json:"source"` // library | online
}

type radioResponse struct {
	SeedType  string       `json:"seed_type"`
	Tracks    []radioTrack `json:"tracks"`
	Suggested int          `json:"suggested"`
	Matched   int          `json:"matched"`
	Rounds    int          `json:"rounds"`
}

// ---- name matching ----

// normalizeName lowercases and drops spaces, punctuation and bracketed
// suffixes ("晴天 (Live)" == "晴天").
func normalizeName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, pair := range [][2]string{{"(", ")"}, {"（", "）"}, {"[", "]"}, {"【", "】"}} {
		for {
			i := strings.Index(s, pair[0])
			if i < 0 {
				break
			}
			j := strings.Index(s[i:], pair[1])
			if j < 0 {
				s = s[:i]
				break
			}
			s = s[:i] + s[i+j+len(pair[1]):]
		}
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func splitArtists(s string) []string {
	s = strings.NewReplacer(" feat. ", "/", " ft. ", "/", " & ", "/", "、", "/", ",", "/", "，", "/", ";", "/", " x ", "/").Replace(strings.ToLower(s))
	var out []string
	for _, p := range strings.Split(s, "/") {
		if n := normalizeName(p); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func looseEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.Contains(a, b) || strings.Contains(b, a)
}

// variantMarkers flag covers, live cuts, remixes and other non-original
// versions in a hit's title.
var variantMarkers = []string{"live", "现场", "演唱会", "dj", "remix", "伴奏", "纯音乐", "instrumental", "cover", "翻唱",
	"翻自", "版", "片段", "铃声", "加速", "降调", "倍速", "karaoke", "inst", "demo", "钢琴", "acoustic", "mix", "串烧", "电台", "+",
	"晚会", "卫视", "跨年", "频道", "cctv", "春晚", "tme", "音乐节", "节目"}

// albumVariantMarkers flag albums that hold live, TV, karaoke or compilation
// cuts rather than the studio original.
var albumVariantMarkers = []string{"演唱会", "live", "现场", "卫视", "春晚", "晚会", "音乐汇", "好声音", "歌手", "k歌", "ktv",
	"伴奏", "dj", "remix", "超现场", "音乐会", "跨年", "节目", "热搜", "抖音", "翻唱", "cover"}

func hasAlbumVariantMarker(album string) bool {
	a := strings.ToLower(album)
	for _, m := range albumVariantMarkers {
		if strings.Contains(a, m) {
			return true
		}
	}
	return false
}

// noVocalMarkers mark versions a radio must never queue: accompaniment,
// karaoke, instrumentals, ringtones, clips, DJ remixes and covers. Unlike variantMarkers these
// reject the hit outright instead of lowering its score.
var noVocalMarkers = []string{"伴奏", "karaoke", "ktv", "纯音乐", "instrumental", "inst.", "(inst", "（inst", "off vocal",
	"铃声", "片段", "试听", "钢琴版", "八音盒", "music box",
	// Remixes and covers change the song too much for a radio built on taste.
	"dj", "remix", "翻唱", "翻自", "cover", "串烧", "改编",
	// Sped-up / pitch-shifted uploads ("1.1x版", "加速版").
	"x版", "加速", "降调", "升调", "倍速", "慢速", "0.8x", "1.2x", "1.5x"}

func hasNoVocalMarker(s string) bool {
	l := strings.ToLower(s)
	for _, m := range noVocalMarkers {
		if strings.Contains(l, m) {
			return true
		}
	}
	return false
}

// minRadioTrackDuration drops ringtones and preview clips.
const minRadioTrackDuration = 90 * time.Second

func hasVariantMarker(title string) bool {
	t := strings.ToLower(title)
	for _, m := range variantMarkers {
		if strings.Contains(t, m) {
			return true
		}
	}
	return false
}

// matchScore rates how well a search hit fits the suggested song; 0 means it
// is not that song. Exact titles beat partial ones, the original beats live /
// DJ / cover versions unless the suggestion itself names one.
func matchScore(t *platform.Track, sug ai.Suggestion) int {
	ht, st := normalizeName(t.Title), normalizeName(sug.Title)
	score := 0
	switch {
	case ht != "" && ht == st:
		score = 100
	case looseEqual(ht, st):
		score = 40
	default:
		return 0
	}
	want := splitArtists(sug.Artist)
	if len(want) > 0 {
		artistOK := false
		for i, a := range t.Artists {
			for _, got := range splitArtists(a.Name) {
				for _, w := range want {
					if got == w && i == 0 {
						score += 10
						artistOK = true
					} else if looseEqual(got, w) {
						artistOK = true
					}
				}
			}
		}
		if !artistOK {
			return 0
		}
	}
	if hasNoVocalMarker(t.Title) && !hasNoVocalMarker(sug.Title) {
		return 0
	}
	if t.Album != nil && hasNoVocalMarker(t.Album.Title) && !hasNoVocalMarker(sug.Title) {
		return 0
	}
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		names = append(names, a.Name)
	}
	if (hasVariantMarker(t.Title) || hasVariantMarker(strings.Join(names, " "))) && !hasVariantMarker(sug.Title) {
		score -= 50
	}
	if t.Album != nil && hasAlbumVariantMarker(t.Album.Title) {
		score -= 30
	}
	if t.Duration > 0 && t.Duration < minRadioTrackDuration {
		return 0
	}
	return max(score, 0)
}

// trackMatches reports whether a search hit is the suggested song.
func trackMatches(t *platform.Track, sug ai.Suggestion) bool { return matchScore(t, sug) > 0 }

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// ---- seeds ----

type seedSong struct{ Title, Artist string }

func trackDTOArtist(t trackDTO) string {
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		names = append(names, a.Name)
	}
	return strings.Join(names, " / ")
}

func sample[T any](in []T, n int) []T {
	if len(in) <= n {
		return in
	}
	out := append([]T(nil), in...)
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out[:n]
}

func (s *Server) radioSeeds(ctx context.Context, seed radioSeed) ([]seedSong, string, error) {
	switch seed.Type {
	case "track":
		if strings.TrimSpace(seed.Title) == "" {
			return nil, "", errors.New("seed.title is required for a track seed")
		}
		return []seedSong{{seed.Title, seed.Artist}}, "track", nil
	case "playlist":
		var id uint
		if _, err := fmt.Sscan(seed.ID, &id); err != nil || id == 0 {
			return nil, "", errors.New("seed.id must be a playlist id")
		}
		items, err := s.opts.Data.ListPlaylistItems(ctx, id)
		if err != nil {
			return nil, "", err
		}
		var out []seedSong
		for _, it := range items {
			var t trackDTO
			if json.Unmarshal([]byte(it.TrackJSON), &t) == nil && t.Title != "" {
				out = append(out, seedSong{t.Title, trackDTOArtist(t)})
			}
		}
		if len(out) == 0 {
			return nil, "", errors.New("歌单是空的")
		}
		return sample(out, 15), "playlist", nil
	case "chart":
		platName, _, ok := s.chartProvider(seed.Platform)
		if !ok || strings.TrimSpace(seed.ID) == "" {
			return nil, "", errors.New("seed.platform and seed.id must name a chart")
		}
		page, err := s.chartPage(ctx, platName, strings.TrimSpace(seed.ID), 0, 50)
		if err != nil {
			return nil, "", err
		}
		var out []seedSong
		for _, t := range page.Tracks {
			out = append(out, seedSong{t.Track.Title, trackDTOArtist(t.Track)})
		}
		if len(out) == 0 {
			return nil, "", errors.New("榜单是空的")
		}
		return sample(out, 15), "chart", nil
	case "history", "", "library":
		if seed.Type == "history" || seed.Type == "" {
			if n, _ := s.opts.Data.CountPlayEvents(ctx); n >= 20 {
				return nil, "history", nil
			}
		}
		rows, _, err := s.opts.Data.ListLibraryTracksFiltered(ctx, db.LibraryTrackQuery{Sort: "added", Limit: 300})
		if err != nil {
			return nil, "", err
		}
		var out []seedSong
		for _, r := range rows {
			if r.Title != "" {
				out = append(out, seedSong{r.Title, r.Artist})
			}
		}
		if len(out) == 0 {
			return nil, "", errors.New("还没有播放记录，音乐库也是空的：先播几首歌，或从一首歌开电台")
		}
		return sample(out, 15), "library", nil
	}
	return nil, "", errors.New("seed.type must be track, playlist, library or history")
}

func (s *Server) radioPrompt(seedType string, seeds []seedSong, t *taste, avoid []ai.Suggestion, want int) string {
	var b strings.Builder
	switch seedType {
	case "track":
		b.WriteString("以这首歌开一个电台，推荐风格、情绪相近的歌：\n")
	case "playlist":
		b.WriteString("以这个歌单的风格开一个电台，歌单里的部分歌曲：\n")
	case "chart":
		b.WriteString("以这个排行榜的风格开一个电台（不要只推荐榜单里的歌），榜单里的部分歌曲：\n")
	case "library":
		b.WriteString("听众音乐库里的部分歌曲：\n")
	case "history":
		b.WriteString("根据听众最近的收听口味推荐。\n")
	}
	for _, sd := range seeds {
		fmt.Fprintf(&b, "- %s — %s\n", sd.Title, sd.Artist)
	}
	if t != nil && len(t.Liked) > 0 {
		b.WriteString("\n听众最近喜欢 / 听完的歌：\n")
		for _, x := range t.Liked[:min(len(t.Liked), 15)] {
			fmt.Fprintf(&b, "- %s — %s\n", x.Title, x.Artist)
		}
	}
	if t != nil && len(t.Artists) > 0 {
		names := make([]string, 0, len(t.Artists))
		for _, a := range t.Artists[:min(len(t.Artists), 10)] {
			names = append(names, a.Artist)
		}
		fmt.Fprintf(&b, "\n常听的歌手：%s\n", strings.Join(names, "、"))
	}
	if t != nil && len(t.Avoid) > 0 {
		b.WriteString("\n听众跳过或不喜欢（要避开类似的）：\n")
		for _, x := range t.Avoid[:min(len(t.Avoid), 10)] {
			fmt.Fprintf(&b, "- %s — %s\n", x.Title, x.Artist)
		}
	}
	if len(avoid) > 0 {
		b.WriteString("\n已播放 / 已推荐过，不要重复：\n")
		for _, x := range avoid[:min(len(avoid), 60)] {
			fmt.Fprintf(&b, "- %s — %s\n", x.Title, x.Artist)
		}
	}
	fmt.Fprintf(&b, "\n请推荐 %d 首。", want)
	return b.String()
}

// ---- resolution ----

// resolveSuggestion finds a playable track for a suggestion: the music
// library first, then each search platform in order. Suggestions the model
// made up simply find no match and are dropped.
func (s *Server) resolveSuggestion(ctx context.Context, sug ai.Suggestion) (*radioTrack, bool) {
	// The library is scored like search hits (title, artist, version markers,
	// album, duration): a downloaded clip or live cut must not beat an
	// original found online. An exact original in the library wins outright.
	var best *radioTrack
	bestScore := 0
	if s.libraryEnabled() {
		rows, _, err := s.opts.Data.ListLibraryTracksFiltered(ctx, db.LibraryTrackQuery{Q: sug.Title, Limit: 20})
		if err == nil {
			for _, row := range rows {
				t := platform.Track{Title: row.Title, Artists: []platform.Artist{{Name: row.Artist}},
					Duration: time.Duration(row.DurationSec) * time.Second}
				if row.Album != "" {
					t.Album = &platform.Album{Title: row.Album}
				}
				sc := matchScore(&t, sug)
				if sc <= bestScore {
					continue
				}
				if _, _, err := s.libraryFile(row.RelPath); err != nil {
					continue
				}
				dto := trackDTO{Platform: row.Platform, ID: row.TrackID, Title: row.Title, Artists: []artistDTO{{Name: row.Artist}},
					DurationMS: int64(row.DurationSec) * 1000}
				if row.Album != "" {
					dto.Album = &albumDTO{Title: row.Album}
				}
				best, bestScore = &radioTrack{Track: dto, Reason: sug.Reason, Source: "library"}, sc
			}
		}
		if bestScore >= 100 {
			return best, true
		}
	}
	keyword := strings.TrimSpace(sug.Title + " " + sug.Artist)
	deadline := time.Now().Add(25 * time.Second)
	platformsTried := 0
	for _, name := range s.searchOrder() {
		if _, drm := drmPlatforms[name]; drm {
			continue
		}
		if time.Now().After(deadline) || ctx.Err() != nil || platformsTried >= 3 {
			break
		}
		plat := s.opts.Platforms.Get(name)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, searchPlatformBudget)
		hits, err := plat.Search(sctx, keyword, 10)
		cancel()
		if err != nil {
			continue
		}
		platformsTried++
		type cand struct {
			i     int
			score int
		}
		var cands []cand
		for i := range hits {
			if strings.TrimSpace(hits[i].ID) == "" {
				continue
			}
			if sc := matchScore(&hits[i], sug); sc > bestScore {
				cands = append(cands, cand{i, sc})
			}
		}
		sort.SliceStable(cands, func(a, b int) bool { return cands[a].score > cands[b].score })
		for _, c := range cands[:min(len(cands), 5)] {
			h := &hits[c.i]
			// Some platforms (kuwo) strip version suffixes such as
			// "(KARAOKE版)" or "(铃声)" from search titles; the detail has
			// the full title, so score again on it.
			if detail, err := s.getFetcher().Track(ctx, s.opts.Platforms, name, h.ID); err == nil && detail != nil {
				sc := c.score
				if detail.Title != "" && hasVariantMarker(detail.Title) && !hasVariantMarker(h.Title) && !hasVariantMarker(sug.Title) {
					sc -= 50
				}
				if detail.Album != nil && hasAlbumVariantMarker(detail.Album.Title) && (h.Album == nil || !hasAlbumVariantMarker(h.Album.Title)) {
					sc -= 30
				}
				if detail.Duration > 0 && detail.Duration < minRadioTrackDuration {
					sc = 0
				}
				if (hasNoVocalMarker(detail.Title) || detail.Album != nil && hasNoVocalMarker(detail.Album.Title)) && !hasNoVocalMarker(sug.Title) {
					sc = 0
				}
				if sc <= bestScore || sc <= 0 {
					continue
				}
				c.score = sc
				merged := *h
				if detail.Title != "" && looseEqual(normalizeName(detail.Title), normalizeName(h.Title)) {
					merged.Title = detail.Title // show the real title, suffix included
				}
				if detail.Album != nil && detail.Album.Title != "" {
					merged.Album = detail.Album
				}
				h = &merged
			}
			if !s.radioPlayable(ctx, name, h) {
				continue
			}
			s.rememberTrack(name, h.ID, h)
			best, bestScore = &radioTrack{Track: toTrackDTO(h, name), Reason: sug.Reason, Source: "online"}, c.score
			break
		}
		if bestScore >= 100 {
			break // exact title, matching artist, original version
		}
	}
	return best, best != nil
}

// radioPlayable is playableOnline plus a preview check: when the platform
// reports size and bitrate, the audio they describe must cover most of the
// track. A paid track often resolves to a 30–60 s preview that would
// otherwise pass.
func (s *Server) radioPlayable(ctx context.Context, platName string, t *platform.Track) bool {
	if !s.playableOnline(ctx, platName, t.ID, "") {
		return false
	}
	if t.Duration <= 0 {
		return true
	}
	fallback := s.cfgString("OnlinePlayQuality")
	if fallback == "" {
		fallback = "high"
	}
	quality, err := s.parseQualityOr("", fallback)
	if err != nil {
		return true
	}
	info, err := s.getFetcher().DownloadInfo(ctx, s.opts.Platforms, platName, t.ID, quality) // cached by playableOnline
	if err != nil || info == nil || info.Size <= 0 || info.Bitrate <= 0 {
		return true
	}
	bps := float64(info.Bitrate)
	if bps < 10000 { // kbps
		bps *= 1000
	}
	audio := time.Duration(float64(info.Size) * 8 / bps * float64(time.Second))
	return audio >= t.Duration*6/10
}

func (s *Server) handleRadioStatus(w http.ResponseWriter, r *http.Request) {
	n, _ := s.opts.Data.CountPlayEvents(r.Context())
	provider := s.aiProvider()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":        provider != "" && (s.cfgString("AIAPIKey") != "" || provider == ai.ProviderOpenAI),
		"provider":       provider,
		"history_events": n,
	})
}

// radioBudget caps one /api/radio/next call. It must stay under Cloudflare's
// 100 s proxy timeout: behind a tunnel a slower answer becomes a 524 and the
// client sees a failed refill instead of the tracks found so far.
var radioBudget = 85 * time.Second

// radioSecondRoundMin is the time a second AI round needs to be worth
// starting; with less left the tracks found so far are returned.
var radioSecondRoundMin = 30 * time.Second

func (s *Server) handleRadioNext(w http.ResponseWriter, r *http.Request) {
	var req radioRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	count := req.Count
	if count <= 0 {
		count = 8
	}
	count = min(count, 15)

	rec, err := s.recommender()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "ai_disabled", err.Error())
		return
	}
	if rec == nil {
		writeError(w, http.StatusServiceUnavailable, "ai_disabled", "AI 电台未开启（管理 › AI 电台）")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), radioBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()

	seeds, seedType, err := s.radioSeeds(ctx, req.Seed)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	t, err := s.buildTaste(ctx, 60)
	if err != nil {
		s.logError("radio taste failed", "error", err)
		t = &taste{RecentKey: map[string]struct{}{}}
	}

	seen := map[string]struct{}{}
	for k := range t.RecentKey {
		seen[k] = struct{}{}
	}
	avoid := append([]ai.Suggestion(nil), req.Exclude...)
	for _, x := range req.Exclude {
		seen[songKey(x.Title, x.Artist)] = struct{}{}
	}
	if seedType == "track" {
		seen[songKey(req.Seed.Title, req.Seed.Artist)] = struct{}{}
	}

	resp := radioResponse{SeedType: seedType, Tracks: []radioTrack{}}
	seenIDs := map[string]struct{}{}
	// A second round only when the first one mostly missed: each round costs
	// an AI call plus searches, and the client refills the queue anyway.
	for round := 0; round < 2 && (round == 0 || len(resp.Tracks) < max(2, count/2)); round++ {
		if round > 0 && time.Until(deadline) < radioSecondRoundMin {
			break // not enough time left for another AI call plus searches
		}
		resp.Rounds++
		want := min(20, (count-len(resp.Tracks))*3/2+2)
		sugs, err := rec.Suggest(ctx, radioSystemPrompt, s.radioPrompt(seedType, seeds, t, avoid, want))
		if err != nil {
			if round == 0 {
				writeError(w, http.StatusBadGateway, "ai_upstream_error", err.Error())
				return
			}
			break
		}
		var fresh []ai.Suggestion
		for _, sg := range sugs {
			k := songKey(sg.Title, sg.Artist)
			avoid = append(avoid, sg)
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			fresh = append(fresh, sg)
		}
		resp.Suggested += len(fresh)

		// Resolve concurrently and stop as soon as enough tracks are found:
		// the slowest suggestion (many unplayable candidates) must not hold
		// the whole batch.
		rctx, rcancel := context.WithCancel(ctx)
		found := make(chan *radioTrack, len(fresh))
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		for _, sg := range fresh {
			wg.Add(1)
			go func(sg ai.Suggestion) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-rctx.Done():
					return
				}
				defer func() { <-sem }()
				if rt, ok := s.resolveSuggestion(rctx, sg); ok {
					found <- rt
				}
			}(sg)
		}
		go func() { wg.Wait(); close(found) }()
		for rt := range found {
			id := rt.Track.Platform + "/" + rt.Track.ID
			if _, dup := seenIDs[id]; dup {
				continue
			}
			seenIDs[id] = struct{}{}
			resp.Matched++
			resp.Tracks = append(resp.Tracks, *rt)
			if len(resp.Tracks) >= count {
				rcancel()
				break
			}
		}
		rcancel()
		for range found { // drain so the resolver goroutines can exit
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
