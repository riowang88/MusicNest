package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/library"
)

// handleQuick is the one-shot endpoint for smart speakers and Shortcuts:
// resolve q, then either hand back a playable URL or queue a download.
func (s *Server) handleQuick(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	if query == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "q is required")
		return
	}
	action := strings.ToLower(strings.TrimSpace(q.Get("action")))
	if action == "" {
		action = "play"
	}
	if action != "play" && action != "download" {
		writeError(w, http.StatusBadRequest, "bad_request", "action must be play or download")
		return
	}
	qualityRaw := strings.TrimSpace(q.Get("quality"))

	platName, trackID, ok := s.resolveQuery(r.Context(), query)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "could not resolve query to a track")
		return
	}

	if action == "download" {
		if !s.libraryEnabled() {
			writeError(w, http.StatusServiceUnavailable, "library_disabled", "music library is not available (check LibraryDir)")
			return
		}
		quality, err := s.parseQualityOr(qualityRaw, s.defaultDownloadQuality())
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid quality: "+qualityRaw)
			return
		}
		job, status, code, err := s.enqueue(r.Context(), platName, trackID, quality)
		if err != nil {
			writeError(w, status, code, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, s.jobDTO(r.Context(), job))
		return
	}

	playPath := "/api/play/" + url.PathEscape(platName) + "/" + escapeSegments(trackID)
	params := url.Values{}
	// A speaker fetches the URL without our headers or cookies, so it carries
	// the API key the caller used. Session callers get a key-less URL (their
	// browser sends the cookie).
	if p := principalFrom(r.Context()); p != nil && p.Via == viaAPIKey {
		params.Set("key", requestAPIKey(r, true))
	}
	if qualityRaw != "" {
		params.Set("quality", qualityRaw)
	}
	if enc := params.Encode(); enc != "" {
		playPath += "?" + enc
	}

	if strings.EqualFold(q.Get("format"), "json") {
		out := map[string]any{
			"platform":   platName,
			"track_id":   trackID,
			"url":        absoluteURL(r, playPath),
			"track":      nil,
			"in_library": false,
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if t, err := s.getFetcher().Track(ctx, s.opts.Platforms, platName, trackID); err == nil && t != nil {
			out["track"] = toTrackDTO(t, platName)
		}
		if s.libraryEnabled() {
			if row, err := s.opts.Data.GetLibraryTrack(r.Context(), platName, trackID); err == nil && row != nil {
				out["in_library"] = true
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, playPath, http.StatusFound)
}

func escapeSegments(id string) string {
	parts := strings.Split(id, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// absoluteURL builds an absolute URL for p on the host the client used.
func absoluteURL(r *http.Request, p string) string {
	scheme := "http"
	if requestIsHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + p
}

// handleOnlineLyrics returns lyrics for any track: the library sidecar when
// the track is downloaded, otherwise the platform's lyrics converted to LRC.
func (s *Server) handleOnlineLyrics(w http.ResponseWriter, r *http.Request) {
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
	format, ok := lyricsFormat(w, r)
	if !ok {
		return
	}
	if s.libraryEnabled() {
		if row, err := s.opts.Data.GetLibraryTrack(r.Context(), platName, trackID); err == nil && row != nil {
			if text, err := s.readLibraryLyrics(row); err == nil {
				writeLyrics(w, format, text, "library")
				return
			}
		}
	}
	plat := s.opts.Platforms.Get(platName)
	if plat == nil || !plat.SupportsLyrics() {
		writeError(w, http.StatusConflict, "not_supported", platName+" does not provide lyrics")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	lyrics, err := plat.GetLyrics(ctx, trackID)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	// JSON always carries the translation (a separate field the player can
	// hide); LRC merges it only on request, like the library sidecar setting.
	translation := format == "json" || r.URL.Query().Get("translation") == "1"
	text := library.RenderLRC(lyrics, platName, translation)
	if strings.TrimSpace(text) == "" {
		writeError(w, http.StatusNotFound, "not_found", "no lyrics")
		return
	}
	writeLyrics(w, format, text, "online")
}
