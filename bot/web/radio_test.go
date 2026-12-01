package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/ai"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type fakeRecommender struct {
	mu      sync.Mutex
	prompts []string
	songs   []ai.Suggestion
	err     error
}

func (f *fakeRecommender) Suggest(_ context.Context, _, user string) ([]ai.Suggestion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts = append(f.prompts, user)
	return f.songs, f.err
}

func (h *harness) withRadio(rec *fakeRecommender) {
	h.t.Helper()
	h.withLibrary()
	h.ts.Close()
	h.srv.Close()
	opts := h.srv.opts
	opts.AIFactory = func(ai.Config) (ai.Recommender, error) { return rec, nil }
	upstream := h.upstream.URL
	opts.Platforms.Register(&fakePlatform{
		name: "fakeradio",
		info: func() *platform.DownloadInfo { return &platform.DownloadInfo{URL: upstream + "/direct.mp3", Format: "mp3"} },
		tracks: []platform.Track{
			{ID: "ring", Title: "Song", Artists: []platform.Artist{{Name: "Artist"}}, Duration: 40 * time.Second},
			{ID: "1", Title: "Song", Artists: []platform.Artist{{Name: "Artist"}}, Duration: 3 * time.Minute},
		},
	})
	h.srv = New(opts)
	h.ts = httptestServer(h.t, h.srv)
	h.cfg.values["DefaultPlatform"] = "fakeradio"
	h.cfg.values["AIProvider"] = "anthropic"
	h.cfg.values["AIAPIKey"] = "sk-test"
}

func TestNormalizeAndMatch(t *testing.T) {
	if normalizeName("晴天 (Live)") != "晴天" || normalizeName("Hello, World!") != "helloworld" {
		t.Fatalf("normalize: %q %q", normalizeName("晴天 (Live)"), normalizeName("Hello, World!"))
	}
	hit := &platform.Track{Title: "告白气球（Live）", Artists: []platform.Artist{{Name: "周杰伦"}}}
	if !trackMatches(hit, ai.Suggestion{Title: "告白气球", Artist: "周杰伦 / 方文山"}) {
		t.Fatal("expected match")
	}
	if trackMatches(hit, ai.Suggestion{Title: "告白气球", Artist: "林俊杰"}) {
		t.Fatal("wrong artist matched")
	}
	if trackMatches(hit, ai.Suggestion{Title: "晴天", Artist: "周杰伦"}) {
		t.Fatal("wrong title matched")
	}
	sug := ai.Suggestion{Title: "晴天", Artist: "周杰伦"}
	orig := matchScore(&platform.Track{Title: "晴天", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug)
	medley := matchScore(&platform.Track{Title: "晴天+告白气球", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug)
	live := matchScore(&platform.Track{Title: "晴天 (2011音乐万万岁现场)", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug)
	dj := matchScore(&platform.Track{Title: "晴天 (DJ阿喜版)", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug)
	if sp := matchScore(&platform.Track{Title: "晴天(1.1x版)", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug); sp != 0 {
		t.Fatalf("sped-up version accepted: %d", sp)
	}
	if dj != 0 {
		t.Fatalf("DJ remix accepted: %d", dj)
	}
	if !(orig > live && orig > medley && orig >= 100) {
		t.Fatalf("scores: orig %d live %d dj %d medley %d", orig, live, dj, medley)
	}
	tv := matchScore(&platform.Track{Title: "晴天 (2012四川卫视跨年晚会)", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug)
	tme := matchScore(&platform.Track{Title: "晴天", Artists: []platform.Artist{{Name: "周杰伦"}, {Name: "TME live"}}}, sug)
	if !(orig > tv && orig > tme) {
		t.Fatalf("scores: orig %d tv %d tme %d", orig, tv, tme)
	}
	karaokeAlbum := matchScore(&platform.Track{Title: "晴天", Artists: []platform.Artist{{Name: "周杰伦"}}, Album: &platform.Album{Title: "K歌情人派对"}}, sug)
	ringtone := matchScore(&platform.Track{Title: "晴天", Artists: []platform.Artist{{Name: "周杰伦"}}, Duration: 52 * time.Second}, sug)
	karaoke := matchScore(&platform.Track{Title: "晴天(KARAOKE版)", Artists: []platform.Artist{{Name: "周杰伦"}}}, sug)
	if !(orig > karaokeAlbum && orig > karaoke) || ringtone != 0 {
		t.Fatalf("scores: orig %d karaokeAlbum %d karaoke %d ringtone %d", orig, karaokeAlbum, karaoke, ringtone)
	}
	if acc := matchScore(&platform.Track{Title: "阳光宅男(伴奏)", Artists: []platform.Artist{{Name: "周杰伦"}}}, ai.Suggestion{Title: "阳光宅男", Artist: "周杰伦"}); acc != 0 {
		t.Fatalf("accompaniment accepted: %d", acc)
	}
	if acc := matchScore(&platform.Track{Title: "光年之外(live|伴奏)", Artists: []platform.Artist{{Name: "邓紫棋"}}}, ai.Suggestion{Title: "光年之外", Artist: "邓紫棋"}); acc != 0 {
		t.Fatalf("live accompaniment accepted: %d", acc)
	}
	if medley != 0 {
		t.Fatalf("medley should not count as the song: %d", medley)
	}
}

func TestHistoryAndTaste(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	s := h.login(testListenerPassword)
	post := func(ev, title, artist string) *http.Response {
		return h.do("POST", "/api/history", map[string]any{"platform": "fakedirect", "id": title, "title": title, "artist": artist, "event": ev}, h.csrf(s), s)
	}
	expectStatus(t, post("bogus", "a", "b"), http.StatusBadRequest, "bad_request")
	expectStatus(t, h.do("POST", "/api/history", map[string]any{"event": "play"}, h.csrf(s), s), http.StatusBadRequest, "bad_request")
	for _, e := range [][3]string{
		{"play", "晴天", "周杰伦"}, {"complete", "晴天", "周杰伦"}, {"like", "晴天", "周杰伦"},
		{"skip", "难听的歌", "某人"}, {"dislike", "难听的歌", "某人"}, {"complete", "稻香", "周杰伦"},
	} {
		expectStatus(t, post(e[0], e[1], e[2]), http.StatusNoContent, "")
	}
	var list struct {
		Events []playEventDTO `json:"events"`
	}
	decodeInto(t, expectStatus(t, h.do("GET", "/api/history?limit=2", nil, nil, s), http.StatusOK, ""), &list)
	if len(list.Events) != 2 || list.Events[0].Title != "稻香" {
		t.Fatalf("history list: %+v", list.Events)
	}
	tst, err := h.srv.buildTaste(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(tst.Liked) == 0 || tst.Liked[0].Title != "晴天" || len(tst.Avoid) != 1 || tst.Avoid[0].Title != "难听的歌" {
		t.Fatalf("taste: liked %+v avoid %+v", tst.Liked, tst.Avoid)
	}
	if len(tst.Artists) == 0 || tst.Artists[0].Artist != "周杰伦" {
		t.Fatalf("taste artists: %+v", tst.Artists)
	}
}

func TestRadioNextVerifiesSuggestions(t *testing.T) {
	h := newHarness(t)
	rec := &fakeRecommender{songs: []ai.Suggestion{
		{Title: "Song", Artist: "Artist", Reason: "相近"},
		{Title: "Made Up", Artist: "Nobody"},
		{Title: "Song", Artist: "Artist"}, // duplicate in the same batch
	}}
	h.withRadio(rec)
	s := h.login(testListenerPassword)

	var st map[string]any
	decodeInto(t, expectStatus(t, h.do("GET", "/api/radio/status", nil, nil, s), http.StatusOK, ""), &st)
	if st["enabled"] != true {
		t.Fatalf("status: %v", st)
	}

	body := map[string]any{"seed": map[string]any{"type": "track", "title": "晴天", "artist": "周杰伦"}, "count": 3}
	var resp radioResponse
	decodeInto(t, expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusOK, ""), &resp)
	if len(resp.Tracks) != 1 || resp.Tracks[0].Track.Platform != "fakeradio" || resp.Tracks[0].Track.ID != "1" ||
		resp.Tracks[0].Source != "online" || resp.Tracks[0].Reason != "相近" {
		t.Fatalf("tracks: %+v", resp.Tracks)
	}
	if resp.Suggested != 2 || resp.Matched != 1 || resp.Rounds != 2 {
		t.Fatalf("counts: %+v", resp)
	}
	if !strings.Contains(rec.prompts[0], "晴天 — 周杰伦") || !strings.Contains(rec.prompts[1], "Made Up") {
		t.Fatalf("prompts should carry the seed and exclude earlier suggestions:\n%s\n---\n%s", rec.prompts[0], rec.prompts[1])
	}

	// Excluded songs are never returned.
	body["exclude"] = []map[string]string{{"title": "Song", "artist": "Artist"}}
	decodeInto(t, expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusOK, ""), &resp)
	if len(resp.Tracks) != 0 {
		t.Fatalf("excluded song returned: %+v", resp.Tracks)
	}
}

func TestRadioErrors(t *testing.T) {
	h := newHarness(t)
	rec := &fakeRecommender{err: errors.New("AI 接口返回 HTTP 401：invalid key")}
	h.withRadio(rec)
	s := h.login(testListenerPassword)
	body := map[string]any{"seed": map[string]any{"type": "track", "title": "x"}}
	expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusBadGateway, "ai_upstream_error")

	expectStatus(t, h.do("POST", "/api/radio/next", map[string]any{"seed": map[string]any{"type": "bogus"}}, h.csrf(s), s), http.StatusBadRequest, "bad_request")
	// Empty library and no history: a clear message instead of an empty radio.
	expectStatus(t, h.do("POST", "/api/radio/next", map[string]any{"seed": map[string]any{"type": "history"}}, h.csrf(s), s), http.StatusBadRequest, "bad_request")

	h.cfg.values["AIProvider"] = "off"
	expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusServiceUnavailable, "ai_disabled")
}

func TestAIConfigAdmin(t *testing.T) {
	h := newHarness(t)
	h.withRadio(&fakeRecommender{songs: []ai.Suggestion{{Title: "a", Artist: "b"}}})
	admin := h.login(testAdminPassword)
	listener := h.login(testListenerPassword)
	expectStatus(t, h.do("GET", "/api/admin/ai", nil, nil, listener), http.StatusForbidden, "forbidden")

	put := map[string]any{"provider": "openai", "base_url": "https://api.deepseek.com/v1", "model": "deepseek-chat",
		"api_key": "sk-1234567890abcdefXYZW", "proxy": "http://u:p@10.0.0.2:7890"}
	body := expectStatus(t, h.do("PUT", "/api/admin/ai", put, h.csrf(admin), admin), http.StatusOK, "")
	if strings.Contains(body, "sk-1234567890") || strings.Contains(body, "u:p") || !strings.Contains(body, "XYZW") {
		t.Fatalf("snapshot leaks secrets or lacks mask: %s", body)
	}
	if h.cfg.values["AIAPIKey"] != "sk-1234567890abcdefXYZW" || h.cfg.values["AIProxy"] != "http://u:p@10.0.0.2:7890" {
		t.Fatalf("stored: key %q proxy %q", h.cfg.values["AIAPIKey"], h.cfg.values["AIProxy"])
	}
	// Re-saving without key / proxy credentials keeps them.
	expectStatus(t, h.do("PUT", "/api/admin/ai", map[string]any{"model": "deepseek-reasoner", "api_key": "", "proxy": "http://10.0.0.2:7890"}, h.csrf(admin), admin), http.StatusOK, "")
	if h.cfg.values["AIAPIKey"] != "sk-1234567890abcdefXYZW" || h.cfg.values["AIProxy"] != "http://u:p@10.0.0.2:7890" {
		t.Fatalf("lost secrets: key %q proxy %q", h.cfg.values["AIAPIKey"], h.cfg.values["AIProxy"])
	}
	expectStatus(t, h.do("PUT", "/api/admin/ai", map[string]any{"provider": "gemini"}, h.csrf(admin), admin), http.StatusBadRequest, "bad_request")
	h.envLock["AIAPIKey"] = true
	expectStatus(t, h.do("PUT", "/api/admin/ai", map[string]any{"api_key": "new"}, h.csrf(admin), admin), http.StatusConflict, "setting_env_locked")
	h.envLock["AIAPIKey"] = false

	var res map[string]any
	decodeInto(t, expectStatus(t, h.do("POST", "/api/admin/ai/test", nil, h.csrf(admin), admin), http.StatusOK, ""), &res)
	if res["ok"] != true {
		t.Fatalf("test: %v", res)
	}
}

func TestAIHTTPClientNoHeaderTimeoutBehindProxy(t *testing.T) {
	h := newHarness(t)
	h.cfg.values["AIProxy"] = "http://127.0.0.1:7892"
	c, err := h.srv.aiHTTPClient()
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatalf("expected a proxied *http.Transport, got %T", c.Transport)
	}
	if tr.ResponseHeaderTimeout != 0 || c.Timeout != aiTimeout {
		t.Fatalf("header timeout %v, client timeout %v", tr.ResponseHeaderTimeout, c.Timeout)
	}
}

// slowRecommender answers the first call at once and blocks later calls until
// the request context ends, like an AI upstream that hangs.
type slowRecommender struct {
	fakeRecommender
	calls int
}

func (f *slowRecommender) Suggest(ctx context.Context, sys, user string) ([]ai.Suggestion, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.mu.Unlock()
	if n == 1 {
		return f.fakeRecommender.Suggest(ctx, sys, user)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRadioNextStaysWithinBudget(t *testing.T) {
	oldBudget, oldMin := radioBudget, radioSecondRoundMin
	t.Cleanup(func() { radioBudget, radioSecondRoundMin = oldBudget, oldMin })

	h := newHarness(t)
	rec := &slowRecommender{fakeRecommender: fakeRecommender{songs: []ai.Suggestion{{Title: "Song", Artist: "Artist"}}}}
	h.cfg.values["AIProvider"] = "anthropic"
	h.withRadio(&rec.fakeRecommender)
	h.srv.opts.AIFactory = func(ai.Config) (ai.Recommender, error) { return rec, nil }
	s := h.login(testListenerPassword)
	body := map[string]any{"seed": map[string]any{"type": "track", "title": "晴天", "artist": "周杰伦"}, "count": 6}

	// Too little time left for a second round: return what the first found.
	radioBudget, radioSecondRoundMin = 2*time.Second, 30*time.Second
	start := time.Now()
	var resp radioResponse
	decodeInto(t, expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusOK, ""), &resp)
	if el := time.Since(start); el > time.Second {
		t.Fatalf("second round should be skipped, took %v", el)
	}
	if resp.Rounds != 1 || len(resp.Tracks) != 1 {
		t.Fatalf("resp: %+v", resp)
	}

	// A second round that hangs ends at the budget with the partial result.
	rec.calls = 0
	radioBudget, radioSecondRoundMin = 500*time.Millisecond, 0
	start = time.Now()
	decodeInto(t, expectStatus(t, h.do("POST", "/api/radio/next", body, h.csrf(s), s), http.StatusOK, ""), &resp)
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("budget not enforced, took %v", el)
	}
	if resp.Rounds != 2 || len(resp.Tracks) != 1 {
		t.Fatalf("resp: %+v", resp)
	}
}
