package web

// Browser-target downloads ("下载到本地"): the track goes through the same
// pipeline as a library download (download → normalize → cover → tags →
// verify, via library.Service.Export) into a temp area under CacheDir, and
// the browser then fetches the finished file once.
//
// These jobs live in memory, not in the download_jobs table: the file they
// produce is deleted after it is served, after browserFileTTL, and on every
// start, so a persisted job could never be resumed into anything useful after
// a restart. They still share the /api/downloads routes and the SSE "job"
// event stream (with target "browser"), so clients follow one model.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

var _ Exporter = (*library.Service)(nil)

const (
	browserJobPrefix = "b_"
	// BrowserDownloadDirName is the temp area's directory name under CacheDir.
	BrowserDownloadDirName = "web-downloads"

	targetLibrary = "library"
	targetBrowser = "browser"

	browserStatusServed  = "served"  // file delivered once and deleted
	browserStatusExpired = "expired" // file deleted unserved after the TTL

	defaultBrowserFileTTL     = 30 * time.Minute
	defaultBrowserConcurrency = 2
	// Jobs not yet finished plus files waiting to be fetched.
	defaultBrowserMaxActive = 16
	// Bytes of finished files waiting to be fetched.
	defaultBrowserMaxBytes = int64(4) << 30
	// Finished job records stay listed this long after their last change.
	browserRecordKeep   = 2 * time.Hour
	browserJanitorEvery = time.Minute
)

var errBrowserBusy = errors.New("too many local downloads in progress; wait for some to finish")

// Exporter is implemented by *library.Service.
type Exporter interface {
	Export(ctx context.Context, req library.Request, dir string, progress pipeline.ProgressFunc) (*library.ExportResult, error)
}

type browserJob struct {
	id                       uint
	platform, trackID        string
	quality                  string
	title, artist, album     string
	state                    string // queued running done failed canceled served expired
	written, total           int64
	errMsg                   string
	createdAt, updatedAt     time.Time
	expiresAt                time.Time
	path, fileName, fileType string
	size                     int64
	token                    string
	serving                  bool
	cancel                   context.CancelFunc
}

func (j *browserJob) terminal() bool {
	switch j.state {
	case "queued", "running":
		return false
	}
	return true
}

type browserDownloads struct {
	s   *Server
	dir string

	ttl         time.Duration
	maxActive   int
	maxBytes    int64
	concurrency int

	baseCtx    context.Context
	baseCancel context.CancelFunc
	started    bool
	sem        chan struct{}
	wg         sync.WaitGroup

	mu   sync.Mutex
	seq  uint
	jobs map[uint]*browserJob
}

// browserDir picks the temp area: Options.BrowserDownloadDir, else
// CacheDir/web-downloads. A location inside LibraryDir is refused (temp files
// must never show up in the library) in favour of the OS temp dir.
func (s *Server) browserDir() string {
	dir := strings.TrimSpace(s.opts.BrowserDownloadDir)
	if dir == "" {
		cache := s.cfgString("CacheDir")
		if cache == "" {
			cache = "./cache"
		}
		dir = filepath.Join(cache, BrowserDownloadDirName)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	if s.opts.Library != nil {
		if lib, err := filepath.Abs(s.opts.Library.Dir()); err == nil && pathWithin(lib, abs) {
			fallback := filepath.Join(os.TempDir(), "musicnest-"+BrowserDownloadDirName)
			s.logWarn("browser download dir is inside LibraryDir; using the OS temp dir", "dir", abs, "fallback", fallback)
			abs = fallback
		}
	}
	return abs
}

func pathWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func newBrowserDownloads(s *Server) *browserDownloads {
	b := &browserDownloads{
		s:           s,
		dir:         s.browserDir(),
		ttl:         defaultBrowserFileTTL,
		maxActive:   defaultBrowserMaxActive,
		maxBytes:    defaultBrowserMaxBytes,
		concurrency: defaultBrowserConcurrency,
		jobs:        make(map[uint]*browserJob),
	}
	b.baseCtx, b.baseCancel = context.WithCancel(context.Background())
	b.sem = make(chan struct{}, b.concurrency)
	return b
}

// start empties the temp area (files left by an earlier process can no
// longer be fetched: their jobs lived in memory) and runs the janitor.
func (b *browserDownloads) start() {
	b.started = true
	if err := os.RemoveAll(b.dir); err != nil {
		b.s.logWarn("failed to clear browser download dir", "dir", b.dir, "error", err)
	}
	if err := os.MkdirAll(b.dir, 0o755); err != nil {
		b.s.logWarn("failed to create browser download dir", "dir", b.dir, "error", err)
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		t := time.NewTicker(browserJanitorEvery)
		defer t.Stop()
		for {
			select {
			case <-b.baseCtx.Done():
				return
			case <-t.C:
				b.sweep()
			}
		}
	}()
}

// close cancels running jobs and removes every temp file.
func (b *browserDownloads) close() {
	b.baseCancel()
	b.wg.Wait()
	if b.started {
		_ = os.RemoveAll(b.dir)
	}
}

func (b *browserDownloads) now() time.Time { return b.s.opts.Now() }

// enqueue starts a browser job, or fails with errBrowserBusy when the
// active-job cap is reached.
func (b *browserDownloads) enqueue(platName, trackID string, quality platform.Quality, meta trackMeta) (*browserJob, error) {
	b.mu.Lock()
	if b.baseCtx.Err() != nil {
		b.mu.Unlock()
		return nil, library.ErrClosed
	}
	active := 0
	for _, j := range b.jobs {
		if !j.terminal() || j.state == "done" {
			active++
		}
	}
	if active >= b.maxActive {
		b.mu.Unlock()
		return nil, errBrowserBusy
	}
	b.seq++
	now := b.now()
	ctx, cancel := context.WithCancel(b.baseCtx)
	job := &browserJob{
		id: b.seq, platform: platName, trackID: trackID, quality: quality.String(),
		title: meta.Title, artist: meta.Artist, album: meta.Album,
		state: "queued", createdAt: now, updatedAt: now, cancel: cancel,
	}
	b.jobs[job.id] = job
	dto := b.dtoLocked(job)
	b.mu.Unlock()

	b.s.events.publish("job", "job.queued", map[string]any{"job": dto})
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.run(ctx, job, quality)
	}()
	return job, nil
}

func (b *browserDownloads) run(ctx context.Context, job *browserJob, quality platform.Quality) {
	defer job.cancel()
	select {
	case b.sem <- struct{}{}:
	case <-ctx.Done():
		b.finish(job, nil, ctx.Err())
		return
	}
	defer func() { <-b.sem }()

	b.mu.Lock()
	if job.state != "queued" { // canceled while waiting
		b.mu.Unlock()
		return
	}
	job.state, job.updatedAt = "running", b.now()
	dto := b.dtoLocked(job)
	b.mu.Unlock()
	b.s.events.publish("job", "job.started", map[string]any{"job": dto})

	exporter, ok := b.s.opts.Library.(Exporter)
	if !ok {
		b.finish(job, nil, errors.New("this server cannot prepare files for local download"))
		return
	}
	workDir := filepath.Join(b.dir, formatBrowserJobID(job.id))
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		b.finish(job, nil, fmt.Errorf("create temp dir: %w", err))
		return
	}

	var (
		progMu   sync.Mutex
		lastEmit time.Time
		lastW    int64
	)
	progress := func(w, t int64) {
		progMu.Lock()
		due := lastEmit.IsZero() || time.Since(lastEmit) >= 250*time.Millisecond ||
			(t > 0 && w >= t) || (t > 0 && (w-lastW)*100 >= t*2)
		if due {
			lastEmit, lastW = time.Now(), w
		}
		progMu.Unlock()
		b.mu.Lock()
		job.written, job.total = w, t
		if !due || job.state != "running" {
			b.mu.Unlock()
			return
		}
		job.updatedAt = b.now()
		dto := b.dtoLocked(job)
		b.mu.Unlock()
		b.s.events.publish("job", "job.progress", map[string]any{"job": dto})
	}

	res, err := exporter.Export(ctx, library.Request{Platform: job.platform, TrackID: job.trackID, Quality: quality}, workDir, progress)
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = os.RemoveAll(workDir)
	}
	b.finish(job, res, err)
}

// finish records the outcome. A successful export becomes "done" with a
// one-time token, unless the temp area is over its byte cap.
func (b *browserDownloads) finish(job *browserJob, res *library.ExportResult, err error) {
	b.mu.Lock()
	if job.terminal() {
		b.mu.Unlock()
		if res != nil {
			_ = os.RemoveAll(filepath.Dir(res.Path))
		}
		return
	}
	now := b.now()
	job.updatedAt = now
	typ := "job.done"
	switch {
	case err != nil && (errors.Is(err, context.Canceled) || b.baseCtx.Err() != nil):
		job.state, job.errMsg, typ = "canceled", "canceled", "job.canceled"
	case err != nil:
		job.state, job.errMsg, typ = "failed", err.Error(), "job.failed"
	default:
		if used := b.readyBytesLocked(); used+res.Size > b.maxBytes {
			_ = os.RemoveAll(filepath.Dir(res.Path))
			job.state, typ = "failed", "job.failed"
			job.errMsg = fmt.Sprintf("temp area full (%d MiB waiting to be fetched); fetch or remove finished local downloads first", used>>20)
			break
		}
		token, terr := randomToken()
		if terr != nil {
			_ = os.RemoveAll(filepath.Dir(res.Path))
			job.state, job.errMsg, typ = "failed", terr.Error(), "job.failed"
			break
		}
		job.state = "done"
		job.path, job.size, job.token = res.Path, res.Size, token
		job.written, job.total = res.Size, res.Size
		if res.Title != "" {
			job.title, job.artist = res.Title, res.Artist
		}
		if res.Album != "" {
			job.album = res.Album
		}
		job.quality = firstNonEmpty(res.Quality, job.quality)
		job.fileName = downloadFileName(job.artist, job.title, res.Ext)
		job.fileType = contentTypeForFormat(res.Ext)
		job.expiresAt = now.Add(b.ttl)
	}
	dto := b.dtoLocked(job)
	b.mu.Unlock()
	b.s.events.publish("job", typ, map[string]any{"job": dto})
}

func (b *browserDownloads) readyBytesLocked() int64 {
	var n int64
	for _, j := range b.jobs {
		if j.state == "done" {
			n += j.size
		}
	}
	return n
}

// sweep deletes files past their TTL and forgets old finished records.
func (b *browserDownloads) sweep() {
	now := b.now()
	var expired []downloadJobDTO
	b.mu.Lock()
	for id, j := range b.jobs {
		switch {
		case j.state == "done" && !j.serving && now.After(j.expiresAt):
			b.dropFileLocked(j)
			j.state, j.updatedAt = browserStatusExpired, now
			expired = append(expired, b.dtoLocked(j))
		case j.terminal() && j.state != "done" && now.Sub(j.updatedAt) > browserRecordKeep:
			delete(b.jobs, id)
		}
	}
	b.mu.Unlock()
	for _, dto := range expired {
		b.s.events.publish("job", "job.expired", map[string]any{"job": dto})
	}
}

func (b *browserDownloads) dropFileLocked(j *browserJob) {
	if j.path != "" {
		_ = os.RemoveAll(filepath.Dir(j.path))
	}
	j.path, j.token = "", ""
}

func (b *browserDownloads) get(id uint) (downloadJobDTO, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	j, ok := b.jobs[id]
	if !ok {
		return downloadJobDTO{}, false
	}
	return b.dtoLocked(j), true
}

// remove cancels an active job, or deletes a finished one and its file.
func (b *browserDownloads) remove(id uint) bool {
	b.mu.Lock()
	j, ok := b.jobs[id]
	if !ok {
		b.mu.Unlock()
		return false
	}
	if !j.terminal() {
		j.state, j.errMsg, j.updatedAt = "canceled", "canceled", b.now()
		j.cancel()
		dto := b.dtoLocked(j)
		b.mu.Unlock()
		b.s.events.publish("job", "job.canceled", map[string]any{"job": dto})
		return true
	}
	if j.serving {
		// Being downloaded right now: just stop listing it; the serve path
		// deletes the file when it is done.
		delete(b.jobs, id)
		b.mu.Unlock()
		return true
	}
	b.dropFileLocked(j)
	delete(b.jobs, id)
	b.mu.Unlock()
	return true
}

func (b *browserDownloads) list() []downloadJobDTO {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]downloadJobDTO, 0, len(b.jobs))
	ids := make([]uint, 0, len(b.jobs))
	for id := range b.jobs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, k int) bool { return ids[i] > ids[k] })
	for _, id := range ids {
		out = append(out, b.dtoLocked(b.jobs[id]))
	}
	return out
}

func formatBrowserJobID(id uint) string {
	return browserJobPrefix + strconv.FormatUint(uint64(id), 10)
}

func parseBrowserJobID(raw string) (uint, bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, browserJobPrefix) {
		return 0, false
	}
	return parseUintParam(strings.TrimPrefix(raw, browserJobPrefix))
}

func (b *browserDownloads) dtoLocked(j *browserJob) downloadJobDTO {
	created := j.createdAt.UTC()
	out := downloadJobDTO{
		ID:        formatBrowserJobID(j.id),
		Target:    targetBrowser,
		Platform:  j.platform,
		TrackID:   j.trackID,
		Quality:   j.quality,
		Status:    j.state,
		Progress:  jobProgressDTO{Written: j.written, Total: j.total},
		Title:     j.title,
		Artist:    j.artist,
		Album:     j.album,
		CreatedAt: &created,
		UpdatedAt: j.updatedAt.UTC(),
	}
	switch j.state {
	case "failed":
		msg := firstNonEmpty(j.errMsg, "download failed")
		out.Error = &apiError{Code: classifyJobError(msg), Message: msg}
	case "canceled":
		out.Error = &apiError{Code: "canceled", Message: "canceled"}
	case "done":
		u := "/api/downloads/" + formatBrowserJobID(j.id) + "/file?token=" + j.token
		exp := j.expiresAt.UTC()
		out.FileURL, out.ExpiresAt = &u, &exp
	}
	if out.Error != nil {
		code := out.Error.Code
		out.ErrorCode = &code
	}
	if j.fileName != "" {
		out.FileName, out.Size = j.fileName, j.size
	}
	b.s.fillJobMeta(&out)
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---- HTTP ----

// handleBrowserDownloadCreate is POST /api/downloads with target "browser".
func (s *Server) handleBrowserDownloadCreate(w http.ResponseWriter, r *http.Request, platName, trackID string, quality platform.Quality) {
	plat := s.opts.Platforms.Get(platName)
	if plat == nil {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	if !plat.SupportsDownload() {
		writeError(w, http.StatusConflict, "not_supported", platName+" does not support download")
		return
	}
	meta := s.trackMetaFor(r.Context(), platName, trackID)
	job, err := s.browser.enqueue(platName, trackID, quality, meta)
	if err != nil {
		switch {
		case errors.Is(err, errBrowserBusy):
			writeError(w, http.StatusTooManyRequests, "too_many_downloads", err.Error())
		case errors.Is(err, library.ErrClosed):
			writeError(w, http.StatusServiceUnavailable, "library_disabled", err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
		}
		return
	}
	dto, _ := s.browser.get(job.id)
	writeJSON(w, http.StatusAccepted, dto)
}

// handleBrowserFile is GET /api/downloads/{id}/file?token=…: the one-time
// download of a finished browser job. It needs listener auth (the session
// cookie rides along with <a download> and window navigation) and the job's
// token. A complete GET consumes the token and deletes the file; an
// interrupted or partial (Range) transfer leaves both for a retry until the
// TTL.
func (s *Server) handleBrowserFile(w http.ResponseWriter, r *http.Request) {
	id, ok := parseBrowserJobID(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "only local (browser) downloads have a file to fetch")
		return
	}
	b := s.browser
	token := r.URL.Query().Get("token")
	b.mu.Lock()
	j, found := b.jobs[id]
	switch {
	case !found:
		b.mu.Unlock()
		writeError(w, http.StatusNotFound, "not_found", "download job not found")
		return
	case j.state == browserStatusServed || j.state == browserStatusExpired:
		b.mu.Unlock()
		writeError(w, http.StatusGone, "gone", "this download link was already used or has expired")
		return
	case j.state != "done":
		b.mu.Unlock()
		writeError(w, http.StatusConflict, "not_ready", "the file is not ready")
		return
	case token == "" || !constantTimeEqual(token, j.token):
		b.mu.Unlock()
		writeError(w, http.StatusForbidden, "forbidden", "invalid download token")
		return
	case j.serving:
		b.mu.Unlock()
		writeError(w, http.StatusConflict, "busy", "the file is being downloaded")
		return
	}
	j.serving = true
	path, name, ctype, size, mod := j.path, j.fileName, j.fileType, j.size, j.updatedAt
	b.mu.Unlock()

	complete := false
	defer func() {
		b.mu.Lock()
		j.serving = false
		var dto *downloadJobDTO
		if complete {
			b.dropFileLocked(j)
			j.state, j.updatedAt = browserStatusServed, b.now()
			d := b.dtoLocked(j)
			dto = &d
		} else if _, listed := b.jobs[id]; !listed {
			b.dropFileLocked(j) // removed while serving
		}
		b.mu.Unlock()
		if dto != nil {
			s.events.publish("job", "job.served", map[string]any{"job": *dto})
		}
	}()

	f, err := os.Open(path)
	if err != nil {
		writeError(w, http.StatusGone, "gone", "the file is no longer available")
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Disposition", attachmentDisposition(name))
	h.Set("Cache-Control", "private, no-store")
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, name, mod, f)
	complete = r.Method == http.MethodGet && cw.status == http.StatusOK && cw.n == size
}

// countingWriter records the status and body bytes of a response.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(p)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
