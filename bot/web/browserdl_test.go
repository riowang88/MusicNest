package web

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
)

// Export mimics library.Service.Export: a tagged file in dir, nothing in the
// library.
func (f *fakeLibrary) Export(ctx context.Context, req library.Request, dir string, progress pipeline.ProgressFunc) (*library.ExportResult, error) {
	f.exportCalls.Add(1)
	f.mu.Lock()
	hold, ferr, title := f.exportHold, f.exportErr, f.exportTitle
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if ferr != nil {
		return nil, ferr
	}
	// Work files land in dir too, like the real pipeline.
	work := filepath.Join(dir, "123-work.mp3")
	if err := os.WriteFile(work, []byte("partial"), 0o644); err != nil {
		return nil, err
	}
	total := int64(len(f.audio))
	if progress != nil {
		progress(total/2, total)
		progress(total, total)
	}
	out := filepath.Join(dir, "export-1.mp3")
	if err := os.WriteFile(out, f.audio, 0o644); err != nil {
		return nil, err
	}
	_ = os.Remove(work)
	if title == "" {
		title = "十年: Live?"
	}
	return &library.ExportResult{Path: out, Ext: "mp3", Quality: req.Quality.String(), Title: title, Artist: "陈奕迅", Album: "黑白灰", Size: total}, nil
}

func (f *fakeLibrary) setExport(hold chan struct{}, err error) {
	f.mu.Lock()
	f.exportHold, f.exportErr = hold, err
	f.mu.Unlock()
}

func (b *browserDownloads) setCaps(maxActive int, maxBytes int64) {
	b.mu.Lock()
	b.maxActive, b.maxBytes = maxActive, maxBytes
	b.mu.Unlock()
}

func (h *harness) browserJob(id string) downloadJobDTO {
	h.t.Helper()
	resp := h.do("GET", "/api/downloads/"+id, nil, map[string]string{apiKeyHeader: testAPIKey}, nil)
	var dto downloadJobDTO
	decodeInto(h.t, expectStatus(h.t, resp, http.StatusOK, ""), &dto)
	return dto
}

func (h *harness) startBrowserJob(trackID string) downloadJobDTO {
	h.t.Helper()
	resp := h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": trackID, "quality": "lossless", "target": "browser"}, map[string]string{apiKeyHeader: testAPIKey}, nil)
	var dto downloadJobDTO
	decodeInto(h.t, expectStatus(h.t, resp, http.StatusAccepted, ""), &dto)
	return dto
}

func (h *harness) waitBrowserDone(id string) downloadJobDTO {
	h.t.Helper()
	var dto downloadJobDTO
	waitFor(h.t, func() bool { dto = h.browserJob(id); return dto.Status == "done" || dto.Status == "failed" })
	return dto
}

func listFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func TestBrowserDownloadServesOnceWithoutTouchingLibrary(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	listener := h.login(testListenerPassword)
	libBefore := listFiles(t, lib.dir)

	job := h.startBrowserJob("77")
	if !strings.HasPrefix(job.ID, "b_") || job.Target != "browser" || job.Status != "queued" || job.Quality != "lossless" {
		t.Fatalf("unexpected job: %+v", job)
	}
	job = h.waitBrowserDone(job.ID)
	if job.Status != "done" || job.FileURL == nil || job.ExpiresAt == nil || job.FileName != "陈奕迅 - 十年 Live.mp3" || job.Size != int64(len(lib.audio)) {
		t.Fatalf("done job: %+v", job)
	}
	if !job.ExpiresAt.Equal(h.now.Add(defaultBrowserFileTTL)) {
		t.Fatalf("expires_at = %v", job.ExpiresAt)
	}

	// Nothing in the library: no rows, no new files in LibraryDir.
	if rows, total, err := h.store.ListLibraryTracksFiltered(context.Background(), db.LibraryTrackQuery{}); err != nil || total != 0 {
		t.Fatalf("library rows after browser job: %d %v %v", total, rows, err)
	}
	if after := listFiles(t, lib.dir); strings.Join(after, ",") != strings.Join(libBefore, ",") {
		t.Fatalf("LibraryDir changed: %v -> %v", libBefore, after)
	}
	// Library-target listing does not show browser jobs; target=browser does.
	if body := expectStatus(t, h.do("GET", "/api/downloads", nil, key, nil), http.StatusOK, ""); strings.Contains(body, job.ID) {
		t.Fatalf("library list shows browser job: %s", body)
	}
	if body := expectStatus(t, h.do("GET", "/api/downloads?target=browser", nil, key, nil), http.StatusOK, ""); !strings.Contains(body, job.ID) {
		t.Fatalf("browser list misses job: %s", body)
	}
	tempFiles := listFiles(t, h.srv.browser.dir)
	if len(tempFiles) != 1 || !strings.HasPrefix(tempFiles[0], job.ID+"/") {
		t.Fatalf("temp area = %v", tempFiles)
	}

	fileURL := *job.FileURL
	u, _ := url.Parse(fileURL)
	// No auth at all: 401, even with the token.
	expectStatus(t, h.do("GET", fileURL, nil, nil, nil), http.StatusUnauthorized, "unauthorized")
	// Auth but a wrong or missing token: 403.
	expectStatus(t, h.do("GET", u.Path+"?token=nope", nil, nil, listener), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("GET", u.Path, nil, nil, listener), http.StatusForbidden, "forbidden")
	// HEAD and a partial Range request do not use the link up.
	if resp := h.do("HEAD", fileURL, nil, nil, listener); resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD: %d", resp.StatusCode)
	}
	resp := h.do("GET", fileURL, nil, map[string]string{"Range": "bytes=0-9"}, listener)
	if body := readBody(t, resp); resp.StatusCode != http.StatusPartialContent || body != string(lib.audio[:10]) {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}

	// The real download, with the session cookie (as <a download> sends it).
	resp = h.do("GET", fileURL, nil, nil, listener)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || body != string(lib.audio) {
		t.Fatalf("file: %d len=%d", resp.StatusCode, len(body))
	}
	wantCD := `attachment; filename="___ - __ Live.mp3"; filename*=UTF-8''%E9%99%88%E5%A5%95%E8%BF%85%20-%20%E5%8D%81%E5%B9%B4%20Live.mp3`
	if got := resp.Header.Get("Content-Disposition"); got != wantCD {
		t.Fatalf("Content-Disposition = %q, want %q", got, wantCD)
	}
	if got := resp.Header.Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type = %q", got)
	}
	// Served: file deleted, link dead, status "served".
	waitFor(t, func() bool { return len(listFiles(t, h.srv.browser.dir)) == 0 })
	expectStatus(t, h.do("GET", fileURL, nil, nil, listener), http.StatusGone, "gone")
	if got := h.browserJob(job.ID); got.Status != browserStatusServed || got.FileURL != nil {
		t.Fatalf("after serve: %+v", got)
	}
}

func TestBrowserDownloadTTLAndStartupCleanup(t *testing.T) {
	h := newHarness(t)
	// A file left over by an earlier process.
	dir := filepath.Join(t.TempDir(), "web-downloads")
	if err := os.MkdirAll(filepath.Join(dir, "b_9"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b_9", "export-1.mp3"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.srv.opts.BrowserDownloadDir = dir
	h.withLibrary()
	if left := listFiles(t, dir); len(left) != 0 {
		t.Fatalf("startup did not clear the temp area: %v", left)
	}

	listener := h.login(testListenerPassword)
	job := h.waitBrowserDone(h.startBrowserJob("5").ID)
	if len(listFiles(t, dir)) != 1 {
		t.Fatal("no temp file")
	}
	// Not yet expired.
	h.srv.browser.sweep()
	if len(listFiles(t, dir)) != 1 {
		t.Fatal("swept too early")
	}
	h.now = h.now.Add(defaultBrowserFileTTL + time.Second)
	h.srv.browser.sweep()
	if left := listFiles(t, dir); len(left) != 0 {
		t.Fatalf("TTL did not delete the file: %v", left)
	}
	if got := h.browserJob(job.ID); got.Status != browserStatusExpired || got.FileURL != nil {
		t.Fatalf("after TTL: %+v", got)
	}
	expectStatus(t, h.do("GET", *job.FileURL, nil, nil, listener), http.StatusGone, "gone")

	// Old finished records are forgotten eventually.
	h.now = h.now.Add(browserRecordKeep + time.Minute)
	h.srv.browser.sweep()
	expectStatus(t, h.do("GET", "/api/downloads/"+job.ID, nil, map[string]string{apiKeyHeader: testAPIKey}, nil), http.StatusNotFound, "not_found")

	// Shutdown removes the temp area.
	h.waitBrowserDone(h.startBrowserJob("6").ID)
	h.srv.Close()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp dir survives Close: %v", err)
	}
}

func TestBrowserDownloadCancelFailAndCap(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	hold := make(chan struct{})
	lib.setExport(hold, nil)
	h.srv.browser.setCaps(2, defaultBrowserMaxBytes)

	a := h.startBrowserJob("1")
	b2 := h.startBrowserJob("2")
	// Cap reached: 429.
	resp := h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "3", "target": "browser"}, key, nil)
	expectStatus(t, resp, http.StatusTooManyRequests, "too_many_downloads")
	// Unknown target: 400.
	resp = h.do("POST", "/api/downloads", map[string]string{"platform": "fakedirect", "track_id": "3", "target": "usb"}, key, nil)
	expectStatus(t, resp, http.StatusBadRequest, "bad_request")

	// Cancel a running job: canceled, its work dir gone.
	waitFor(t, func() bool { return h.browserJob(a.ID).Status == "running" })
	expectStatus(t, h.do("DELETE", "/api/downloads/"+a.ID, nil, key, nil), http.StatusNoContent, "")
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(h.srv.browser.dir, a.ID))
		return h.browserJob(a.ID).Status == "canceled" && errors.Is(err, os.ErrNotExist)
	})
	close(hold)
	h.waitBrowserDone(b2.ID)

	// A failing export: failed with a classified error, nothing left behind.
	lib.setExport(nil, errors.New("kuwo: paid track: content unavailable"))
	h.srv.browser.setCaps(16, defaultBrowserMaxBytes)
	f := h.waitBrowserDone(h.startBrowserJob("4").ID)
	if f.Status != "failed" || f.ErrorCode == nil || *f.ErrorCode != "unavailable" || f.FileURL != nil {
		t.Fatalf("failed job: %+v", f)
	}
	// b_2's finished file is still waiting; the failed job left nothing.
	waitFor(t, func() bool { return len(listFiles(t, h.srv.browser.dir)) == 1 })

	// Retry makes a fresh browser job.
	lib.setExport(nil, nil)
	resp = h.do("POST", "/api/downloads/"+f.ID+"/retry", nil, key, nil)
	var retried downloadJobDTO
	decodeInto(t, expectStatus(t, resp, http.StatusAccepted, ""), &retried)
	if retried.ID == f.ID || retried.Target != "browser" {
		t.Fatalf("retry: %+v", retried)
	}
	if got := h.waitBrowserDone(retried.ID); got.Status != "done" {
		t.Fatalf("retried job: %+v", got)
	}

	// Byte cap: a finished file that does not fit fails the job.
	h.srv.browser.setCaps(16, 2*int64(len(lib.audio))+1) // two files fit (b_2 + retry), three do not
	if got := h.waitBrowserDone(h.startBrowserJob("8").ID); got.Status != "failed" || !strings.Contains(got.Error.Message, "temp area full") {
		t.Fatalf("over byte cap: %+v", got)
	}
}

func TestBrowserFileRoutePathSafety(t *testing.T) {
	h := newHarness(t)
	h.withLibrary()
	listener := h.login(testListenerPassword)
	for _, p := range []string{"/api/downloads/j_1/file?token=x", "/api/downloads/42/file", "/api/downloads/b_999/file?token=x", "/api/downloads/b_..%2F..%2Fetc/file"} {
		resp := h.do("GET", p, nil, nil, listener)
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, readBody(t, resp))
		}
		resp.Body.Close()
	}
}

func TestDownloadFileNameAndDisposition(t *testing.T) {
	cases := []struct{ artist, title, ext, want string }{
		{"陈奕迅", "十年", "flac", "陈奕迅 - 十年.flac"},
		{"AC/DC", `Back "In" Black`, "MP3", "AC DC - Back In Black.mp3"},
		{"", "", "m4a", "未知歌曲.m4a"},
		{"..", "../../etc/passwd", "mp3", "etc passwd.mp3"},
	}
	for _, c := range cases {
		got := downloadFileName(c.artist, c.title, c.ext)
		if got != c.want {
			t.Errorf("downloadFileName(%q,%q,%q) = %q, want %q", c.artist, c.title, c.ext, got, c.want)
		}
		if strings.ContainsAny(got, `/\`) {
			t.Errorf("%q contains a path separator", got)
		}
	}
	if got := attachmentDisposition(`a"b\c é.mp3`); got != `attachment; filename="a_b_c _.mp3"; filename*=UTF-8''a%22b%5Cc%20%C3%A9.mp3` {
		t.Fatalf("disposition = %q", got)
	}
}

func TestLibraryTrackDownloadAttachment(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	row, err := lib.addTrack("fakedirect", "1", "十年")
	if err != nil {
		t.Fatal(err)
	}
	resp := h.do("GET", fmt.Sprintf("/api/library/tracks/%d/download", row.ID), nil, key, nil)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || body != string(lib.audio) {
		t.Fatalf("download: %d len=%d", resp.StatusCode, len(body))
	}
	want := `attachment; filename="Artist - __.mp3"; filename*=UTF-8''Artist%20-%20%E5%8D%81%E5%B9%B4.mp3`
	if got := resp.Header.Get("Content-Disposition"); got != want {
		t.Fatalf("Content-Disposition = %q, want %q", got, want)
	}
	if resp.Header.Get("Accept-Ranges") != "bytes" || resp.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("headers: %v", resp.Header)
	}
	// Range works and repeats freely (it is the library file, not one-time).
	for i := 0; i < 2; i++ {
		resp = h.do("GET", fmt.Sprintf("/api/library/tracks/%d/download?key=%s", row.ID, testAPIKey), nil, map[string]string{"Range": "bytes=10-19"}, nil)
		if b := readBody(t, resp); resp.StatusCode != http.StatusPartialContent || b != string(lib.audio[10:20]) {
			t.Fatalf("range %d: %d %q", i, resp.StatusCode, b)
		}
	}
	// Without auth: 401.
	expectStatus(t, h.do("GET", fmt.Sprintf("/api/library/tracks/%d/download", row.ID), nil, nil, nil), http.StatusUnauthorized, "unauthorized")

	// Path safety: rows pointing outside the library or into .incoming.
	for _, rel := range []string{"../outside.mp3", library.IncomingDirName + "/x.mp3", "/etc/passwd"} {
		bad := &db.LibraryTrackModel{Platform: "fakedirect", TrackID: "bad" + rel, Title: "x", RelPath: rel, Format: "mp3"}
		if err := h.store.SaveLibraryTrack(context.Background(), bad); err != nil {
			t.Fatal(err)
		}
		resp := h.do("GET", fmt.Sprintf("/api/library/tracks/%d/download", bad.ID), nil, key, nil)
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: %d", rel, resp.StatusCode)
		}
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			t.Fatalf("%s: error response is an attachment: %q", rel, cd)
		}
		resp.Body.Close()
	}
}

func readZip(t *testing.T, body string) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		if f.Method != zip.Store || f.Flags&0x8 != 0 {
			t.Fatalf("%s: method %d flags %#x (want stored, no data descriptor)", f.Name, f.Method, f.Flags)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if _, err := b.ReadFrom(rc); err != nil {
			t.Fatalf("%s: %v", f.Name, err) // includes the CRC check
		}
		rc.Close()
		out[f.Name] = b.String()
	}
	return out
}

func TestAlbumAndPlaylistZip(t *testing.T) {
	h := newHarness(t)
	lib := h.withLibrary()
	key := map[string]string{apiKeyHeader: testAPIKey}
	for i, title := range []string{"十年", "浮夸"} {
		if _, err := lib.addTrack("fakedirect", fmt.Sprint(i+1), title); err != nil {
			t.Fatal(err)
		}
	}

	resp := h.do("GET", "/api/library/zip?album=Album&artist=Artist", nil, key, nil)
	body := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("album zip: %d %s", resp.StatusCode, body)
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != `attachment; filename="Artist - Album.zip"; filename*=UTF-8''Artist%20-%20Album.zip` {
		t.Fatalf("zip disposition = %q", cd)
	}
	files := readZip(t, body)
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	want := []string{"Artist - Album/cover.jpg", "Artist - Album/十年.lrc", "Artist - Album/十年.mp3", "Artist - Album/浮夸.lrc", "Artist - Album/浮夸.mp3"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("zip entries = %v, want %v", names, want)
	}
	if files["Artist - Album/十年.mp3"] != string(lib.audio) {
		t.Fatal("zip audio content differs")
	}
	expectStatus(t, h.do("GET", "/api/library/zip", nil, key, nil), http.StatusBadRequest, "bad_request")
	expectStatus(t, h.do("GET", "/api/library/zip?album=Nope", nil, key, nil), http.StatusNotFound, "not_found")

	// Playlist: two items in the library, one not.
	pl := &db.PlaylistModel{Name: "通勤"}
	items := []db.PlaylistItemModel{{Platform: "fakedirect", TrackID: "2"}, {Platform: "fakedirect", TrackID: "99"}, {Platform: "fakedirect", TrackID: "1"}}
	if err := h.store.CreatePlaylist(context.Background(), pl, items); err != nil {
		t.Fatal(err)
	}
	resp = h.do("GET", fmt.Sprintf("/api/playlists/%d/zip", pl.ID), nil, key, nil)
	body = readBody(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-MusicNest-Missing") != "1" {
		t.Fatalf("playlist zip: %d missing=%q %s", resp.StatusCode, resp.Header.Get("X-MusicNest-Missing"), body)
	}
	names = nil
	for n := range readZip(t, body) {
		names = append(names, n)
	}
	sort.Strings(names)
	want = []string{"通勤/01 Artist - 浮夸.lrc", "通勤/01 Artist - 浮夸.mp3", "通勤/02 Artist - 十年.lrc", "通勤/02 Artist - 十年.mp3"}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("playlist zip entries = %v, want %v", names, want)
	}
}
