package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const playModeHeader = "X-MusicNest-Play-Mode"

// proxiedResponseHeaders are copied from the CDN response to the client.
var proxiedResponseHeaders = []string{
	"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag",
}

func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	platName, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	trackID := strings.TrimSpace(r.PathValue("id"))
	if trackID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "track id is required")
		return
	}
	extra := map[string]any{"platform": platName, "track_id": trackID}

	resolve := r.URL.Query().Get("resolve") == "1"
	if row := s.libraryHit(r.Context(), platName, trackID); row != nil {
		if resolve {
			writeJSON(w, http.StatusOK, map[string]any{
				"mode": "local", "platform": platName, "track_id": trackID,
				"url":              withKey(r, fmt.Sprintf("/api/library/tracks/%d/stream", row.ID), nil),
				"library_track_id": row.ID, "quality": row.Quality, "format": row.Format,
			})
			return
		}
		w.Header().Set(playModeHeader, "library")
		s.serveLibraryFile(w, r, row.RelPath, contentTypeForFormat(row.Format))
		return
	}

	if _, drm := drmPlatforms[platName]; drm {
		writeErrorWith(w, http.StatusConflict, "drm_download_required",
			platName+" streams are DRM-protected; download the track to the library first", extra)
		return
	}

	qualityName := strings.TrimSpace(r.URL.Query().Get("quality"))
	if qualityName == "" {
		qualityName = s.cfgString("OnlinePlayQuality")
	}
	if qualityName == "" {
		qualityName = "high"
	}
	quality, err := platform.ParseQuality(qualityName)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid quality: "+qualityName)
		return
	}

	info, err := s.getFetcher().DownloadInfo(r.Context(), s.opts.Platforms, platName, trackID, quality)
	if err != nil {
		status, code := platformErrorStatus(err)
		writeErrorWith(w, status, code, err.Error(), extra)
		return
	}
	if info == nil {
		writeErrorWith(w, http.StatusBadGateway, "upstream_error", "platform returned no download info", extra)
		return
	}
	if info.Downloader != nil {
		writeErrorWith(w, http.StatusConflict, "download_required",
			platName+" requires a custom downloader (decryption or reassembly); download the track to the library first", extra)
		return
	}
	target := strings.TrimSpace(info.URL)
	if target == "" && len(info.CandidateURLs) > 0 {
		target = strings.TrimSpace(info.CandidateURLs[0])
	}
	u, err := url.Parse(target)
	if target == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeErrorWith(w, http.StatusBadGateway, "upstream_error", "platform returned no usable stream url", extra)
		return
	}
	if info.ValidateURL != nil {
		if err := info.ValidateURL(target); err != nil {
			writeErrorWith(w, http.StatusBadGateway, "upstream_error", "stream url rejected: "+err.Error(), extra)
			return
		}
	}

	forceProxy := r.URL.Query().Get("proxy") == "1"
	direct := !forceProxy && len(info.Headers) == 0 && info.MaxChunkSize <= 0
	if resolve {
		// Report the decision without touching the CDN, so the player can
		// set <audio src> once. The proxy URL is the fallback for a direct
		// link the browser cannot play (CORS-free <audio> rarely needs it).
		proxyParams := url.Values{"proxy": {"1"}, "quality": {quality.String()}}
		proxyURL := withKey(r, playPath(platName, trackID), proxyParams)
		out := map[string]any{
			"mode": "proxy", "platform": platName, "track_id": trackID,
			"url": proxyURL, "proxy_url": proxyURL,
			"quality": info.Quality.String(), "format": info.Format,
		}
		if info.Size > 0 {
			out["size"] = info.Size
		}
		if direct {
			out["mode"], out["url"] = "direct", target
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if direct {
		w.Header().Set(playModeHeader, "direct")
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	w.Header().Set(playModeHeader, "proxy")
	if info.MaxChunkSize > 0 {
		s.proxyChunked(w, r, target, info)
		return
	}
	s.proxyPassthrough(w, r, target, info)
}

func (s *Server) newUpstreamRequest(r *http.Request, target string, info *platform.DownloadInfo) (*http.Request, error) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range info.Headers {
		req.Header.Set(k, v)
	}
	// The CDN must not compress audio: Range offsets refer to raw bytes.
	req.Header.Set("Accept-Encoding", "identity")
	return req, nil
}

// proxyPassthrough forwards one upstream request, passing Range through.
func (s *Server) proxyPassthrough(w http.ResponseWriter, r *http.Request, target string, info *platform.DownloadInfo) {
	req, err := s.newUpstreamRequest(r, target, info)
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	if v := r.Header.Get("If-Range"); v != "" {
		req.Header.Set("If-Range", v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_error", "stream request failed: "+err.Error())
		return
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
	default:
		writeError(w, http.StatusBadGateway, "upstream_error", fmt.Sprintf("cdn answered %d", resp.StatusCode))
		return
	}
	copyProxyHeaders(w.Header(), resp.Header, info.Format)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// proxyChunked serves sources that only accept bounded Range requests
// (DownloadInfo.MaxChunkSize) by stitching several upstream chunks together.
func (s *Server) proxyChunked(w http.ResponseWriter, r *http.Request, target string, info *platform.DownloadInfo) {
	total := info.Size
	contentType := ""
	if total <= 0 {
		probed, ct, err := s.probeSize(r, target, info)
		if err != nil {
			writeError(w, http.StatusBadGateway, "upstream_error", "size probe failed: "+err.Error())
			return
		}
		total, contentType = probed, ct
	}

	start, end, partial, ok := parseSingleRange(r.Header.Get("Range"), total)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		writeError(w, http.StatusRequestedRangeNotSatisfiable, "bad_request", "range not satisfiable")
		return
	}

	h := w.Header()
	if contentType == "" {
		contentType = contentTypeForFormat(info.Format)
	}
	h.Set("Content-Type", contentType)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	status := http.StatusOK
	if partial {
		status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}

	for pos := start; pos <= end; {
		chunkEnd := min(pos+info.MaxChunkSize-1, end)
		req, err := s.newUpstreamRequest(r, target, info)
		if err != nil {
			return
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", pos, chunkEnd))
		resp, err := s.client.Do(req)
		if err != nil {
			s.logWarn("chunked proxy request failed", "error", err)
			return
		}
		if resp.StatusCode != http.StatusPartialContent {
			resp.Body.Close()
			s.logWarn("chunked proxy got unexpected status", "status", resp.StatusCode)
			return
		}
		n, err := io.Copy(w, io.LimitReader(resp.Body, chunkEnd-pos+1))
		resp.Body.Close()
		if err != nil || n == 0 {
			return
		}
		pos += n
	}
}

// probeSize learns the total size from a one-byte Range request.
func (s *Server) probeSize(r *http.Request, target string, info *platform.DownloadInfo) (int64, string, error) {
	req, err := s.newUpstreamRequest(r, target, info)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode != http.StatusPartialContent {
		return 0, "", fmt.Errorf("cdn answered %d", resp.StatusCode)
	}
	cr := resp.Header.Get("Content-Range")
	slash := strings.LastIndexByte(cr, '/')
	if slash < 0 {
		return 0, "", errors.New("missing Content-Range total")
	}
	total, err := strconv.ParseInt(strings.TrimSpace(cr[slash+1:]), 10, 64)
	if err != nil || total <= 0 {
		return 0, "", errors.New("invalid Content-Range total")
	}
	return total, resp.Header.Get("Content-Type"), nil
}

// parseSingleRange parses one "bytes=" range against total. Absent,
// multi-range or malformed headers mean the whole body (partial=false), as
// RFC 9110 allows a server to ignore Range. ok=false means unsatisfiable.
func parseSingleRange(header string, total int64) (start, end int64, partial, ok bool) {
	whole := func() (int64, int64, bool, bool) { return 0, total - 1, false, total > 0 }
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "bytes=") {
		return whole()
	}
	spec := strings.TrimSpace(header[len("bytes="):])
	if strings.Contains(spec, ",") {
		return whole()
	}
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return whole()
	}
	first, last := strings.TrimSpace(spec[:dash]), strings.TrimSpace(spec[dash+1:])
	switch {
	case first == "" && last == "":
		return whole()
	case first == "":
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil || n <= 0 {
			return whole()
		}
		if n > total {
			n = total
		}
		return total - n, total - 1, true, true
	default:
		a, err := strconv.ParseInt(first, 10, 64)
		if err != nil || a < 0 {
			return whole()
		}
		if a >= total {
			return 0, 0, false, false
		}
		b := total - 1
		if last != "" {
			v, err := strconv.ParseInt(last, 10, 64)
			if err != nil || v < a {
				return whole()
			}
			if v < b {
				b = v
			}
		}
		return a, b, true, true
	}
}

func copyProxyHeaders(dst, src http.Header, format string) {
	for _, k := range proxiedResponseHeaders {
		if v := src.Get(k); v != "" {
			dst.Set(k, v)
		}
	}
	ct := strings.ToLower(strings.TrimSpace(dst.Get("Content-Type")))
	if ct == "" || strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "binary/") {
		dst.Set("Content-Type", contentTypeForFormat(format))
	}
}

func contentTypeForFormat(format string) string {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(format), ".")) {
	case "mp3":
		return "audio/mpeg"
	case "flac":
		return "audio/flac"
	case "m4a", "mp4", "aac", "alac":
		return "audio/mp4"
	case "ogg", "opus":
		return "audio/ogg"
	case "webm":
		return "audio/webm"
	case "wav":
		return "audio/wav"
	default:
		return "application/octet-stream"
	}
}

// playPath is /api/play/{platform}/{id} with each segment escaped.
func playPath(platName, trackID string) string {
	return "/api/play/" + url.PathEscape(platName) + "/" + escapeSegments(trackID)
}

// withKey appends params, plus ?key= when the caller authenticated with an
// API key (it cannot send headers on the follow-up request either).
func withKey(r *http.Request, p string, params url.Values) string {
	if params == nil {
		params = url.Values{}
	}
	if pr := principalFrom(r.Context()); pr != nil && pr.Via == viaAPIKey {
		params.Set("key", requestAPIKey(r, true))
	}
	if enc := params.Encode(); enc != "" {
		p += "?" + enc
	}
	return p
}
