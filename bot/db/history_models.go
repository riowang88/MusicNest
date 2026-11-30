package db

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// Play event kinds recorded by the Web player.
const (
	PlayEventPlay     = "play"
	PlayEventComplete = "complete"
	PlayEventSkip     = "skip"
	PlayEventLike     = "like"
	PlayEventDislike  = "dislike"
)

// PlayEventModel is one listening signal from the Web player. MusicNest has
// no user accounts, so the history is shared by everyone using the instance.
// Title/Artist/Album are snapshots so the history is readable (and usable
// as AI radio taste) without a platform round trip.
type PlayEventModel struct {
	ID          uint      `gorm:"primaryKey"`
	CreatedAt   time.Time `gorm:"index"`
	Platform    string    `gorm:"not null;index:idx_play_events_track,priority:1"`
	TrackID     string    `gorm:"not null;index:idx_play_events_track,priority:2"`
	Title       string
	Artist      string
	Album       string
	Event       string `gorm:"not null;index"`
	PositionSec int
	DurationSec int
	// Source is "radio" when the track was queued by AI radio, else empty.
	Source string
}

func (PlayEventModel) TableName() string { return "play_events" }

func migrateHistoryTables(dataDB *gorm.DB) error {
	return dataDB.AutoMigrate(&PlayEventModel{})
}

// AppendPlayEvent stores one play event.
func (r *Repository) AppendPlayEvent(ctx context.Context, e *PlayEventModel) error {
	return r.dataDB.WithContext(ctx).Create(e).Error
}

// ListPlayEvents returns events newest first; beforeID > 0 pages backwards.
func (r *Repository) ListPlayEvents(ctx context.Context, limit int, beforeID uint) ([]PlayEventModel, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := r.dataDB.WithContext(ctx).Order("id DESC").Limit(limit)
	if beforeID > 0 {
		q = q.Where("id < ?", beforeID)
	}
	var out []PlayEventModel
	return out, q.Find(&out).Error
}

// ListPlayEventsSince returns up to limit events created at or after since,
// newest first.
func (r *Repository) ListPlayEventsSince(ctx context.Context, since time.Time, limit int) ([]PlayEventModel, error) {
	if limit <= 0 {
		limit = 5000
	}
	var out []PlayEventModel
	err := r.dataDB.WithContext(ctx).Where("created_at >= ?", since).Order("id DESC").Limit(limit).Find(&out).Error
	return out, err
}

// CountPlayEvents returns the number of stored events.
func (r *Repository) CountPlayEvents(ctx context.Context) (int64, error) {
	var n int64
	return n, r.dataDB.WithContext(ctx).Model(&PlayEventModel{}).Count(&n).Error
}
