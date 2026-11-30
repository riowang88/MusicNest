package web

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
)

// Library is the part of *library.Service the web layer drives. Job rows are
// read through DataStore (same database).
type Library interface {
	Enqueue(ctx context.Context, req library.Request) (*db.DownloadJobModel, error)
	Cancel(ctx context.Context, id uint) (bool, error)
	Subscribe(buffer int) (<-chan library.Event, func())
	AbsPath(rel string) (string, error)
	Dir() string
}

var _ Library = (*library.Service)(nil)

// DataStore reads library rows and jobs and persists playlists.
// *db.Repository implements it.
type DataStore interface {
	GetLibraryTrack(ctx context.Context, platformName, trackID string) (*db.LibraryTrackModel, error)
	GetLibraryTrackByID(ctx context.Context, id uint) (*db.LibraryTrackModel, error)
	DeleteLibraryTrack(ctx context.Context, id uint) error
	ListLibraryTracksFiltered(ctx context.Context, q db.LibraryTrackQuery) ([]db.LibraryTrackModel, int64, error)
	ListLibraryArtists(ctx context.Context, q db.LibraryAggregateQuery) ([]db.LibraryArtist, int64, error)
	ListLibraryAlbums(ctx context.Context, q db.LibraryAggregateQuery) ([]db.LibraryAlbum, int64, error)

	GetDownloadJob(ctx context.Context, id uint) (*db.DownloadJobModel, error)
	ListDownloadJobsPage(ctx context.Context, states []string, outcomes []string, beforeID uint, limit int) ([]db.DownloadJobModel, error)
	DeleteDownloadJob(ctx context.Context, id uint) error

	CreatePlaylist(ctx context.Context, p *db.PlaylistModel, items []db.PlaylistItemModel) error
	GetPlaylist(ctx context.Context, id uint) (*db.PlaylistModel, error)
	SavePlaylist(ctx context.Context, p *db.PlaylistModel) error
	DeletePlaylist(ctx context.Context, id uint) error
	ListPlaylists(ctx context.Context) ([]db.PlaylistSummary, error)
	GetPlaylistSummary(ctx context.Context, id uint) (*db.PlaylistSummary, error)
	ListPlaylistItems(ctx context.Context, playlistID uint) ([]db.PlaylistItemModel, error)
	PlaylistIDsContaining(ctx context.Context, platformName, trackID string) ([]uint, error)
	AddPlaylistItems(ctx context.Context, playlistID uint, items []db.PlaylistItemModel, position *int) error
	DeletePlaylistItem(ctx context.Context, playlistID, itemID uint) (bool, error)
	ReorderPlaylistItems(ctx context.Context, playlistID uint, itemIDs []uint) error
	SyncPlaylistItems(ctx context.Context, playlistID uint, removeIDs []uint, add []db.PlaylistItemModel, update []db.PlaylistItemModel, syncedAt time.Time) error

	AppendPlayEvent(ctx context.Context, e *db.PlayEventModel) error
	ListPlayEvents(ctx context.Context, limit int, beforeID uint) ([]db.PlayEventModel, error)
	ListPlayEventsSince(ctx context.Context, since time.Time, limit int) ([]db.PlayEventModel, error)
	CountPlayEvents(ctx context.Context) (int64, error)
}

var _ DataStore = (*db.Repository)(nil)

func (s *Server) libraryEnabled() bool {
	return s.opts.Library != nil && s.opts.Data != nil
}

// needLibrary answers 503 library_disabled when the library is not running
// (LibraryDir unusable or not configured).
func (s *Server) needLibrary(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.libraryEnabled() {
			writeError(w, http.StatusServiceUnavailable, "library_disabled", "music library is not available (check LibraryDir)")
			return
		}
		h(w, r)
	}
}

type libraryTrackDTO struct {
	ID          uint      `json:"id"`
	Platform    string    `json:"platform"`
	TrackID     string    `json:"track_id"`
	Title       string    `json:"title"`
	Artist      string    `json:"artist"`
	AlbumArtist string    `json:"album_artist"`
	Album       string    `json:"album"`
	Year        int       `json:"year,omitempty"`
	TrackNumber int       `json:"track_number,omitempty"`
	DiscNumber  int       `json:"disc_number,omitempty"`
	DurationMS  int64     `json:"duration_ms"`
	Quality     string    `json:"quality"`
	Format      string    `json:"format"`
	Size        int64     `json:"size"`
	Path        string    `json:"path"`
	HasLyrics   bool      `json:"has_lyrics"`
	HasCover    bool      `json:"has_cover"`
	AddedAt     time.Time `json:"added_at"`
}

func toLibraryTrackDTO(t *db.LibraryTrackModel) libraryTrackDTO {
	return libraryTrackDTO{
		ID:          t.ID,
		Platform:    t.Platform,
		TrackID:     t.TrackID,
		Title:       t.Title,
		Artist:      t.Artist,
		AlbumArtist: t.AlbumArtist,
		Album:       t.Album,
		Year:        t.Year,
		TrackNumber: t.TrackNumber,
		DiscNumber:  t.DiscNumber,
		DurationMS:  int64(t.DurationSec) * 1000,
		Quality:     t.Quality,
		Format:      t.Format,
		Size:        t.SizeBytes,
		Path:        t.RelPath,
		HasLyrics:   t.LyricsRelPath != "",
		HasCover:    t.CoverRelPath != "",
		AddedAt:     t.CreatedAt.UTC(),
	}
}

var errUnsafePath = errors.New("path outside the library")

// libraryFile resolves a stored library-relative path to an existing regular
// file inside LibraryDir. It goes through library.AbsPath (no "..", no
// absolute paths), refuses the .incoming work area, and refuses symlinks that
// lead out of the library.
func (s *Server) libraryFile(rel string) (string, os.FileInfo, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", nil, os.ErrNotExist
	}
	abs, err := s.opts.Library.AbsPath(rel)
	if err != nil {
		return "", nil, errUnsafePath
	}
	root := filepath.Clean(s.opts.Library.Dir())
	inner, err := filepath.Rel(root, abs)
	if err != nil {
		return "", nil, errUnsafePath
	}
	first := strings.SplitN(filepath.ToSlash(inner), "/", 2)[0]
	if first == library.IncomingDirName || first == ".." {
		return "", nil, errUnsafePath
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, err
	}
	realAbs, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", nil, err
	}
	if realAbs != realRoot && !strings.HasPrefix(realAbs, realRoot+string(filepath.Separator)) {
		return "", nil, errUnsafePath
	}
	st, err := os.Stat(realAbs)
	if err != nil {
		return "", nil, err
	}
	if !st.Mode().IsRegular() {
		return "", nil, os.ErrNotExist
	}
	return realAbs, st, nil
}

// serveLibraryFile streams a library file with Range, ETag and
// Last-Modified support (http.ServeContent).
func (s *Server) serveLibraryFile(w http.ResponseWriter, r *http.Request, rel, contentType string) {
	abs, st, err := s.libraryFile(rel)
	if err != nil {
		if errors.Is(err, errUnsafePath) {
			writeError(w, http.StatusForbidden, "forbidden", "path outside the library")
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	defer f.Close()
	h := w.Header()
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("ETag", fmt.Sprintf(`"%x-%x"`, st.Size(), st.ModTime().UnixNano()))
	// Library files are immutable per ETag; let the browser revalidate.
	h.Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, filepath.Base(abs), st.ModTime(), f)
}

// libraryHit returns the library row for a source track when its file is
// present, or nil.
func (s *Server) libraryHit(ctx context.Context, platName, trackID string) *db.LibraryTrackModel {
	if !s.libraryEnabled() {
		return nil
	}
	row, err := s.opts.Data.GetLibraryTrack(ctx, platName, trackID)
	if err != nil || row == nil {
		return nil
	}
	if _, _, err := s.libraryFile(row.RelPath); err != nil {
		return nil // file vanished: fall back to online playback
	}
	return row
}

func parseUintParam(raw string) (uint, bool) {
	n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil || n == 0 || n > uint64(^uint(0)) {
		return 0, false
	}
	return uint(n), true
}

// libraryTrackFromPath loads the track named by {id}, answering 400/404 itself.
func (s *Server) libraryTrackFromPath(w http.ResponseWriter, r *http.Request) *db.LibraryTrackModel {
	id, ok := parseUintParam(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid track id")
		return nil
	}
	row, err := s.opts.Data.GetLibraryTrackByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return nil
	}
	if row == nil {
		writeError(w, http.StatusNotFound, "not_found", "library track not found")
		return nil
	}
	return row
}

func (s *Server) handleLibraryList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := db.LibraryTrackQuery{
		Q:      q.Get("q"),
		Artist: q.Get("artist"),
		Album:  q.Get("album"),
		Sort:   strings.TrimSpace(q.Get("sort")),
		Limit:  100,
	}
	switch query.Sort {
	case "", "added", "title", "artist":
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "sort must be added, title or artist")
		return
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return
		}
		query.Limit = min(n, 500)
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
			return
		}
		query.Offset = n
	}
	rows, total, err := s.opts.Data.ListLibraryTracksFiltered(r.Context(), query)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]libraryTrackDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toLibraryTrackDTO(&rows[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tracks": out, "total": total})
}

// aggregateQuery parses q / artist / sort / limit / offset for the artist
// and album listings; it answers 400 itself.
func aggregateQuery(w http.ResponseWriter, r *http.Request) (db.LibraryAggregateQuery, bool) {
	v := r.URL.Query()
	q := db.LibraryAggregateQuery{Q: v.Get("q"), Artist: v.Get("artist"), Sort: strings.TrimSpace(v.Get("sort")), Limit: 100}
	switch q.Sort {
	case "", "name", "added":
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "sort must be name or added")
		return q, false
	}
	if raw := v.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be a positive integer")
			return q, false
		}
		q.Limit = min(n, 500)
	}
	if raw := v.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
			return q, false
		}
		q.Offset = n
	}
	return q, true
}

func coverURL(r *http.Request, id *uint) any {
	if id == nil {
		return nil
	}
	return withKey(r, fmt.Sprintf("/api/library/tracks/%d/cover", *id), nil)
}

func (s *Server) handleLibraryArtists(w http.ResponseWriter, r *http.Request) {
	q, ok := aggregateQuery(w, r)
	if !ok {
		return
	}
	rows, total, err := s.opts.Data.ListLibraryArtists(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		out = append(out, map[string]any{
			"name": a.Name, "track_count": a.TrackCount, "album_count": a.AlbumCount,
			"cover_track_id": a.CoverTrackID, "cover_url": coverURL(r, a.CoverTrackID),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"artists": out, "total": total})
}

func (s *Server) handleLibraryAlbums(w http.ResponseWriter, r *http.Request) {
	q, ok := aggregateQuery(w, r)
	if !ok {
		return
	}
	rows, total, err := s.opts.Data.ListLibraryAlbums(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, a := range rows {
		item := map[string]any{
			"album": a.Album, "album_artist": a.AlbumArtist, "track_count": a.TrackCount,
			"duration_ms":    int64(a.DurationSec) * 1000,
			"cover_track_id": a.CoverTrackID, "cover_url": coverURL(r, a.CoverTrackID),
		}
		if a.Year > 0 {
			item["year"] = a.Year
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"albums": out, "total": total})
}

func (s *Server) handleLibraryGet(w http.ResponseWriter, r *http.Request) {
	if row := s.libraryTrackFromPath(w, r); row != nil {
		writeJSON(w, http.StatusOK, toLibraryTrackDTO(row))
	}
}

func (s *Server) handleLibraryStream(w http.ResponseWriter, r *http.Request) {
	if row := s.libraryTrackFromPath(w, r); row != nil {
		w.Header().Set(playModeHeader, "library")
		s.serveLibraryFile(w, r, row.RelPath, contentTypeForFormat(row.Format))
	}
}

func (s *Server) handleLibraryCover(w http.ResponseWriter, r *http.Request) {
	row := s.libraryTrackFromPath(w, r)
	if row == nil {
		return
	}
	if row.CoverRelPath == "" {
		writeError(w, http.StatusNotFound, "not_found", "no cover")
		return
	}
	ct := "image/jpeg"
	if strings.EqualFold(filepath.Ext(row.CoverRelPath), ".png") {
		ct = "image/png"
	}
	s.serveLibraryFile(w, r, row.CoverRelPath, ct)
}

func (s *Server) handleLibraryLyrics(w http.ResponseWriter, r *http.Request) {
	row := s.libraryTrackFromPath(w, r)
	if row == nil {
		return
	}
	format, ok := lyricsFormat(w, r)
	if !ok {
		return
	}
	text, err := s.readLibraryLyrics(row)
	if err != nil {
		if errors.Is(err, errUnsafePath) {
			writeError(w, http.StatusForbidden, "forbidden", "path outside the library")
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "no lyrics")
		return
	}
	writeLyrics(w, format, text, "library")
}

func (s *Server) readLibraryLyrics(row *db.LibraryTrackModel) (string, error) {
	if row == nil || row.LyricsRelPath == "" {
		return "", os.ErrNotExist
	}
	abs, st, err := s.libraryFile(row.LyricsRelPath)
	if err != nil {
		return "", err
	}
	if st.Size() > 4<<20 {
		return "", errors.New("lyrics file too large")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", os.ErrNotExist
	}
	return string(data), nil
}

func (s *Server) handleLibraryDelete(w http.ResponseWriter, r *http.Request) {
	row := s.libraryTrackFromPath(w, r)
	if row == nil {
		return
	}
	deleteFile := false
	if raw := r.URL.Query().Get("delete_file"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "delete_file must be true or false")
			return
		}
		deleteFile = v
	}
	if err := s.opts.Data.DeleteLibraryTrack(r.Context(), row.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if deleteFile {
		for _, rel := range []string{row.RelPath, row.LyricsRelPath} {
			abs, _, err := s.libraryFile(rel)
			if err != nil {
				continue
			}
			if err := os.Remove(abs); err != nil {
				s.logWarn("library delete: remove file failed", "path", rel, "error", err)
			}
		}
		s.pruneEmptyDirs(row.RelPath)
	}
	s.audit(r, principalFrom(r.Context()).Role, "library.delete", row.RelPath, map[string]any{"id": row.ID, "delete_file": deleteFile}, true)
	s.events.publish("library", "library.removed", map[string]any{"track": toLibraryTrackDTO(row)})
	w.WriteHeader(http.StatusNoContent)
}

// pruneEmptyDirs removes the album and artist directories of rel when they
// are now empty. Directories holding only cover.jpg count as empty.
func (s *Server) pruneEmptyDirs(rel string) {
	root := filepath.Clean(s.opts.Library.Dir())
	dir := filepath.Dir(filepath.FromSlash(rel))
	for i := 0; i < 3 && dir != "." && dir != ""; i++ {
		abs, err := s.opts.Library.AbsPath(dir)
		if err != nil || filepath.Clean(abs) == root {
			return
		}
		entries, err := os.ReadDir(abs)
		if err != nil {
			return
		}
		if len(entries) == 1 && entries[0].Name() == library.CoverFileName {
			_ = os.Remove(filepath.Join(abs, library.CoverFileName))
			entries = nil
		}
		if len(entries) > 0 || os.Remove(abs) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// ---- lyrics helpers (shared with the online lyrics endpoint) ----

func lyricsFormat(w http.ResponseWriter, r *http.Request) (string, bool) {
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	switch format {
	case "":
		return "lrc", true
	case "lrc", "json":
		return format, true
	}
	writeError(w, http.StatusBadRequest, "bad_request", "format must be lrc or json")
	return "", false
}

func writeLyrics(w http.ResponseWriter, format, text, source string) {
	w.Header().Set("X-MusicNest-Lyrics-Source", source)
	if format == "json" {
		writeJSON(w, http.StatusOK, map[string]any{"lines": parseLRCLines(text)})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text))
}

type lyricLineDTO struct {
	TimeMS      int64  `json:"time_ms"`
	Text        string `json:"text"`
	Translation string `json:"translation,omitempty"`
}

var lrcTagPattern = regexp.MustCompile(`^\[(\d{1,3}):(\d{1,2})(?:[.:](\d{1,3}))?\]`)

// parseLRCLines turns LRC text into timed lines sorted by time. Metadata tags
// ([ar:], [ti:] …) and untimed lines are skipped. A second line with the same
// timestamp (how merged translations are written) becomes the translation.
func parseLRCLines(text string) []lyricLineDTO {
	type entry struct {
		ms   int64
		text string
	}
	var entries []entry
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		var times []int64
		for {
			m := lrcTagPattern.FindStringSubmatch(line)
			if m == nil {
				break
			}
			min, _ := strconv.ParseInt(m[1], 10, 64)
			sec, _ := strconv.ParseInt(m[2], 10, 64)
			var frac int64
			if m[3] != "" {
				frac, _ = strconv.ParseInt(m[3], 10, 64)
				switch len(m[3]) {
				case 1:
					frac *= 100
				case 2:
					frac *= 10
				}
			}
			times = append(times, min*60000+sec*1000+frac)
			line = strings.TrimSpace(line[len(m[0]):])
		}
		for _, t := range times {
			entries = append(entries, entry{ms: t, text: line})
		}
	}
	// Stable sort by time keeps file order for equal timestamps.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].ms < entries[j].ms })
	out := make([]lyricLineDTO, 0, len(entries))
	for _, e := range entries {
		if n := len(out); n > 0 && out[n-1].TimeMS == e.ms && out[n-1].Translation == "" && out[n-1].Text != "" {
			if e.text != "" && e.text != out[n-1].Text {
				out[n-1].Translation = e.text
			}
			continue
		}
		out = append(out, lyricLineDTO{TimeMS: e.ms, Text: e.text})
	}
	return out
}
