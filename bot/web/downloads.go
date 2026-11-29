package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const jobIDPrefix = "j_"

type jobProgressDTO struct {
	Written int64 `json:"written"`
	Total   int64 `json:"total"`
}

type downloadJobDTO struct {
	ID string `json:"id"`
	// Target is "library" (NAS music library) or "browser" (prepared in a
	// temp area for a one-time download to the client device).
	Target         string         `json:"target"`
	Platform       string         `json:"platform"`
	TrackID        string         `json:"track_id"`
	Quality        string         `json:"quality"`
	Status         string         `json:"status"`
	Progress       jobProgressDTO `json:"progress"`
	Title          string         `json:"title"`
	Artist         string         `json:"artist"`
	Album          string         `json:"album"`
	LibraryTrackID *uint          `json:"library_track_id"`
	Path           string         `json:"path,omitempty"`
	Error          *apiError      `json:"error"`
	ErrorCode      *string        `json:"error_code"`
	CreatedAt      *time.Time     `json:"created_at,omitempty"`
	UpdatedAt      time.Time      `json:"updated_at"`
	// Browser target only: set while the finished file waits to be fetched.
	FileURL   *string    `json:"file_url,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	FileName  string     `json:"file_name,omitempty"`
	Size      int64      `json:"size,omitempty"`
}

func formatJobID(id uint) string { return jobIDPrefix + strconv.FormatUint(uint64(id), 10) }

// parseJobID accepts "j_42" and the bare "42".
func parseJobID(raw string) (uint, bool) {
	return parseUintParam(strings.TrimPrefix(strings.TrimSpace(raw), jobIDPrefix))
}

// jobStatus maps the library state (and outcome) to the API status.
func jobStatus(state, outcome string) string {
	switch state {
	case db.DownloadJobCompleted:
		if outcome == string(library.OutcomeExisting) {
			return "skipped"
		}
		return "done"
	case "":
		return db.DownloadJobQueued
	}
	return state
}

func jobError(state, msg string) *apiError {
	switch state {
	case db.DownloadJobFailed:
		if msg == "" {
			msg = "download failed"
		}
		return &apiError{Code: classifyJobError(msg), Message: msg}
	case db.DownloadJobCanceled:
		return &apiError{Code: "canceled", Message: "canceled"}
	}
	return nil
}

// Job failure kinds (DownloadJob.error_code). The library persists only the
// error text, so the kind is derived from the wrapped platform / pipeline
// messages; anything unrecognised is "other".
const (
	jobErrUnavailable  = "unavailable"   // paid, region-locked, removed or not found
	jobErrAuthRequired = "auth_required" // platform login / cookie / VIP needed
	jobErrDRM          = "drm"           // Widevine or decryption failure
	jobErrRateLimited  = "rate_limited"
	jobErrNetwork      = "network" // timeouts, connection errors, upstream 5xx
	jobErrVerifyFailed = "verify_failed"
	jobErrOther        = "other"
)

func classifyJobError(msg string) string {
	m := strings.ToLower(msg)
	has := func(subs ...string) bool {
		for _, sub := range subs {
			if strings.Contains(m, sub) {
				return true
			}
		}
		return false
	}
	switch {
	// Checked before "unavailable": ErrIncompleteAudio wraps ErrUnavailable.
	case has("full audio could not be verified"):
		return jobErrVerifyFailed
	case has("widevine", "drm", "decrypt", "pssh", "license"):
		return jobErrDRM
	case has("authentication required", "verification required", "cookie", "login required", "vip"):
		return jobErrAuthRequired
	case has("rate limit", "too many requests", "http 429", "status 429"):
		return jobErrRateLimited
	case has("content unavailable", "resource not found", "paid", "付费", "not available", "copyright", "版权"):
		return jobErrUnavailable
	case has("timeout", "deadline exceeded", "connection refused", "connection reset", "no such host",
		"eof", "tls", "broken pipe", "network is unreachable",
		"http 500", "http 502", "http 503", "http 504", "status 500", "status 502", "status 503", "status 504"):
		return jobErrNetwork
	}
	return jobErrOther
}

// trackMeta is display metadata for a job whose row does not carry a title
// yet (the library only fills it on completion).
type trackMeta struct {
	Title, Artist, Album string
}

const maxTrackMeta = 4096

func trackMetaKey(platformName, trackID string) string { return platformName + "\x00" + trackID }

func (s *Server) rememberTrack(platformName, trackID string, t *platform.Track) {
	if t == nil {
		return
	}
	m := trackMeta{Title: t.Title}
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		if a.Name != "" {
			names = append(names, a.Name)
		}
	}
	m.Artist = strings.Join(names, ", ")
	if t.Album != nil {
		m.Album = t.Album.Title
	}
	s.setTrackMeta(platformName, trackID, m)
}

func (s *Server) setTrackMeta(platformName, trackID string, m trackMeta) {
	s.trackMetaMu.Lock()
	if len(s.trackMeta) >= maxTrackMeta {
		clear(s.trackMeta)
	}
	s.trackMeta[trackMetaKey(platformName, trackID)] = m
	s.trackMetaMu.Unlock()
}

func (s *Server) lookupTrackMeta(platformName, trackID string) (trackMeta, bool) {
	s.trackMetaMu.Lock()
	defer s.trackMetaMu.Unlock()
	m, ok := s.trackMeta[trackMetaKey(platformName, trackID)]
	return m, ok
}

// trackMetaFor returns display metadata for a track: from the in-memory
// cache (search results, playlist snapshots, earlier lookups) or, failing
// that, one short catalog lookup. Empty on failure.
func (s *Server) trackMetaFor(ctx context.Context, platformName, trackID string) trackMeta {
	if m, ok := s.lookupTrackMeta(platformName, trackID); ok {
		return m
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if t, err := s.getFetcher().Track(ctx, s.opts.Platforms, platformName, trackID); err == nil {
		s.rememberTrack(platformName, trackID, t)
	}
	m, _ := s.lookupTrackMeta(platformName, trackID)
	return m
}

func (s *Server) jobDTO(ctx context.Context, job *db.DownloadJobModel) downloadJobDTO {
	created := job.CreatedAt.UTC()
	out := downloadJobDTO{
		ID:        formatJobID(job.ID),
		Target:    targetLibrary,
		Platform:  job.Platform,
		TrackID:   job.TrackID,
		Quality:   job.Quality,
		Status:    jobStatus(job.State, job.Outcome),
		Progress:  jobProgressDTO{Written: job.BytesWritten, Total: job.BytesTotal},
		Title:     job.Title,
		Artist:    job.Artist,
		Error:     jobError(job.State, job.Error),
		CreatedAt: &created,
		UpdatedAt: job.UpdatedAt.UTC(),
	}
	if out.Error != nil {
		code := out.Error.Code
		out.ErrorCode = &code
	}
	if job.LibraryTrackID > 0 {
		id := job.LibraryTrackID
		out.LibraryTrackID = &id
		if row, err := s.opts.Data.GetLibraryTrackByID(ctx, id); err == nil && row != nil {
			out.Album, out.Path = row.Album, row.RelPath
			if out.Title == "" {
				out.Title, out.Artist = row.Title, row.Artist
			}
		}
	}
	s.fillJobMeta(&out)
	return out
}

func (s *Server) fillJobMeta(out *downloadJobDTO) {
	if out.Title != "" && out.Album != "" {
		return
	}
	if m, ok := s.lookupTrackMeta(out.Platform, out.TrackID); ok {
		if out.Title == "" {
			out.Title, out.Artist = m.Title, m.Artist
		}
		if out.Album == "" {
			out.Album = m.Album
		}
	}
}

func (s *Server) defaultDownloadQuality() string {
	if q := s.cfgString("WebDefaultQuality"); q != "" {
		return q
	}
	return "lossless"
}

func (s *Server) parseQualityOr(raw, fallback string) (platform.Quality, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = fallback
	}
	return platform.ParseQuality(raw)
}

// resolveQuery turns a link, "platform id" or keywords into a track.
func (s *Server) resolveQuery(ctx context.Context, q string) (string, string, bool) {
	resolver := &pipeline.Resolver{
		Platforms:        s.opts.Platforms,
		FallbackPlatform: s.cfgString("SearchFallbackPlatform"),
	}
	defaultPlatform := s.cfgString("DefaultPlatform")
	return resolver.ResolveQuery(ctx, q, func() string { return defaultPlatform })
}

// enqueue validates the platform and schedules a download job.
func (s *Server) enqueue(ctx context.Context, platName, trackID string, quality platform.Quality) (*db.DownloadJobModel, int, string, error) {
	plat := s.opts.Platforms.Get(platName)
	if plat == nil {
		return nil, http.StatusNotFound, "not_found", errors.New("unknown platform")
	}
	if !plat.SupportsDownload() {
		return nil, http.StatusConflict, "not_supported", errors.New(platName + " does not support download")
	}
	// Store the display name on the job row now, so queued and failed jobs
	// keep it across restarts.
	meta := s.trackMetaFor(ctx, platName, trackID)
	job, err := s.opts.Library.Enqueue(ctx, library.Request{Platform: platName, TrackID: trackID, Quality: quality, Title: meta.Title, Artist: meta.Artist})
	if err != nil {
		if errors.Is(err, library.ErrClosed) {
			return nil, http.StatusServiceUnavailable, "library_disabled", err
		}
		return nil, http.StatusInternalServerError, "internal", err
	}
	return job, 0, "", nil
}

func (s *Server) handleDownloadCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Platform string `json:"platform"`
		TrackID  string `json:"track_id"`
		Query    string `json:"query"`
		Quality  string `json:"quality"`
		Target   string `json:"target"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	quality, err := s.parseQualityOr(body.Quality, s.defaultDownloadQuality())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid quality: "+body.Quality)
		return
	}
	target := strings.ToLower(strings.TrimSpace(body.Target))
	switch target {
	case "", targetLibrary:
		target = targetLibrary
	case targetBrowser:
	default:
		writeError(w, http.StatusBadRequest, "bad_request", `target must be "library" or "browser"`)
		return
	}
	var platName, trackID string
	switch {
	case strings.TrimSpace(body.Query) != "":
		var ok bool
		platName, trackID, ok = s.resolveQuery(r.Context(), strings.TrimSpace(body.Query))
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "could not resolve query to a track")
			return
		}
	case strings.TrimSpace(body.Platform) != "" && strings.TrimSpace(body.TrackID) != "":
		var ok bool
		platName, ok = s.resolvePlatformName(body.Platform)
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "unknown platform")
			return
		}
		trackID = strings.TrimSpace(body.TrackID)
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "platform and track_id, or query, are required")
		return
	}
	if target == targetBrowser {
		s.handleBrowserDownloadCreate(w, r, platName, trackID, quality)
		return
	}
	job, status, code, err := s.enqueue(r.Context(), platName, trackID, quality)
	if err != nil {
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.jobDTO(r.Context(), job))
}

func (s *Server) handleDownloadList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch strings.TrimSpace(q.Get("target")) {
	case "", targetLibrary:
	case targetBrowser:
		// In-memory, few, newest first; status filter applies, no paging.
		out := []downloadJobDTO{}
		for _, dto := range s.browser.list() {
			if statusWanted(q.Get("status"), dto.Status) {
				out = append(out, dto)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobs": out, "next_before": nil})
		return
	default:
		writeError(w, http.StatusBadRequest, "bad_request", `target must be "library" or "browser"`)
		return
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		limit = min(n, 200)
	}
	var before uint
	if raw := q.Get("before"); raw != "" {
		id, ok := parseJobID(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid before")
			return
		}
		before = id
	}
	var states, outcomes []string
	for _, st := range strings.Split(q.Get("status"), ",") {
		switch strings.TrimSpace(st) {
		case "":
		case "queued", "running", "failed", "canceled":
			states = append(states, strings.TrimSpace(st))
		case "done":
			states = append(states, db.DownloadJobCompleted)
			outcomes = append(outcomes, string(library.OutcomeDownloaded), string(library.OutcomeUpgraded))
		case "skipped":
			states = append(states, db.DownloadJobCompleted)
			outcomes = append(outcomes, string(library.OutcomeExisting))
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "unknown status: "+st)
			return
		}
	}
	// An outcome filter only applies to completed jobs; mixing it with other
	// states would hide those, so drop it unless only done/skipped were asked.
	for _, st := range states {
		if st != db.DownloadJobCompleted {
			outcomes = nil
			break
		}
	}
	jobs, err := s.opts.Data.ListDownloadJobsPage(r.Context(), states, outcomes, before, limit+1)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	var next any
	if len(jobs) > limit {
		jobs = jobs[:limit]
		next = formatJobID(jobs[len(jobs)-1].ID)
	}
	out := make([]downloadJobDTO, 0, len(jobs))
	for i := range jobs {
		dto := s.jobDTO(r.Context(), &jobs[i])
		// Mixed status filters (e.g. "done,failed") cannot be expressed as one
		// outcome filter; drop completed rows of the wrong kind here.
		if len(outcomes) == 0 && !statusWanted(q.Get("status"), dto.Status) {
			continue
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out, "next_before": next})
}

func statusWanted(filter, status string) bool {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return true
	}
	for _, f := range strings.Split(filter, ",") {
		if strings.TrimSpace(f) == status {
			return true
		}
	}
	return false
}

func (s *Server) jobFromPath(w http.ResponseWriter, r *http.Request) *db.DownloadJobModel {
	id, ok := parseJobID(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid job id")
		return nil
	}
	job, err := s.opts.Data.GetDownloadJob(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return nil
	}
	if job == nil {
		writeError(w, http.StatusNotFound, "not_found", "download job not found")
		return nil
	}
	return job
}

func (s *Server) handleDownloadGet(w http.ResponseWriter, r *http.Request) {
	if id, ok := parseBrowserJobID(r.PathValue("id")); ok {
		if dto, found := s.browser.get(id); found {
			writeJSON(w, http.StatusOK, dto)
		} else {
			writeError(w, http.StatusNotFound, "not_found", "download job not found")
		}
		return
	}
	if job := s.jobFromPath(w, r); job != nil {
		writeJSON(w, http.StatusOK, s.jobDTO(r.Context(), job))
	}
}

func (s *Server) handleDownloadDelete(w http.ResponseWriter, r *http.Request) {
	if id, ok := parseBrowserJobID(r.PathValue("id")); ok {
		if s.browser.remove(id) {
			w.WriteHeader(http.StatusNoContent)
		} else {
			writeError(w, http.StatusNotFound, "not_found", "download job not found")
		}
		return
	}
	job := s.jobFromPath(w, r)
	if job == nil {
		return
	}
	if !library.JobState(job.State).Terminal() {
		if _, err := s.opts.Library.Cancel(r.Context(), job.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := s.opts.Data.DeleteDownloadJob(r.Context(), job.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDownloadRetry(w http.ResponseWriter, r *http.Request) {
	if id, ok := parseBrowserJobID(r.PathValue("id")); ok {
		old, found := s.browser.get(id)
		if !found {
			writeError(w, http.StatusNotFound, "not_found", "download job not found")
			return
		}
		if old.Status == "queued" || old.Status == "running" {
			writeError(w, http.StatusConflict, "job_active", "job is still queued or running")
			return
		}
		quality, err := platform.ParseQuality(old.Quality)
		if err != nil {
			quality = platform.QualityHigh
		}
		s.browser.remove(id)
		s.handleBrowserDownloadCreate(w, r, old.Platform, old.TrackID, quality)
		return
	}
	job := s.jobFromPath(w, r)
	if job == nil {
		return
	}
	if !library.JobState(job.State).Terminal() {
		writeError(w, http.StatusConflict, "job_active", "job is still queued or running")
		return
	}
	quality, err := platform.ParseQuality(job.Quality)
	if err != nil {
		quality = platform.QualityHigh
	}
	if job.Title != "" {
		if _, known := s.lookupTrackMeta(job.Platform, job.TrackID); !known {
			s.setTrackMeta(job.Platform, job.TrackID, trackMeta{Title: job.Title, Artist: job.Artist})
		}
	}
	next, status, code, err := s.enqueue(r.Context(), job.Platform, job.TrackID, quality)
	if err != nil {
		writeError(w, status, code, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, s.jobDTO(r.Context(), next))
}
