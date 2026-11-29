package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const (
	// PlaylistsDirName is where exported .m3u8 files go, inside LibraryDir.
	PlaylistsDirName = "Playlists"
	// maxImportTracks bounds one import/sync.
	maxImportTracks = 2000
	importPageSize  = 100
	importBudget    = 2 * time.Minute
	maxNewItems     = 500
)

// importRetryDelay is the backoff unit between page retries (tests shrink it).
var importRetryDelay = time.Second

type playlistSourceDTO struct {
	Platform   string `json:"platform"`
	PlaylistID string `json:"playlist_id"`
	URL        string `json:"url"`
}

type playlistDTO struct {
	ID              uint               `json:"id"`
	Name            string             `json:"name"`
	Description     string             `json:"description"`
	Source          *playlistSourceDTO `json:"source"`
	ItemCount       int                `json:"item_count"`
	DownloadedCount int                `json:"downloaded_count"`
	CreatedAt       time.Time          `json:"created_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
	SyncedAt        *time.Time         `json:"synced_at"`
}

type playlistItemDTO struct {
	ID             uint     `json:"id"`
	Position       int      `json:"position"`
	Platform       string   `json:"platform"`
	TrackID        string   `json:"track_id"`
	Track          trackDTO `json:"track"`
	LibraryTrackID *uint    `json:"library_track_id"`
}

func toPlaylistDTO(p *db.PlaylistSummary) playlistDTO {
	out := playlistDTO{
		ID:              p.ID,
		Name:            p.Name,
		Description:     p.Description,
		ItemCount:       p.ItemCount,
		DownloadedCount: p.DownloadedCount,
		CreatedAt:       p.CreatedAt.UTC(),
		UpdatedAt:       p.UpdatedAt.UTC(),
	}
	if p.SyncedAt != nil {
		t := p.SyncedAt.UTC()
		out.SyncedAt = &t
	}
	if p.SourcePlatform != "" {
		out.Source = &playlistSourceDTO{Platform: p.SourcePlatform, PlaylistID: p.SourceID, URL: p.SourceURL}
	}
	return out
}

func (s *Server) itemDTO(ctx context.Context, it *db.PlaylistItemModel) playlistItemDTO {
	out := playlistItemDTO{ID: it.ID, Position: it.Position, Platform: it.Platform, TrackID: it.TrackID}
	if it.TrackJSON != "" {
		_ = json.Unmarshal([]byte(it.TrackJSON), &out.Track)
	}
	if out.Track.ID == "" {
		out.Track.ID, out.Track.Platform = it.TrackID, it.Platform
	}
	if out.Track.Artists == nil {
		out.Track.Artists = []artistDTO{}
	}
	if row, err := s.opts.Data.GetLibraryTrack(ctx, it.Platform, it.TrackID); err == nil && row != nil {
		id := row.ID
		out.LibraryTrackID = &id
	}
	return out
}

func newItem(platName string, t *platform.Track, fromSource bool) db.PlaylistItemModel {
	dto := toTrackDTO(t, platName)
	data, _ := json.Marshal(dto)
	return db.PlaylistItemModel{Platform: dto.Platform, TrackID: dto.ID, FromSource: fromSource, TrackJSON: string(data)}
}

func itemKey(platName, trackID string) string { return platName + "\x00" + trackID }

func (s *Server) playlistFromPath(w http.ResponseWriter, r *http.Request) *db.PlaylistSummary {
	id, ok := parseUintParam(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid playlist id")
		return nil
	}
	p, err := s.opts.Data.GetPlaylistSummary(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return nil
	}
	if p == nil {
		writeError(w, http.StatusNotFound, "not_found", "playlist not found")
		return nil
	}
	return p
}

func (s *Server) playlistResponse(ctx context.Context, id uint) (map[string]any, error) {
	p, err := s.opts.Data.GetPlaylistSummary(ctx, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errors.New("playlist vanished")
	}
	items, err := s.opts.Data.ListPlaylistItems(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]playlistItemDTO, 0, len(items))
	for i := range items {
		out = append(out, s.itemDTO(ctx, &items[i]))
	}
	return map[string]any{"playlist": toPlaylistDTO(p), "items": out}, nil
}

func (s *Server) publishPlaylist(ctx context.Context, id uint) {
	if p, err := s.opts.Data.GetPlaylistSummary(ctx, id); err == nil && p != nil {
		s.events.publish("playlist", "playlist.updated", map[string]any{"playlist": toPlaylistDTO(p)})
	}
}

func (s *Server) handlePlaylistList(w http.ResponseWriter, r *http.Request) {
	rows, err := s.opts.Data.ListPlaylists(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]playlistDTO, 0, len(rows))
	for i := range rows {
		out = append(out, toPlaylistDTO(&rows[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"playlists": out})
}

func (s *Server) handlePlaylistCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	p := &db.PlaylistModel{Name: name, Description: strings.TrimSpace(body.Description)}
	if err := s.opts.Data.CreatePlaylist(r.Context(), p, nil); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, toPlaylistDTO(&db.PlaylistSummary{PlaylistModel: *p}))
}

func (s *Server) handlePlaylistGet(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	resp, err := s.playlistResponse(r.Context(), p.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePlaylistPatch(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	var body struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	row := p.PlaylistModel
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "name must not be empty")
			return
		}
		row.Name = name
	}
	if body.Description != nil {
		row.Description = strings.TrimSpace(*body.Description)
	}
	if err := s.opts.Data.SavePlaylist(r.Context(), &row); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	updated, err := s.opts.Data.GetPlaylistSummary(r.Context(), p.ID)
	if err != nil || updated == nil {
		writeError(w, http.StatusInternalServerError, "internal", "reload playlist failed")
		return
	}
	s.events.publish("playlist", "playlist.updated", map[string]any{"playlist": toPlaylistDTO(updated)})
	writeJSON(w, http.StatusOK, toPlaylistDTO(updated))
}

func (s *Server) handlePlaylistDelete(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	if err := s.opts.Data.DeletePlaylist(r.Context(), p.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePlaylistAddItems(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	var body struct {
		Items []struct {
			Platform string `json:"platform"`
			TrackID  string `json:"track_id"`
		} `json:"items"`
		Position *int `json:"position"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	if len(body.Items) == 0 || len(body.Items) > maxNewItems {
		writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("items must hold 1..%d entries", maxNewItems))
		return
	}
	items := make([]db.PlaylistItemModel, 0, len(body.Items))
	for _, in := range body.Items {
		platName, ok := s.resolvePlatformName(in.Platform)
		trackID := strings.TrimSpace(in.TrackID)
		if !ok || trackID == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "each item needs a known platform and a track_id")
			return
		}
		// Best effort snapshot: an item is still added when metadata fails.
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		t, err := s.getFetcher().Track(ctx, s.opts.Platforms, platName, trackID)
		cancel()
		if err != nil || t == nil {
			t = &platform.Track{ID: trackID, Platform: platName}
		}
		items = append(items, newItem(platName, t, false))
	}
	if err := s.opts.Data.AddPlaylistItems(r.Context(), p.ID, items, body.Position); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]playlistItemDTO, 0, len(items))
	for i := range items {
		out = append(out, s.itemDTO(r.Context(), &items[i]))
	}
	s.publishPlaylist(r.Context(), p.ID)
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handlePlaylistDeleteItem(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	itemID, ok := parseUintParam(r.PathValue("item_id"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid item id")
		return
	}
	found, err := s.opts.Data.DeletePlaylistItem(r.Context(), p.ID, itemID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "item not found in playlist")
		return
	}
	s.publishPlaylist(r.Context(), p.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePlaylistReorder(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	var body struct {
		ItemIDs []uint `json:"item_ids"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	if err := s.opts.Data.ReorderPlaylistItems(r.Context(), p.ID, body.ItemIDs); err != nil {
		if errors.Is(err, db.ErrPlaylistOrderMismatch) {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.publishPlaylist(r.Context(), p.ID)
	w.WriteHeader(http.StatusNoContent)
}

// fetchCollection loads every track of a platform playlist (or album, for
// platforms whose playlist matcher also accepts album links), paging until
// TrackCount is reached, a page adds nothing new, or maxImportTracks. Each
// page is retried before giving up; complete is false when the platform
// reported more tracks than could be fetched.
func (s *Server) fetchCollection(ctx context.Context, platName, collectionID string) (*platform.Playlist, []platform.Track, bool, error) {
	plat := s.opts.Platforms.Get(platName)
	if plat == nil {
		return nil, nil, false, platform.NewNotFoundError(platName, "playlist", collectionID)
	}
	ctx, cancel := context.WithTimeout(ctx, importBudget)
	defer cancel()
	first, err := plat.GetPlaylist(ctx, collectionID)
	if err != nil {
		return nil, nil, false, err
	}
	if first == nil {
		return nil, nil, false, platform.NewNotFoundError(platName, "playlist", collectionID)
	}
	seen := map[string]bool{}
	var tracks []platform.Track
	add := func(list []platform.Track) int {
		n := 0
		for _, t := range list {
			id := strings.TrimSpace(t.ID)
			if id == "" || seen[id] || len(tracks) >= maxImportTracks {
				continue
			}
			seen[id] = true
			tracks = append(tracks, t)
			n++
		}
		return n
	}
	add(first.Tracks)
	want := min(first.TrackCount, maxImportTracks)
	// Page with the size the platform chose for the first page so every
	// offset is page-aligned: plugins map (offset, limit) to upstream pages,
	// and an unaligned window makes them fetch an oversized page (kuwo
	// answers that with HTTP 504 on large albums).
	pageSize := importPageSize
	if n := len(first.Tracks); n >= 10 && n <= 100 {
		pageSize = n
	}
	for len(tracks) < want {
		var page *platform.Playlist
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					return first, tracks, false, nil
				case <-time.After(time.Duration(attempt) * importRetryDelay):
				}
			}
			pctx := platform.WithPlaylistOffset(ctx, len(tracks))
			pctx = platform.WithPlaylistLimit(pctx, pageSize)
			page, err = plat.GetPlaylist(pctx, collectionID)
			if err == nil {
				break
			}
		}
		if err != nil {
			s.logWarn("playlist import: page fetch failed, keeping partial list", "platform", platName, "id", collectionID, "offset", len(tracks), "error", err)
			break
		}
		if page == nil || add(page.Tracks) == 0 {
			break
		}
	}
	return first, tracks, len(tracks) >= want, nil
}

const (
	maxCoverAlbumLookups = 30
	coverLookupBudget    = 20 * time.Second
)

func trackHasCover(t *platform.Track) bool {
	return strings.TrimSpace(t.CoverURL) != "" || (t.Album != nil && strings.TrimSpace(t.Album.CoverURL) != "")
}

// fillCovers gives tracks without artwork a cover_url: the collection's own
// cover when the collection is an album (album tracks often carry only the
// album id), otherwise the cover of each track's album looked up once per
// album (bounded).
func (s *Server) fillCovers(ctx context.Context, platName, collectionID string, src *platform.Playlist, tracks []platform.Track) {
	var missing []int
	for i := range tracks {
		if !trackHasCover(&tracks[i]) {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return
	}
	if src != nil && strings.TrimSpace(src.CoverURL) != "" && isAlbumCollection(collectionID, tracks) {
		for _, i := range missing {
			tracks[i].CoverURL = src.CoverURL
		}
		return
	}
	plat := s.opts.Platforms.Get(platName)
	if plat == nil {
		return
	}
	albums := map[string]string{}
	var order []string
	for _, i := range missing {
		if a := tracks[i].Album; a != nil && strings.TrimSpace(a.ID) != "" {
			if _, seen := albums[a.ID]; !seen && len(order) < maxCoverAlbumLookups {
				albums[a.ID] = ""
				order = append(order, a.ID)
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, coverLookupBudget)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, id := range order {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			actx, acancel := context.WithTimeout(ctx, 5*time.Second)
			defer acancel()
			if album, err := plat.GetAlbum(actx, id); err == nil && album != nil && album.CoverURL != "" {
				mu.Lock()
				albums[id] = album.CoverURL
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	for _, i := range missing {
		if a := tracks[i].Album; a != nil {
			if url := albums[a.ID]; url != "" {
				tracks[i].CoverURL = url
			}
		}
	}
}

// isAlbumCollection reports whether a collection is one album: the id says
// so (kuwo's "album:" prefix) or every track names the same album id.
func isAlbumCollection(collectionID string, tracks []platform.Track) bool {
	if strings.HasPrefix(collectionID, "album:") {
		return true
	}
	albumID := ""
	for i := range tracks {
		a := tracks[i].Album
		if a == nil || strings.TrimSpace(a.ID) == "" {
			return false
		}
		if albumID == "" {
			albumID = a.ID
		} else if a.ID != albumID {
			return false
		}
	}
	return albumID != ""
}

func (s *Server) handlePlaylistImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL  string  `json:"url"`
		Name *string `json:"name"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	raw := strings.TrimSpace(body.URL)
	if raw == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "url is required")
		return
	}
	platName, collectionID, ok := pipeline.MatchPlaylistURL(r.Context(), s.opts.Platforms, raw)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "not a supported playlist or album link")
		return
	}
	src, tracks, complete, err := s.fetchCollection(r.Context(), platName, collectionID)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	s.fillCovers(r.Context(), platName, collectionID, src, tracks)
	name := strings.TrimSpace(src.Title)
	if body.Name != nil && strings.TrimSpace(*body.Name) != "" {
		name = strings.TrimSpace(*body.Name)
	}
	if name == "" {
		name = platName + " " + collectionID
	}
	now := time.Now()
	sourceURL := strings.TrimSpace(src.URL)
	if sourceURL == "" {
		sourceURL = raw
	}
	p := &db.PlaylistModel{
		Name:           name,
		Description:    strings.TrimSpace(src.Description),
		SourcePlatform: platName,
		SourceID:       collectionID,
		SourceURL:      sourceURL,
		SyncedAt:       &now,
	}
	items := make([]db.PlaylistItemModel, 0, len(tracks))
	for i := range tracks {
		items = append(items, newItem(platName, &tracks[i], true))
	}
	if err := s.opts.Data.CreatePlaylist(r.Context(), p, items); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	resp, err := s.playlistResponse(r.Context(), p.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	resp["incomplete"] = !complete
	resp["source_track_count"] = src.TrackCount
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handlePlaylistSync(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	if p.SourcePlatform == "" || p.SourceID == "" {
		writeError(w, http.StatusConflict, "not_supported", "local playlist has no source to sync")
		return
	}
	src, tracks, complete, err := s.fetchCollection(r.Context(), p.SourcePlatform, p.SourceID)
	if err != nil {
		writePlatformError(w, err)
		return
	}
	s.fillCovers(r.Context(), p.SourcePlatform, p.SourceID, src, tracks)
	existing, err := s.opts.Data.ListPlaylistItems(r.Context(), p.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	fresh := make(map[string]*platform.Track, len(tracks))
	for i := range tracks {
		fresh[itemKey(p.SourcePlatform, tracks[i].ID)] = &tracks[i]
	}
	present := make(map[string]bool, len(existing))
	var remove []uint
	var update []db.PlaylistItemModel
	for _, it := range existing {
		key := itemKey(it.Platform, it.TrackID)
		present[key] = true
		t, inSource := fresh[key]
		switch {
		case it.FromSource && !inSource && complete:
			// Only a complete fetch proves a track left the source; a page
			// that failed must not delete the items it would have listed.
			remove = append(remove, it.ID)
		case inSource:
			u := newItem(p.SourcePlatform, t, true)
			u.ID = it.ID
			update = append(update, u)
		}
	}
	var add []db.PlaylistItemModel
	for i := range tracks {
		if !present[itemKey(p.SourcePlatform, tracks[i].ID)] {
			add = append(add, newItem(p.SourcePlatform, &tracks[i], true))
		}
	}
	if err := s.opts.Data.SyncPlaylistItems(r.Context(), p.ID, remove, add, update, time.Now()); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	updated, err := s.opts.Data.GetPlaylistSummary(r.Context(), p.ID)
	if err != nil || updated == nil {
		writeError(w, http.StatusInternalServerError, "internal", "reload playlist failed")
		return
	}
	dto := toPlaylistDTO(updated)
	s.events.publish("playlist", "playlist.updated", map[string]any{"playlist": dto})
	writeJSON(w, http.StatusOK, map[string]any{
		"added": len(add), "removed": len(remove), "playlist": dto,
		"incomplete": !complete, "source_track_count": src.TrackCount,
	})
}

func (s *Server) handlePlaylistDownload(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	var body struct {
		Quality string `json:"quality"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
			return
		}
	}
	quality, err := s.parseQualityOr(body.Quality, s.defaultDownloadQuality())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid quality: "+body.Quality)
		return
	}
	items, err := s.opts.Data.ListPlaylistItems(r.Context(), p.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	jobs := []downloadJobDTO{}
	skipped := 0
	seen := map[string]bool{}
	var failed []map[string]any
	for _, it := range items {
		key := itemKey(it.Platform, it.TrackID)
		if seen[key] {
			continue
		}
		seen[key] = true
		if row, err := s.opts.Data.GetLibraryTrack(r.Context(), it.Platform, it.TrackID); err == nil && row != nil {
			skipped++
			continue
		}
		var snap trackDTO
		if json.Unmarshal([]byte(it.TrackJSON), &snap) == nil && snap.Title != "" {
			s.rememberTrackDTO(it.Platform, it.TrackID, snap)
		}
		job, _, code, err := s.enqueue(r.Context(), it.Platform, it.TrackID, quality)
		if err != nil {
			failed = append(failed, map[string]any{"platform": it.Platform, "track_id": it.TrackID, "error": apiError{Code: code, Message: err.Error()}})
			continue
		}
		jobs = append(jobs, s.jobDTO(r.Context(), job))
	}
	resp := map[string]any{"jobs": jobs, "skipped": skipped}
	if len(failed) > 0 {
		resp["failed"] = failed
	}
	writeJSON(w, http.StatusAccepted, resp)
}

func (s *Server) rememberTrackDTO(platName, trackID string, t trackDTO) {
	names := make([]string, 0, len(t.Artists))
	for _, a := range t.Artists {
		names = append(names, a.Name)
	}
	m := trackMeta{Title: t.Title, Artist: strings.Join(names, ", ")}
	if t.Album != nil {
		m.Album = t.Album.Title
	}
	s.setTrackMeta(platName, trackID, m)
}

// buildM3U8 renders the downloaded items of a playlist with paths relative to
// LibraryDir/Playlists/ ("../Artist/Album/NN Title.ext"), so the file works
// wherever the library is mounted (Navidrome, xiaomusic, a desktop player).
func (s *Server) buildM3U8(ctx context.Context, p *db.PlaylistSummary) (string, int, int, error) {
	items, err := s.opts.Data.ListPlaylistItems(ctx, p.ID)
	if err != nil {
		return "", 0, 0, err
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#PLAYLIST:" + oneLine(p.Name) + "\n")
	entries, missing := 0, 0
	for _, it := range items {
		row, err := s.opts.Data.GetLibraryTrack(ctx, it.Platform, it.TrackID)
		if err != nil || row == nil {
			missing++
			continue
		}
		if _, _, err := s.libraryFile(row.RelPath); err != nil {
			missing++
			continue
		}
		title := row.Title
		if row.Artist != "" {
			title = row.Artist + " - " + row.Title
		}
		dur := row.DurationSec
		if dur <= 0 {
			dur = -1
		}
		fmt.Fprintf(&b, "#EXTINF:%d,%s\n", dur, oneLine(title))
		b.WriteString(path.Join("..", row.RelPath) + "\n")
		entries++
	}
	return b.String(), entries, missing, nil
}

func oneLine(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
}

func (s *Server) handlePlaylistM3U8(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	text, _, _, err := s.buildM3U8(r.Context(), p)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", "inline; filename=\"playlist-"+strconv.FormatUint(uint64(p.ID), 10)+".m3u8\"")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(text))
}

func (s *Server) handlePlaylistExport(w http.ResponseWriter, r *http.Request) {
	p := s.playlistFromPath(w, r)
	if p == nil {
		return
	}
	text, entries, missing, err := s.buildM3U8(r.Context(), p)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	rel := path.Join(PlaylistsDirName, library.SanitizeComponent(p.Name, "Playlist "+strconv.FormatUint(uint64(p.ID), 10))+".m3u8")
	abs, err := s.opts.Library.AbsPath(rel)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	tmp := abs + ".part"
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": rel, "entries": entries, "missing": missing})
}
