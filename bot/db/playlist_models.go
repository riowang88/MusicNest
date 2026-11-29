package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// PlaylistModel is a local playlist owned by the Web UI. Its items need not be
// downloaded. Source* are set when the playlist was imported from a platform
// playlist or album and can be re-synced; they are empty for a purely local one.
type PlaylistModel struct {
	ID          uint `gorm:"primaryKey"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Name        string `gorm:"not null"`
	Description string

	SourcePlatform string
	SourceID       string
	SourceURL      string
	SyncedAt       *time.Time
}

func (PlaylistModel) TableName() string { return "playlists" }

// PlaylistItemModel is one entry of a playlist, keyed by its source track.
// TrackJSON is a snapshot of the track metadata (the Web API Track shape) so
// the playlist renders without a platform round trip. FromSource marks items
// that came from the source playlist: a sync may remove those, never the ones
// added by hand.
type PlaylistItemModel struct {
	ID         uint `gorm:"primaryKey"`
	CreatedAt  time.Time
	PlaylistID uint   `gorm:"not null;index:idx_playlist_items_order,priority:1"`
	Position   int    `gorm:"not null;index:idx_playlist_items_order,priority:2"`
	Platform   string `gorm:"not null"`
	TrackID    string `gorm:"not null"`
	FromSource bool   `gorm:"not null;default:false"`
	TrackJSON  string
}

func (PlaylistItemModel) TableName() string { return "playlist_items" }

// PlaylistSummary is a playlist with its item counts.
type PlaylistSummary struct {
	PlaylistModel
	ItemCount       int
	DownloadedCount int
}

func migratePlaylistTables(dataDB *gorm.DB) error {
	return dataDB.AutoMigrate(&PlaylistModel{}, &PlaylistItemModel{})
}

// CreatePlaylist inserts a playlist and, in the same transaction, its items
// (positions are assigned in slice order).
func (r *Repository) CreatePlaylist(ctx context.Context, p *PlaylistModel, items []PlaylistItemModel) error {
	if p == nil {
		return errors.New("nil playlist")
	}
	return r.dataDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(p).Error; err != nil {
			return err
		}
		if len(items) == 0 {
			return nil
		}
		for i := range items {
			items[i].ID = 0
			items[i].PlaylistID = p.ID
			items[i].Position = i
		}
		return tx.CreateInBatches(items, 200).Error
	})
}

// GetPlaylist returns a playlist by ID, or nil.
func (r *Repository) GetPlaylist(ctx context.Context, id uint) (*PlaylistModel, error) {
	var p PlaylistModel
	err := r.dataDB.WithContext(ctx).First(&p, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// SavePlaylist updates every column of an existing playlist.
func (r *Repository) SavePlaylist(ctx context.Context, p *PlaylistModel) error {
	if p == nil || p.ID == 0 {
		return errors.New("playlist without id")
	}
	return r.dataDB.WithContext(ctx).Save(p).Error
}

// DeletePlaylist removes a playlist and its items. Library files are untouched.
func (r *Repository) DeletePlaylist(ctx context.Context, id uint) error {
	return r.dataDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("playlist_id = ?", id).Delete(&PlaylistItemModel{}).Error; err != nil {
			return err
		}
		return tx.Delete(&PlaylistModel{}, id).Error
	})
}

const playlistCountsSQL = `SELECT p.*,
  (SELECT COUNT(*) FROM playlist_items i WHERE i.playlist_id = p.id) AS item_count,
  (SELECT COUNT(*) FROM playlist_items i JOIN library_tracks t
     ON t.platform = i.platform AND t.track_id = i.track_id
   WHERE i.playlist_id = p.id) AS downloaded_count
FROM playlists p`

// ListPlaylists returns every playlist, newest first, with item counts.
func (r *Repository) ListPlaylists(ctx context.Context) ([]PlaylistSummary, error) {
	var out []PlaylistSummary
	err := r.dataDB.WithContext(ctx).Raw(playlistCountsSQL + " ORDER BY p.id DESC").Scan(&out).Error
	return out, err
}

// GetPlaylistSummary returns one playlist with its counts, or nil.
func (r *Repository) GetPlaylistSummary(ctx context.Context, id uint) (*PlaylistSummary, error) {
	var out []PlaylistSummary
	if err := r.dataDB.WithContext(ctx).Raw(playlistCountsSQL+" WHERE p.id = ?", id).Scan(&out).Error; err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return &out[0], nil
}

// ListPlaylistItems returns a playlist's items in order.
func (r *Repository) ListPlaylistItems(ctx context.Context, playlistID uint) ([]PlaylistItemModel, error) {
	var items []PlaylistItemModel
	err := r.dataDB.WithContext(ctx).Where("playlist_id = ?", playlistID).Order("position, id").Find(&items).Error
	return items, err
}

// AddPlaylistItems inserts items at position (nil or out of range appends)
// and renumbers the playlist so positions stay 0..n-1. The inserted rows get
// their IDs and positions filled.
func (r *Repository) AddPlaylistItems(ctx context.Context, playlistID uint, items []PlaylistItemModel, position *int) error {
	if len(items) == 0 {
		return nil
	}
	return r.dataDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing []PlaylistItemModel
		if err := tx.Where("playlist_id = ?", playlistID).Order("position, id").Find(&existing).Error; err != nil {
			return err
		}
		at := len(existing)
		if position != nil && *position >= 0 && *position < at {
			at = *position
		}
		for i := range items {
			items[i].ID = 0
			items[i].PlaylistID = playlistID
			items[i].Position = at + i
		}
		if err := tx.CreateInBatches(items, 200).Error; err != nil {
			return err
		}
		for i := at; i < len(existing); i++ {
			if err := tx.Model(&PlaylistItemModel{}).Where("id = ?", existing[i].ID).
				Update("position", i+len(items)).Error; err != nil {
				return err
			}
		}
		return touchPlaylist(tx, playlistID)
	})
}

// DeletePlaylistItem removes one item and closes the gap. It reports whether
// the item belonged to the playlist.
func (r *Repository) DeletePlaylistItem(ctx context.Context, playlistID, itemID uint) (bool, error) {
	found := false
	err := r.dataDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("playlist_id = ? AND id = ?", playlistID, itemID).Delete(&PlaylistItemModel{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		found = true
		if err := renumberPlaylist(tx, playlistID); err != nil {
			return err
		}
		return touchPlaylist(tx, playlistID)
	})
	return found, err
}

// ErrPlaylistOrderMismatch is returned when a reorder request is not a
// permutation of the playlist's items.
var ErrPlaylistOrderMismatch = errors.New("item_ids must list every item of the playlist exactly once")

// ReorderPlaylistItems sets positions from itemIDs, which must be a
// permutation of the playlist's item IDs.
func (r *Repository) ReorderPlaylistItems(ctx context.Context, playlistID uint, itemIDs []uint) error {
	return r.dataDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []uint
		if err := tx.Model(&PlaylistItemModel{}).Where("playlist_id = ?", playlistID).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) != len(itemIDs) {
			return ErrPlaylistOrderMismatch
		}
		have := make(map[uint]bool, len(ids))
		for _, id := range ids {
			have[id] = true
		}
		for _, id := range itemIDs {
			if !have[id] {
				return ErrPlaylistOrderMismatch
			}
			delete(have, id) // duplicates fail on the second sighting
		}
		for pos, id := range itemIDs {
			if err := tx.Model(&PlaylistItemModel{}).Where("id = ?", id).Update("position", pos).Error; err != nil {
				return err
			}
		}
		return touchPlaylist(tx, playlistID)
	})
}

// SyncPlaylistItems applies a source re-sync: removeIDs are deleted, add are
// appended, update rows get a fresh TrackJSON, and the playlist's SyncedAt is
// set. Positions are renumbered.
func (r *Repository) SyncPlaylistItems(ctx context.Context, playlistID uint, removeIDs []uint, add []PlaylistItemModel, update []PlaylistItemModel, syncedAt time.Time) error {
	return r.dataDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(removeIDs) > 0 {
			if err := tx.Where("playlist_id = ? AND id IN ?", playlistID, removeIDs).Delete(&PlaylistItemModel{}).Error; err != nil {
				return err
			}
		}
		for _, u := range update {
			if err := tx.Model(&PlaylistItemModel{}).Where("playlist_id = ? AND id = ?", playlistID, u.ID).
				Update("track_json", u.TrackJSON).Error; err != nil {
				return err
			}
		}
		if len(add) > 0 {
			var maxPos struct{ N *int }
			if err := tx.Model(&PlaylistItemModel{}).Select("MAX(position) AS n").Where("playlist_id = ?", playlistID).Scan(&maxPos).Error; err != nil {
				return err
			}
			next := 0
			if maxPos.N != nil {
				next = *maxPos.N + 1
			}
			for i := range add {
				add[i].ID = 0
				add[i].PlaylistID = playlistID
				add[i].Position = next + i
			}
			if err := tx.CreateInBatches(add, 200).Error; err != nil {
				return err
			}
		}
		if err := renumberPlaylist(tx, playlistID); err != nil {
			return err
		}
		return tx.Model(&PlaylistModel{}).Where("id = ?", playlistID).
			Updates(map[string]any{"synced_at": syncedAt, "updated_at": time.Now()}).Error
	})
}

func renumberPlaylist(tx *gorm.DB, playlistID uint) error {
	var items []PlaylistItemModel
	if err := tx.Select("id", "position").Where("playlist_id = ?", playlistID).Order("position, id").Find(&items).Error; err != nil {
		return err
	}
	for i, it := range items {
		if it.Position == i {
			continue
		}
		if err := tx.Model(&PlaylistItemModel{}).Where("id = ?", it.ID).Update("position", i).Error; err != nil {
			return err
		}
	}
	return nil
}

func touchPlaylist(tx *gorm.DB, playlistID uint) error {
	return tx.Model(&PlaylistModel{}).Where("id = ?", playlistID).Update("updated_at", time.Now()).Error
}

// PlaylistIDsContaining returns the playlists that hold the source track.
func (r *Repository) PlaylistIDsContaining(ctx context.Context, platformName, trackID string) ([]uint, error) {
	var ids []uint
	err := r.dataDB.WithContext(ctx).Model(&PlaylistItemModel{}).
		Where("platform = ? AND track_id = ?", platformName, trackID).
		Distinct().Pluck("playlist_id", &ids).Error
	return ids, err
}

// LibraryTrackQuery filters and orders ListLibraryTracksFiltered.
type LibraryTrackQuery struct {
	Q      string // whitespace-separated terms; each must match title, artist, album or album artist
	Artist string // exact artist or album artist
	Album  string // exact album
	Sort   string // "added" (newest first, default), "title", "artist"
	Offset int
	Limit  int
}

// ListLibraryTracksFiltered pages through the library with filters and also
// returns the number of matching rows.
func (r *Repository) ListLibraryTracksFiltered(ctx context.Context, q LibraryTrackQuery) ([]LibraryTrackModel, int64, error) {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	base := r.dataDB.WithContext(ctx).Model(&LibraryTrackModel{})
	for _, term := range strings.Fields(q.Q) {
		like := "%" + escapeLike(term) + "%"
		base = base.Where("(title LIKE ? ESCAPE '\\' OR artist LIKE ? ESCAPE '\\' OR album LIKE ? ESCAPE '\\' OR album_artist LIKE ? ESCAPE '\\')", like, like, like, like)
	}
	if s := strings.TrimSpace(q.Artist); s != "" {
		base = base.Where("(artist = ? OR album_artist = ?)", s, s)
	}
	if s := strings.TrimSpace(q.Album); s != "" {
		base = base.Where("album = ?", s)
	}
	var total int64
	if err := base.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	order := "id DESC"
	switch q.Sort {
	case "", "added":
	case "title":
		order = "title COLLATE NOCASE, id"
	case "artist":
		order = "album_artist COLLATE NOCASE, album COLLATE NOCASE, disc_number, track_number, title, id"
	default:
		return nil, 0, fmt.Errorf("unknown sort %q", q.Sort)
	}
	var rows []LibraryTrackModel
	err := base.Session(&gorm.Session{}).Order(order).Offset(q.Offset).Limit(q.Limit).Find(&rows).Error
	return rows, total, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ListDownloadJobsPage returns jobs newest first, optionally filtered by state
// and by outcome, starting below beforeID (0 = from the newest).
func (r *Repository) ListDownloadJobsPage(ctx context.Context, states []string, outcomes []string, beforeID uint, limit int) ([]DownloadJobModel, error) {
	if limit <= 0 {
		limit = 50
	}
	q := r.dataDB.WithContext(ctx).Order("id DESC").Limit(limit)
	if len(states) > 0 {
		q = q.Where("state IN ?", states)
	}
	if len(outcomes) > 0 {
		q = q.Where("outcome IN ?", outcomes)
	}
	if beforeID > 0 {
		q = q.Where("id < ?", beforeID)
	}
	var jobs []DownloadJobModel
	return jobs, q.Find(&jobs).Error
}

// DeleteDownloadJob removes a job row (used to clear finished jobs from the
// list). It does not touch library files.
func (r *Repository) DeleteDownloadJob(ctx context.Context, id uint) error {
	return r.dataDB.WithContext(ctx).Delete(&DownloadJobModel{}, id).Error
}
