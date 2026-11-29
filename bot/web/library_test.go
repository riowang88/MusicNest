package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// ---- fake library ----

// fakeLibrary runs jobs like library.Service does (queued → running with
// progress → completed), writing a small file and a library row instead of
// downloading.
type fakeLibrary struct {
	t     *testing.T
	dir   string
	store *db.Repository
	audio []byte
	// hold, when non-nil, blocks each job after "running" until closed.
	hold chan struct{}
	// exportHold blocks Export until closed; exportErr fails it; exportMeta
	// overrides the exported title/artist.
	exportHold  chan struct{}
	exportErr   error
	exportTitle string
	exportCalls atomic.Int32

	mu   sync.Mutex
	subs []chan library.Event
}

func newFakeLibrary(t *testing.T, store *db.Repository) *fakeLibrary {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, library.IncomingDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	audio := make([]byte, 4096)
	for i := range audio {
		audio[i] = byte(i % 251)
	}
	copy(audio, "ID3")
	return &fakeLibrary{t: t, dir: dir, store: store, audio: audio}
}

func (f *fakeLibrary) Dir() string { return f.dir }

func (f *fakeLibrary) AbsPath(rel string) (string, error) {
	rel = filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
	if rel == "." || rel == "" || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid relative path %q", rel)
	}
	return filepath.Join(f.dir, rel), nil
}

func (f *fakeLibrary) Subscribe(buffer int) (<-chan library.Event, func()) {
	ch := make(chan library.Event, 256)
	f.mu.Lock()
	f.subs = append(f.subs, ch)
	f.mu.Unlock()
	return ch, func() {}
}

func (f *fakeLibrary) emit(job *db.DownloadJobModel, written, total int64, path string) {
	ev := library.Event{
		JobID: job.ID, State: library.JobState(job.State), Platform: job.Platform, TrackID: job.TrackID,
		Quality: job.Quality, Title: job.Title, Artist: job.Artist, Written: written, Total: total,
		Outcome: library.Outcome(job.Outcome), LibraryTrackID: job.LibraryTrackID, Path: path, Error: job.Error, At: time.Now(),
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.subs {
		ch <- ev
	}
}

func (f *fakeLibrary) Cancel(ctx context.Context, id uint) (bool, error) {
	job, err := f.store.GetDownloadJob(ctx, id)
	if err != nil || job == nil {
		return false, err
	}
	job.State = db.DownloadJobCanceled
	if err := f.store.UpdateDownloadJob(ctx, job); err != nil {
		return false, err
	}
	f.emit(job, 0, 0, "")
	return true, nil
}

func (f *fakeLibrary) Enqueue(ctx context.Context, req library.Request) (*db.DownloadJobModel, error) {
	job := &db.DownloadJobModel{Platform: req.Platform, TrackID: req.TrackID, Quality: req.Quality.String(), State: db.DownloadJobQueued, Title: req.Title, Artist: req.Artist}
	if err := f.store.CreateDownloadJob(ctx, job); err != nil {
		return nil, err
	}
	f.emit(job, 0, 0, "")
	jobCopy := *job
	go f.run(&jobCopy)
	return job, nil
}

func (f *fakeLibrary) run(job *db.DownloadJobModel) {
	ctx := context.Background()
	time.Sleep(20 * time.Millisecond)
	job.State = db.DownloadJobRunning
	_ = f.store.UpdateDownloadJob(ctx, job)
	f.emit(job, 0, 0, "")
	if f.hold != nil {
		<-f.hold
		if cur, err := f.store.GetDownloadJob(ctx, job.ID); err != nil || cur == nil || cur.State == db.DownloadJobCanceled {
			return
		}
	}
	total := int64(len(f.audio))
	// Back-to-back progress, as a fast download produces: all of it must
	// reach SSE clients (the hub adds no time throttle of its own).
	for i := int64(1); i <= 4; i++ {
		f.emit(job, total*i/4, total, "")
	}
	time.Sleep(20 * time.Millisecond)

	row, err := f.addTrack(job.Platform, job.TrackID, "Song "+job.TrackID)
	if err != nil {
		job.State, job.Error = db.DownloadJobFailed, err.Error()
	} else {
		job.State, job.Outcome = db.DownloadJobCompleted, string(library.OutcomeDownloaded)
		job.LibraryTrackID, job.Title, job.Artist = row.ID, row.Title, row.Artist
		job.BytesWritten, job.BytesTotal = total, total
	}
	_ = f.store.UpdateDownloadJob(ctx, job)
	path := ""
	if row != nil {
		path = row.RelPath
	}
	f.emit(job, total, total, path)
}

// addTrack writes Artist/Album/NN Title.mp3 (+ .lrc + cover.jpg) and its row.
func (f *fakeLibrary) addTrack(platName, trackID, title string) (*db.LibraryTrackModel, error) {
	rel := "Artist/Album/" + title + ".mp3"
	abs := filepath.Join(f.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(abs, f.audio, 0o644); err != nil {
		return nil, err
	}
	lrcRel := "Artist/Album/" + title + ".lrc"
	if err := os.WriteFile(filepath.Join(f.dir, filepath.FromSlash(lrcRel)), []byte("[ti:x]\n[00:01.50]hello\n[00:01.50]你好\n[00:03.00]world\n"), 0o644); err != nil {
		return nil, err
	}
	coverRel := "Artist/Album/cover.jpg"
	if err := os.WriteFile(filepath.Join(f.dir, filepath.FromSlash(coverRel)), []byte("\xff\xd8\xff\xe0fakejpeg"), 0o644); err != nil {
		return nil, err
	}
	row := &db.LibraryTrackModel{
		Platform: platName, TrackID: trackID, Quality: "lossless", Title: title, Artist: "Artist",
		Album: "Album", AlbumArtist: "Artist", DurationSec: 180, Format: "mp3", SizeBytes: int64(len(f.audio)),
		RelPath: rel, LyricsRelPath: lrcRel, CoverRelPath: coverRel,
	}
	return row, f.store.SaveLibraryTrack(context.Background(), row)
}

// ---- fake playlist platform ----

type fakePlaylistPlatform struct {
	*fakePlatform
	total int
	// failPages makes every request past the first page fail.
	failPages bool
	calls     int
	// withAlbums gives tracks an album id (two albums alternating) but no
	// artwork, and the playlist a cover, to exercise cover filling.
	withAlbums  bool
	albumLookup atomic.Int32
}

func (p *fakePlaylistPlatform) GetAlbum(_ context.Context, id string) (*platform.Album, error) {
	p.albumLookup.Add(1)
	return &platform.Album{ID: id, Title: "Album " + id, CoverURL: "https://img.fake/" + id + ".jpg"}, nil
}

func (p *fakePlaylistPlatform) MatchPlaylistURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host != "playlist.fake" || !strings.HasPrefix(u.Path, "/p/") {
		return "", false
	}
	return strings.TrimPrefix(u.Path, "/p/"), true
}

// GetPlaylist pages like real plugins: without a limit it returns the first
// two tracks, so the importer has to page by offset to get all of them.
func (p *fakePlaylistPlatform) GetPlaylist(ctx context.Context, id string) (*platform.Playlist, error) {
	if id == "missing" {
		return nil, platform.NewNotFoundError(p.name, "playlist", id)
	}
	offset := platform.PlaylistOffsetFromContext(ctx)
	limit := platform.PlaylistLimitFromContext(ctx)
	p.calls++
	if p.failPages && offset > 0 {
		return nil, errors.New("HTTP 504")
	}
	if limit <= 0 {
		limit = 2
	}
	pl := &platform.Playlist{ID: id, Platform: p.name, Title: "Mix " + id, TrackCount: p.total}
	if p.withAlbums {
		pl.CoverURL = "https://img.fake/playlist.jpg"
	}
	for i := offset; i < p.total && i < offset+limit; i++ {
		pl.Tracks = append(pl.Tracks, platform.Track{
			ID: fmt.Sprintf("t%d", i+1), Platform: p.name, Title: fmt.Sprintf("Track %d", i+1),
			Artists: []platform.Artist{{Name: "Artist"}}, Duration: 3 * time.Minute,
		})
		if p.withAlbums {
			pl.Tracks[len(pl.Tracks)-1].Album = &platform.Album{ID: fmt.Sprintf("al%d", i%2+1), Title: "A"}
		}
	}
	return pl, nil
}

// ---- harness helpers ----

func (h *harness) withLibrary() *fakeLibrary {
	h.t.Helper()
	lib := newFakeLibrary(h.t, h.store)
	h.ts.Close()
	h.srv.Close()
	opts := h.srv.opts
	opts.Library = lib
	opts.Data = h.store
	if opts.BrowserDownloadDir == "" {
		opts.BrowserDownloadDir = filepath.Join(h.t.TempDir(), "web-downloads")
	}
	opts.Platforms.Register(&fakePlaylistPlatform{fakePlatform: &fakePlatform{name: "fakelist", info: func() *platform.DownloadInfo {
		return &platform.DownloadInfo{URL: h.upstream.URL + "/direct.mp3", Format: "mp3"}
	}}, total: 5})
	h.srv = New(opts)
	h.srv.events.keepAlive = 50 * time.Millisecond
	h.ts = httptestServer(h.t, h.srv)
	return lib
}

func httptestServer(t *testing.T, srv *Server) *httptest.Server {
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		srv.Close()
		ts.Close()
	})
	return ts
}

func (h *harness) csrf(s *session) map[string]string {
	return map[string]string{csrfHeader: s.csrf}
}

func decodeInto(t *testing.T, body string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}

// sseEventRecord is one parsed SSE frame.
type sseEventRecord struct {
	ID, Event, Data string
}

// readSSE parses frames from an open /api/events response until stop returns
// true or the timeout passes. Comment lines are counted as pings.
func readSSE(t *testing.T, resp *http.Response, timeout time.Duration, stop func([]sseEventRecord) bool) ([]sseEventRecord, int) {
	t.Helper()
	type line struct {
		s   string
		err error
	}
	lines := make(chan line, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- line{s: sc.Text()}
		}
		lines <- line{err: errors.New("eof")}
	}()
	var out []sseEventRecord
	var cur sseEventRecord
	pings := 0
	deadline := time.After(timeout)
	for {
		select {
		case <-deadline:
			return out, pings
		case l := <-lines:
			if l.err != nil {
				return out, pings
			}
			switch {
			case l.s == "":
				if cur.Event != "" {
					out = append(out, cur)
					if stop(out) {
						return out, pings
					}
				}
				cur = sseEventRecord{}
			case strings.HasPrefix(l.s, ": ping"):
				pings++
			case strings.HasPrefix(l.s, "id: "):
				cur.ID = strings.TrimPrefix(l.s, "id: ")
			case strings.HasPrefix(l.s, "event: "):
				cur.Event = strings.TrimPrefix(l.s, "event: ")
			case strings.HasPrefix(l.s, "data: "):
				cur.Data = strings.TrimPrefix(l.s, "data: ")
			}
		}
	}
}

func eventType(t *testing.T, e sseEventRecord) string {
	var v struct {
		Type string `json:"type"`
	}
	decodeInto(t, e.Data, &v)
	return v.Type
}

// ---- tests ----

func TestLibraryEndpointsDisabledWithoutLibrary(t *testing.T) {
	h := newHarness(t)
	resp := h.do("GET", "/api/library/tracks", nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	expectStatus(t, resp, http.StatusServiceUnavailable, "library_disabled")
}

func TestDownloadEnqueueStreamsSSEToCompletion(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}

	events := h.do("GET", "/api/events", nil, key, nil)
	if events.StatusCode != http.StatusOK {
		t.Fatalf("events: %d %s", events.StatusCode, readBody(t, events))
	}
	defer events.Body.Close()
	for k, want := range map[string]string{"Content-Type": "text/event-stream; charset=utf-8", "X-Accel-Buffering": "no", "Cache-Control": "no-cache, no-transform"} {
		if got := events.Header.Get(k); got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
	// Wait until the stream is registered before enqueueing.
	waitFor(t, func() bool { return h.srv.events.clientCount() == 1 })

	resp := h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "42", "quality": "lossless"}, key, nil)
	body := expectStatus(t, resp, http.StatusAccepted, "")
	var job downloadJobDTO
	decodeInto(t, body, &job)
	if !strings.HasPrefix(job.ID, "j_") || job.Status != "queued" || job.Quality != "lossless" {
		t.Fatalf("unexpected job: %s", body)
	}

	got, pings := readSSE(t, events, 5*time.Second, func(evs []sseEventRecord) bool {
		return eventType(t, evs[len(evs)-1]) == "library.added"
	})
	var types []string
	for _, e := range got {
		types = append(types, eventType(t, e))
	}
	want := []string{"job.queued", "job.started", "job.progress", "job.progress", "job.progress", "job.progress", "job.done", "library.added"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("event types = %v, want %v", types, want)
	}
	if pings == 0 {
		t.Log("no ping seen within the run (keepalive 50ms); not fatal")
	}
	var done struct {
		Job downloadJobDTO `json:"job"`
	}
	decodeInto(t, got[6].Data, &done)
	if done.Job.ID != job.ID || done.Job.Status != "done" || done.Job.LibraryTrackID == nil || done.Job.Path != "Artist/Album/Song 42.mp3" {
		t.Fatalf("done event: %s", got[6].Data)
	}
	var p1 struct {
		Job downloadJobDTO `json:"job"`
	}
	decodeInto(t, got[2].Data, &p1)
	if p1.Job.Progress.Written != int64(len(h.srv.opts.Library.(*fakeLibrary).audio))/4 || p1.Job.Status != "running" {
		t.Fatalf("first progress event: %s", got[2].Data)
	}
	var queued struct {
		Job downloadJobDTO `json:"job"`
	}
	decodeInto(t, got[0].Data, &queued)
	if got[0].Event != "job" || got[7].Event != "library" {
		t.Fatalf("event names: %q %q", got[0].Event, got[7].Event)
	}

	// Last-Event-ID replays what came after the given id.
	replay := h.do("GET", "/api/events", nil, map[string]string{apiKeyHeader: testAPIKey, "Last-Event-ID": got[5].ID}, nil)
	defer replay.Body.Close()
	again, _ := readSSE(t, replay, 2*time.Second, func(evs []sseEventRecord) bool { return len(evs) == 2 })
	if len(again) != 2 || again[0].ID != got[6].ID || again[1].ID != got[7].ID {
		t.Fatalf("replay = %+v", again)
	}

	// The job is listed as done; the library lists the track.
	resp = h.do("GET", "/api/downloads/"+job.ID, nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	decodeInto(t, body, &job)
	if job.Status != "done" || job.Title != "Song 42" || job.Album != "Album" {
		t.Fatalf("job after completion: %s", body)
	}
	resp = h.do("GET", "/api/downloads?status=done", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, job.ID) {
		t.Fatalf("done list misses job: %s", body)
	}
	resp = h.do("GET", "/api/downloads?status=failed", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if strings.Contains(body, job.ID) {
		t.Fatalf("failed list has done job: %s", body)
	}
	resp = h.do("GET", "/api/library/tracks?q=song", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var list struct {
		Tracks []libraryTrackDTO `json:"tracks"`
		Total  int               `json:"total"`
	}
	decodeInto(t, body, &list)
	if list.Total != 1 || list.Tracks[0].Path != "Artist/Album/Song 42.mp3" || !list.Tracks[0].HasLyrics || !list.Tracks[0].HasCover {
		t.Fatalf("library list: %s", body)
	}

	// Disconnecting a client unregisters it.
	events.Body.Close()
	replay.Body.Close()
	waitFor(t, func() bool { return h.srv.events.clientCount() == 0 })
}

func TestSSEHeartbeatAndShutdown(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	events := h.do("GET", "/api/events", nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	defer events.Body.Close()
	_, pings := readSSE(t, events, 300*time.Millisecond, func([]sseEventRecord) bool { return false })
	if pings == 0 {
		t.Fatal("no keepalive ping")
	}
	h.srv.Close()
	waitFor(t, func() bool { return h.srv.events.clientCount() == 0 })
}

func TestDownloadCancelRetryAndDelete(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	lib.hold = make(chan struct{})
	admin := h.login(testAdminPassword)

	resp := h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "7"}, nil, admin)
	expectStatus(t, resp, http.StatusForbidden, "csrf_failed")

	resp = h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "7"}, h.csrf(admin), admin)
	body := expectStatus(t, resp, http.StatusAccepted, "")
	var job downloadJobDTO
	decodeInto(t, body, &job)
	if job.Quality != "lossless" { // WebDefaultQuality
		t.Fatalf("default quality: %s", body)
	}
	resp = h.do("POST", "/api/downloads/"+job.ID+"/retry", nil, h.csrf(admin), admin)
	expectStatus(t, resp, http.StatusConflict, "job_active")

	resp = h.do("DELETE", "/api/downloads/"+job.ID, nil, h.csrf(admin), admin)
	expectStatus(t, resp, http.StatusNoContent, "")
	resp = h.do("GET", "/api/downloads/"+job.ID, nil, nil, admin)
	body = expectStatus(t, resp, http.StatusOK, "")
	decodeInto(t, body, &job)
	if job.Status != "canceled" || job.Error == nil || job.Error.Code != "canceled" {
		t.Fatalf("after cancel: %s", body)
	}

	resp = h.do("POST", "/api/downloads/"+job.ID+"/retry", nil, h.csrf(admin), admin)
	body = expectStatus(t, resp, http.StatusAccepted, "")
	var retried downloadJobDTO
	decodeInto(t, body, &retried)
	if retried.ID == job.ID || retried.TrackID != "7" {
		t.Fatalf("retry: %s", body)
	}
	close(lib.hold)

	// A finished job is removed from the list.
	resp = h.do("DELETE", "/api/downloads/"+job.ID, nil, h.csrf(admin), admin)
	expectStatus(t, resp, http.StatusNoContent, "")
	resp = h.do("GET", "/api/downloads/"+job.ID, nil, nil, admin)
	expectStatus(t, resp, http.StatusNotFound, "not_found")

	resp = h.do("POST", "/api/downloads", map[string]string{"track_id": "7"}, h.csrf(admin), admin)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")
	resp = h.do("POST", "/api/downloads", map[string]string{"platform": "nope", "track_id": "7"}, h.csrf(admin), admin)
	expectStatus(t, resp, http.StatusNotFound, "not_found")
}

func TestLibraryStreamRangeCoverLyricsAndPlayHit(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	row, err := lib.addTrack("fakedirect", "1", "Local")
	if err != nil {
		t.Fatal(err)
	}
	key := map[string]string{apiKeyHeader: testAPIKey}
	id := fmt.Sprint(row.ID)

	resp := h.do("GET", "/api/library/tracks/"+id+"/stream?key="+testAPIKey, nil, map[string]string{"Range": "bytes=100-199"}, nil)
	body := expectStatus(t, resp, http.StatusPartialContent, "")
	if body != string(lib.audio[100:200]) {
		t.Fatalf("range body mismatch (%d bytes)", len(body))
	}
	if got := resp.Header.Get("Content-Range"); got != fmt.Sprintf("bytes 100-199/%d", len(lib.audio)) {
		t.Fatalf("Content-Range = %q", got)
	}
	if resp.Header.Get("Content-Type") != "audio/mpeg" || resp.Header.Get("ETag") == "" || resp.Header.Get("Last-Modified") == "" {
		t.Fatalf("headers: %v", resp.Header)
	}
	etag := resp.Header.Get("ETag")

	resp = h.do("GET", "/api/library/tracks/"+id+"/stream", nil, map[string]string{apiKeyHeader: testAPIKey, "Range": fmt.Sprintf("bytes=%d-", len(lib.audio)+10)}, nil)
	readBody(t, resp)
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("unsatisfiable range: %d", resp.StatusCode)
	}
	resp = h.do("GET", "/api/library/tracks/"+id+"/stream", nil, map[string]string{apiKeyHeader: testAPIKey, "If-None-Match": etag}, nil)
	readBody(t, resp)
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match: %d", resp.StatusCode)
	}

	resp = h.do("GET", "/api/library/tracks/"+id+"/cover", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if resp.Header.Get("Content-Type") != "image/jpeg" || !strings.HasPrefix(body, "\xff\xd8") {
		t.Fatalf("cover: %q %v", body, resp.Header)
	}

	resp = h.do("GET", "/api/library/tracks/"+id+"/lyrics", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, "[00:01.50]hello") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("lrc: %q", body)
	}
	resp = h.do("GET", "/api/library/tracks/"+id+"/lyrics?format=json", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var lines struct {
		Lines []lyricLineDTO `json:"lines"`
	}
	decodeInto(t, body, &lines)
	if len(lines.Lines) != 2 || lines.Lines[0].TimeMS != 1500 || lines.Lines[0].Text != "hello" || lines.Lines[0].Translation != "你好" || lines.Lines[1].TimeMS != 3000 {
		t.Fatalf("json lyrics: %s", body)
	}
	// Online lyrics endpoint prefers the library sidecar.
	resp = h.do("GET", "/api/lyrics/fakedirect/1?format=json", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if resp.Header.Get("X-MusicNest-Lyrics-Source") != "library" || !strings.Contains(body, "hello") {
		t.Fatalf("online lyrics via library: %s", body)
	}
	resp = h.do("GET", "/api/lyrics/fakedirect/2", nil, key, nil)
	expectStatus(t, resp, http.StatusConflict, "not_supported") // fake platform has no lyrics

	// /api/play serves the library copy, with Range.
	resp = h.do("GET", "/api/play/fakedirect/1?key="+testAPIKey, nil, map[string]string{"Range": "bytes=0-2"}, nil)
	body = expectStatus(t, resp, http.StatusPartialContent, "")
	if body != "ID3" || resp.Header.Get(playModeHeader) != "library" {
		t.Fatalf("play library hit: %q %v", body, resp.Header)
	}
	// Not in the library: online path (302 direct) as before.
	resp = h.do("GET", "/api/play/fakedirect/2?key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
	// File gone: falls back to online playback instead of 404.
	if err := os.Remove(filepath.Join(lib.dir, filepath.FromSlash(row.RelPath))); err != nil {
		t.Fatal(err)
	}
	resp = h.do("GET", "/api/play/fakedirect/1?key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
}

func TestLibraryPathTraversalRejected(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}

	outside := filepath.Join(filepath.Dir(lib.dir), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib.dir, library.IncomingDirName, "partial.mp3"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(lib.dir, "link.mp3")); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"dotdot":   "../secret.txt",
		"absolute": outside,
		"incoming": library.IncomingDirName + "/partial.mp3",
		"symlink":  "link.mp3",
	}
	for name, rel := range cases {
		row := &db.LibraryTrackModel{Platform: "fakedirect", TrackID: "evil-" + name, RelPath: rel, Format: "mp3", LyricsRelPath: rel, CoverRelPath: rel}
		if err := h.store.SaveLibraryTrack(context.Background(), row); err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"/stream", "/cover", "/lyrics"} {
			resp := h.do("GET", fmt.Sprintf("/api/library/tracks/%d%s", row.ID, suffix), nil, key, nil)
			body := readBody(t, resp)
			if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
				t.Fatalf("%s%s: status %d body %q", name, suffix, resp.StatusCode, body)
			}
			if strings.Contains(body, "secret") || strings.Contains(body, "partial") {
				t.Fatalf("%s%s leaked file content", name, suffix)
			}
		}
		// /api/play must not serve it either; it falls back to online.
		resp := h.do("GET", "/api/play/fakedirect/evil-"+name+"?key="+testAPIKey, nil, nil, nil)
		body := readBody(t, resp)
		if strings.Contains(body, "secret") || resp.Header.Get(playModeHeader) == "library" {
			t.Fatalf("play served unsafe path for %s", name)
		}
	}
	resp := h.do("GET", "/api/library/tracks/abc/stream", nil, key, nil)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")
}

func TestLibraryDeleteIsAdminOnly(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	row, err := lib.addTrack("fakedirect", "9", "Gone")
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/library/tracks/%d?delete_file=true", row.ID)

	resp := h.do("DELETE", path, nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	expectStatus(t, resp, http.StatusForbidden, "forbidden")
	listener := h.login(testListenerPassword)
	resp = h.do("DELETE", path, nil, h.csrf(listener), listener)
	expectStatus(t, resp, http.StatusForbidden, "forbidden")

	admin := h.login(testAdminPassword)
	resp = h.do("DELETE", path, nil, h.csrf(admin), admin)
	expectStatus(t, resp, http.StatusNoContent, "")
	if _, err := os.Stat(filepath.Join(lib.dir, filepath.FromSlash(row.RelPath))); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(lib.dir, "Artist")); !os.IsNotExist(err) {
		t.Fatalf("empty artist dir not pruned: %v", err)
	}
	resp = h.do("GET", fmt.Sprintf("/api/library/tracks/%d", row.ID), nil, nil, admin)
	expectStatus(t, resp, http.StatusNotFound, "not_found")
}

func TestPlaylistImportDownloadAndM3U8(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}

	resp := h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/abc"}, key, nil)
	body := expectStatus(t, resp, http.StatusCreated, "")
	var imported struct {
		Playlist playlistDTO       `json:"playlist"`
		Items    []playlistItemDTO `json:"items"`
	}
	decodeInto(t, body, &imported)
	if imported.Playlist.Name != "Mix abc" || imported.Playlist.ItemCount != 5 || len(imported.Items) != 5 || imported.Playlist.Source == nil {
		t.Fatalf("import: %s", body)
	}
	if imported.Items[4].Track.Title != "Track 5" || imported.Items[4].LibraryTrackID != nil {
		t.Fatalf("items: %s", body)
	}
	pid := fmt.Sprint(imported.Playlist.ID)

	// One track is already in the library: it is skipped.
	if _, err := lib.addTrack("fakelist", "t1", "Track 1"); err != nil {
		t.Fatal(err)
	}
	resp = h.do("POST", "/api/playlists/"+pid+"/download", map[string]string{"quality": "high"}, key, nil)
	body = expectStatus(t, resp, http.StatusAccepted, "")
	var dl struct {
		Jobs    []downloadJobDTO `json:"jobs"`
		Skipped int              `json:"skipped"`
	}
	decodeInto(t, body, &dl)
	if len(dl.Jobs) != 4 || dl.Skipped != 1 || dl.Jobs[0].Title == "" {
		t.Fatalf("download: %s", body)
	}
	waitFor(t, func() bool {
		resp := h.do("GET", "/api/playlists/"+pid, nil, key, nil)
		var v struct {
			Playlist playlistDTO `json:"playlist"`
		}
		decodeInto(t, readBody(t, resp), &v)
		return v.Playlist.DownloadedCount == 5
	})

	// Manual item that is not downloaded counts as missing.
	resp = h.do("POST", "/api/playlists/"+pid+"/items", map[string]any{"items": []map[string]string{{"platform": "fakedirect", "track_id": "55"}}}, key, nil)
	expectStatus(t, resp, http.StatusOK, "")

	resp = h.do("GET", "/api/playlists/"+pid+"/m3u8", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "audio/x-mpegurl") {
		t.Fatalf("m3u8 content type %q", resp.Header.Get("Content-Type"))
	}
	wantLines := []string{
		"#EXTM3U",
		"#PLAYLIST:Mix abc",
		"#EXTINF:180,Artist - Track 1",
		"../Artist/Album/Track 1.mp3",
		"#EXTINF:180,Artist - Song t2",
		"../Artist/Album/Song t2.mp3",
	}
	got := strings.Split(strings.TrimSpace(body), "\n")
	if len(got) != 2+2*5 {
		t.Fatalf("m3u8 lines = %d:\n%s", len(got), body)
	}
	for i, w := range wantLines {
		if got[i] != w {
			t.Fatalf("m3u8 line %d = %q, want %q\n%s", i, got[i], w, body)
		}
	}

	resp = h.do("POST", "/api/playlists/"+pid+"/export", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var exp struct {
		Path    string `json:"path"`
		Entries int    `json:"entries"`
		Missing int    `json:"missing"`
	}
	decodeInto(t, body, &exp)
	if exp.Path != "Playlists/Mix abc.m3u8" || exp.Entries != 5 || exp.Missing != 1 {
		t.Fatalf("export: %s", body)
	}
	written, err := os.ReadFile(filepath.Join(lib.dir, "Playlists", "Mix abc.m3u8"))
	if err != nil {
		t.Fatal(err)
	}
	// Every entry must resolve relative to the playlist file.
	for _, l := range strings.Split(string(written), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if _, err := os.Stat(filepath.Join(lib.dir, "Playlists", filepath.FromSlash(l))); err != nil {
			t.Fatalf("entry %q does not resolve: %v", l, err)
		}
	}
}

func TestPlaylistCRUDSyncAndOrder(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}

	resp := h.do("POST", "/api/playlists", map[string]string{"name": "通勤"}, key, nil)
	body := expectStatus(t, resp, http.StatusCreated, "")
	var local playlistDTO
	decodeInto(t, body, &local)
	lid := fmt.Sprint(local.ID)
	if local.Source != nil {
		t.Fatalf("local playlist has source: %s", body)
	}
	resp = h.do("POST", "/api/playlists/"+lid+"/sync", nil, key, nil)
	expectStatus(t, resp, http.StatusConflict, "not_supported")

	resp = h.do("POST", "/api/playlists/"+lid+"/items", map[string]any{"items": []map[string]string{
		{"platform": "fakedirect", "track_id": "a"}, {"platform": "fakedirect", "track_id": "b"}, {"platform": "fakedirect", "track_id": "c"},
	}}, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var added struct {
		Items []playlistItemDTO `json:"items"`
	}
	decodeInto(t, body, &added)
	if len(added.Items) != 3 || added.Items[0].Track.Title != "Ta" {
		t.Fatalf("add items: %s", body)
	}
	a, b, c := added.Items[0].ID, added.Items[1].ID, added.Items[2].ID
	resp = h.do("PUT", "/api/playlists/"+lid+"/items/order", map[string]any{"item_ids": []uint{c, a}}, key, nil)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")
	resp = h.do("PUT", "/api/playlists/"+lid+"/items/order", map[string]any{"item_ids": []uint{c, a, b}}, key, nil)
	expectStatus(t, resp, http.StatusNoContent, "")
	resp = h.do("DELETE", fmt.Sprintf("/api/playlists/%s/items/%d", lid, a), nil, key, nil)
	expectStatus(t, resp, http.StatusNoContent, "")
	resp = h.do("GET", "/api/playlists/"+lid, nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var detail struct {
		Playlist playlistDTO       `json:"playlist"`
		Items    []playlistItemDTO `json:"items"`
	}
	decodeInto(t, body, &detail)
	if len(detail.Items) != 2 || detail.Items[0].ID != c || detail.Items[1].ID != b || detail.Items[1].Position != 1 {
		t.Fatalf("order after delete: %s", body)
	}
	resp = h.do("PATCH", "/api/playlists/"+lid, map[string]string{"name": "上班"}, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, "上班") {
		t.Fatalf("patch: %s", body)
	}

	// Sync: source shrinks to 3 tracks; manual item survives.
	resp = h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/xyz", "name": "Mine"}, key, nil)
	body = expectStatus(t, resp, http.StatusCreated, "")
	var imp struct {
		Playlist playlistDTO `json:"playlist"`
	}
	decodeInto(t, body, &imp)
	pid := fmt.Sprint(imp.Playlist.ID)
	if imp.Playlist.Name != "Mine" {
		t.Fatalf("name override: %s", body)
	}
	resp = h.do("POST", "/api/playlists/"+pid+"/items", map[string]any{"items": []map[string]string{{"platform": "fakedirect", "track_id": "manual"}}}, key, nil)
	expectStatus(t, resp, http.StatusOK, "")
	h.srv.opts.Platforms.Get("fakelist").(*fakePlaylistPlatform).total = 3
	resp = h.do("POST", "/api/playlists/"+pid+"/sync", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var sync struct {
		Added    int         `json:"added"`
		Removed  int         `json:"removed"`
		Playlist playlistDTO `json:"playlist"`
	}
	decodeInto(t, body, &sync)
	if sync.Added != 0 || sync.Removed != 2 || sync.Playlist.ItemCount != 4 {
		t.Fatalf("sync: %s", body)
	}

	resp = h.do("POST", "/api/playlists/import", map[string]any{"url": "https://example.com/nothing"}, key, nil)
	expectStatus(t, resp, http.StatusNotFound, "not_found")
	resp = h.do("GET", "/api/playlists", nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	if strings.Count(body, `"id"`) != 2 {
		t.Fatalf("list: %s", body)
	}
	resp = h.do("DELETE", "/api/playlists/"+lid, nil, key, nil)
	expectStatus(t, resp, http.StatusNoContent, "")
	resp = h.do("GET", "/api/playlists/"+lid, nil, key, nil)
	expectStatus(t, resp, http.StatusNotFound, "not_found")
}

func TestQuickPlayURLWorksWithKey(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	// "Song" resolves by search on the default platform to fakedirect/1.
	if _, err := lib.addTrack("fakedirect", "1", "Song"); err != nil {
		t.Fatal(err)
	}

	resp := h.do("GET", "/api/quick?q=Song&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
	loc := resp.Header.Get("Location")
	if loc != "/api/play/fakedirect/1?key="+testAPIKey {
		t.Fatalf("Location = %q", loc)
	}
	// A speaker fetches that URL with no headers at all.
	resp = h.do("GET", loc, nil, nil, nil)
	body := expectStatus(t, resp, http.StatusOK, "")
	if body != string(lib.audio) || resp.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("speaker fetch: %d bytes %v", len(body), resp.Header)
	}
	// Without the key the play URL is refused.
	resp = h.do("GET", "/api/play/fakedirect/1", nil, nil, nil)
	expectStatus(t, resp, http.StatusUnauthorized, "unauthorized")

	resp = h.do("GET", "/api/quick?q=Song&format=json&key="+testAPIKey, nil, nil, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var v struct {
		URL       string `json:"url"`
		InLibrary bool   `json:"in_library"`
	}
	decodeInto(t, body, &v)
	if v.URL != h.ts.URL+"/api/play/fakedirect/1?key="+testAPIKey || !v.InLibrary {
		t.Fatalf("json: %s", body)
	}

	// Session callers get a key-less URL.
	listener := h.login(testListenerPassword)
	resp = h.do("GET", "/api/quick?q=Song", nil, nil, listener)
	expectStatus(t, resp, http.StatusFound, "")
	if loc := resp.Header.Get("Location"); strings.Contains(loc, "key=") {
		t.Fatalf("session Location leaks key: %q", loc)
	}

	resp = h.do("GET", "/api/quick?q=Song&action=download&key="+testAPIKey, nil, nil, nil)
	body = expectStatus(t, resp, http.StatusAccepted, "")
	if !strings.Contains(body, `"track_id":"1"`) {
		t.Fatalf("quick download: %s", body)
	}
	resp = h.do("GET", "/api/quick?q=Song&action=dance&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")
}

func TestParseLRCLines(t *testing.T) {
	got := parseLRCLines("[ar:x]\n[00:02.00][00:05.5]chorus\n[00:01.123]first\nuntimed\n[01:00]end\n")
	want := []lyricLineDTO{{TimeMS: 1123, Text: "first"}, {TimeMS: 2000, Text: "chorus"}, {TimeMS: 5500, Text: "chorus"}, {TimeMS: 60000, Text: "end"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met within 5s")
}

func TestPlaylistPartialFetchIsReportedAndSyncKeepsItems(t *testing.T) {
	old := importRetryDelay
	importRetryDelay = time.Millisecond
	t.Cleanup(func() { importRetryDelay = old })
	h := newHarness(t)
	h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	fake := h.srv.opts.Platforms.Get("fakelist").(*fakePlaylistPlatform)

	resp := h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/big"}, key, nil)
	body := expectStatus(t, resp, http.StatusCreated, "")
	var imp struct {
		Playlist         playlistDTO `json:"playlist"`
		Incomplete       bool        `json:"incomplete"`
		SourceTrackCount int         `json:"source_track_count"`
	}
	decodeInto(t, body, &imp)
	if imp.Incomplete || imp.SourceTrackCount != 5 || imp.Playlist.ItemCount != 5 {
		t.Fatalf("complete import: %s", body)
	}

	fake.failPages = true
	fake.calls = 0
	resp = h.do("POST", fmt.Sprintf("/api/playlists/%d/sync", imp.Playlist.ID), nil, key, nil)
	body = expectStatus(t, resp, http.StatusOK, "")
	var sync struct {
		Removed    int         `json:"removed"`
		Incomplete bool        `json:"incomplete"`
		Playlist   playlistDTO `json:"playlist"`
	}
	decodeInto(t, body, &sync)
	if !sync.Incomplete || sync.Removed != 0 || sync.Playlist.ItemCount != 5 {
		t.Fatalf("partial sync must not remove items: %s", body)
	}
	if fake.calls != 1+3 { // first page + 3 attempts at the second
		t.Fatalf("page calls = %d, want 4", fake.calls)
	}

	resp = h.do("POST", "/api/playlists/import", map[string]any{"url": "https://playlist.fake/p/big2"}, key, nil)
	body = expectStatus(t, resp, http.StatusCreated, "")
	decodeInto(t, body, &imp)
	if !imp.Incomplete || imp.Playlist.ItemCount != 2 {
		t.Fatalf("partial import must say so: %s", body)
	}
}

func TestQuickPlaySkipsDRMSources(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	am := h.srv.opts.Platforms.Get("applemusic").(*fakePlatform)
	am.tracks = []platform.Track{{ID: "am1", Title: "Song"}}
	h.cfg.values["DefaultPlatform"] = "applemusic"

	resp := h.do("GET", "/api/quick?q=Song&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/api/play/fakedirect/1?") {
		t.Fatalf("Location = %q, want a playable platform", loc)
	}
	// download may use the DRM source (the pipeline decrypts it).
	resp = h.do("GET", "/api/quick?q=Song&action=download&key="+testAPIKey, nil, nil, nil)
	body := expectStatus(t, resp, http.StatusAccepted, "")
	if !strings.Contains(body, `"platform":"applemusic"`) {
		t.Fatalf("download: %s", body)
	}
	// An explicit platform is honoured.
	resp = h.do("GET", "/api/quick?q=Song&platform=fakereferer&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusNotFound, "not_found") // fakereferer has no tracks
	resp = h.do("GET", "/api/quick?q=Song&platform=nope&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")
}

func TestQuickPlayPicksPlayableHitAndLibraryTerms(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	direct := h.srv.opts.Platforms.Get("fakedirect").(*fakeAccountPlatform)
	// The first hit has no stream (paid / unavailable); the second does.
	direct.tracks = []platform.Track{{ID: "missing", Title: "Song"}, {ID: "2", Title: "Song"}}

	resp := h.do("GET", "/api/quick?q=Song&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/api/play/fakedirect/2?") {
		t.Fatalf("Location = %q, want the playable hit", loc)
	}

	// Every term must match some field; the library copy wins over search.
	if _, err := lib.addTrack("fakedirect", "missing", "Paid Song"); err != nil {
		t.Fatal(err)
	}
	resp = h.do("GET", "/api/quick?q=paid%20artist&key="+testAPIKey, nil, nil, nil)
	expectStatus(t, resp, http.StatusFound, "")
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/api/play/fakedirect/missing?") {
		t.Fatalf("Location = %q, want the library track", loc)
	}
	resp = h.do("GET", resp.Header.Get("Location"), nil, nil, nil)
	expectStatus(t, resp, http.StatusOK, "")
	if resp.Header.Get(playModeHeader) != "library" {
		t.Fatalf("play mode %q", resp.Header.Get(playModeHeader))
	}
	resp = h.do("GET", "/api/library/tracks?q=paid%20nomatch", nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	body := expectStatus(t, resp, http.StatusOK, "")
	if !strings.Contains(body, `"total":0`) {
		t.Fatalf("AND terms: %s", body)
	}
}

func TestClassifyJobError(t *testing.T) {
	cases := map[string]string{
		"library: get download info: platform: content unavailable\nkuwo: terminal media error\nkuwo: paid track (audio resolvers failed)": "unavailable",
		"platform: content unavailable: full audio could not be verified: audio duration 30.000s differs from catalog 200.000s":            "verify_failed",
		"applemusic: widevine license request failed":                                  "drm",
		"library: get download info: platform: authentication required":                "auth_required",
		"kugou: verification required":                                                 "auth_required",
		"platform: rate limit exceeded":                                                "rate_limited",
		`Get "https://cdn": dial tcp: lookup cdn: no such host`:                        "network",
		"download: context deadline exceeded (Client.Timeout exceeded while awaiting)": "network",
		"kuwo: API returned HTTP 504":                                                  "network",
		"library: no free path for x":                                                  "other",
	}
	for msg, want := range cases {
		if got := classifyJobError(msg); got != want {
			t.Errorf("classifyJobError(%q) = %q, want %q", msg, got, want)
		}
	}
}
