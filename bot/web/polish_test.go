package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDownloadStoresTitleAtEnqueue(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	lib := h.srv.opts.Library.(*fakeLibrary)
	lib.hold = make(chan struct{})
	defer close(lib.hold)
	key := map[string]string{apiKeyHeader: testAPIKey}

	resp := h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "77"}, key, nil)
	body := expectStatus(t, resp, http.StatusAccepted, "")
	var job downloadJobDTO
	decodeInto(t, body, &job)
	if job.Title != "T77" {
		t.Fatalf("response title: %s", body)
	}
	id, _ := parseJobID(job.ID)
	row, err := h.store.GetDownloadJob(context.Background(), id)
	if err != nil || row == nil || row.Title != "T77" {
		t.Fatalf("row title not persisted at enqueue: %+v %v", row, err)
	}
	// A fresh server (empty in-memory cache, as after a restart) still
	// shows it.
	h.srv.trackMetaMu.Lock()
	clear(h.srv.trackMeta)
	h.srv.trackMetaMu.Unlock()
	resp = h.do("GET", "/api/downloads/"+job.ID, nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, `"title":"T77"`) {
		t.Fatalf("title lost without cache: %s", body)
	}
}

func TestPlaylistImportFillsCovers(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	fake := h.srv.opts.Platforms.Get("fakelist").(*fakePlaylistPlatform)
	fake.withAlbums = true
	key := map[string]string{apiKeyHeader: testAPIKey}

	// A playlist mixing two albums: each album looked up once.
	resp := h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/mixed"}, key, nil)
	body := expectStatus(t, resp, http.StatusCreated, "")
	var imp struct {
		Playlist playlistDTO       `json:"playlist"`
		Items    []playlistItemDTO `json:"items"`
	}
	decodeInto(t, body, &imp)
	for _, it := range imp.Items {
		want := fmt.Sprintf("https://img.fake/al%d.jpg", (atoiSuffix(it.TrackID)-1)%2+1)
		if it.Track.CoverURL != want {
			t.Fatalf("item %s cover = %q, want %q", it.TrackID, it.Track.CoverURL, want)
		}
	}
	if n := fake.albumLookup.Load(); n != 2 {
		t.Fatalf("album lookups = %d, want 2", n)
	}

	// An album collection uses its own cover, no per-album lookups.
	fake.albumLookup.Store(0)
	resp = h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/album:9"}, key, nil)
	body = expectStatus(t, resp, http.StatusCreated, "")
	imp.Items = nil
	decodeInto(t, body, &imp)
	for _, it := range imp.Items {
		if it.Track.CoverURL != "https://img.fake/playlist.jpg" {
			t.Fatalf("album item cover = %q", it.Track.CoverURL)
		}
	}
	if n := fake.albumLookup.Load(); n != 0 {
		t.Fatalf("album collection did %d lookups", n)
	}

	// Sync refreshes snapshots of an older playlist that had no covers.
	fake.withAlbums = false
	resp = h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/old"}, key, nil)
	body = expectStatus(t, resp, http.StatusCreated, "")
	imp.Items = nil
	decodeInto(t, body, &imp)
	if imp.Items[0].Track.CoverURL != "" {
		t.Fatalf("precondition: %s", body)
	}
	fake.withAlbums = true
	resp = h.do("POST", fmt.Sprintf("/api/playlists/%d/sync", imp.Playlist.ID), nil, key, nil)
	expectStatus(t, resp, http.StatusOK, "")
	resp = h.do("GET", fmt.Sprintf("/api/playlists/%d", imp.Playlist.ID), nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if strings.Count(body, `"cover_url":"https://img.fake/al`) != 5 {
		t.Fatalf("sync did not fill covers: %s", body)
	}
}

func atoiSuffix(id string) int {
	var n int
	fmt.Sscanf(strings.TrimPrefix(id, "t"), "%d", &n)
	return n
}

func TestDownloadCompletionPublishesPlaylistUpdated(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	resp := h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/pl"}, key, nil)
	body := expectStatus(t, resp, http.StatusCreated, "")
	var imp struct {
		Playlist playlistDTO `json:"playlist"`
	}
	decodeInto(t, body, &imp)

	events := h.do("GET", "/api/events", nil, key, nil)
	defer events.Body.Close()
	waitFor(t, func() bool { return h.srv.events.clientCount() == 1 })
	resp = h.do("POST", "/api/downloads", map[string]string{"platform": "fakelist", "track_id": "t3"}, key, nil)
	expectStatus(t, resp, http.StatusAccepted, "")

	got, _ := readSSE(t, events, 5*time.Second, func(evs []sseEventRecord) bool {
		return eventType(t, evs[len(evs)-1]) == "playlist.updated"
	})
	if len(got) == 0 || eventType(t, got[len(got)-1]) != "playlist.updated" {
		t.Fatalf("no playlist.updated after completion: %+v", got)
	}
	last := got[len(got)-1]
	var v struct {
		Playlist playlistDTO `json:"playlist"`
	}
	decodeInto(t, last.Data, &v)
	if last.Event != "playlist" || v.Playlist.ID != imp.Playlist.ID || v.Playlist.DownloadedCount != 1 {
		t.Fatalf("playlist.updated payload: %s", last.Data)
	}
	// It comes after job.done.
	sawDone := false
	for _, e := range got {
		if eventType(t, e) == "job.done" {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatal("playlist.updated arrived before job.done")
	}
}

func TestSearchResultsSeedJobTitles(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	resp := h.do("GET", "/api/search?q=x&platform=fakedirect", nil, key, nil)
	expectStatus(t, resp, http.StatusOK, "")
	// fakedirect's GetTrack would say "T1"; the search result says "Song".
	resp = h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "1"}, key, nil)
	body := expectStatus(t, resp, http.StatusAccepted, "")
	if !strings.Contains(body, `"title":"Song"`) || !strings.Contains(body, `"artist":"Artist"`) {
		t.Fatalf("job did not take the search result's title: %s", body)
	}
}
