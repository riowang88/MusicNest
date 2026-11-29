package db

import (
	"time"

	"gorm.io/gorm"
)

// LibraryTrackModel is one audio file in the on-disk music library (LibraryDir).
// A row is keyed by its source (Platform, TrackID); RelPath is the file
// location relative to LibraryDir and is unique as well, so two rows never
// claim the same file. Rows are hard-deleted (no soft delete) so the unique
// indexes stay usable after a track is removed.
type LibraryTrackModel struct {
	ID        uint `gorm:"primaryKey"`
	CreatedAt time.Time
	UpdatedAt time.Time

	Platform string `gorm:"not null;index:idx_library_platform_track,unique"`
	TrackID  string `gorm:"not null;index:idx_library_platform_track,unique"`
	// Quality is the quality actually stored on disk (platform.Quality.String()),
	// which can be lower than what was requested.
	Quality string `gorm:"not null;default:''"`

	Title       string
	Artist      string // track artists joined with ", "
	Album       string `gorm:"index"`
	AlbumArtist string `gorm:"index"`
	Year        int
	TrackNumber int
	TrackTotal  int
	DiscNumber  int
	DiscTotal   int
	ISRC        string `gorm:"index"`

	DurationSec int
	Format      string // file extension without dot: mp3, flac, m4a, ...
	BitRate     int    // bits per second
	SizeBytes   int64

	RelPath       string `gorm:"not null;uniqueIndex"`
	LyricsRelPath string // empty when no sidecar .lrc was written
	CoverRelPath  string // album cover.jpg, may be shared by several tracks

	// CompletedFrom records which fields were filled from another platform,
	// e.g. "album=kuwo:1234,year=kuwo:1234". Empty when nothing was completed.
	CompletedFrom string
}

func (LibraryTrackModel) TableName() string { return "library_tracks" }

// Download job states. A job moves queued -> running -> completed|failed, and
// can be canceled while queued or running.
const (
	DownloadJobQueued    = "queued"
	DownloadJobRunning   = "running"
	DownloadJobCompleted = "completed"
	DownloadJobFailed    = "failed"
	DownloadJobCanceled  = "canceled"
)

// DownloadJobModel is one request to put a track into the library.
type DownloadJobModel struct {
	ID        uint      `gorm:"primaryKey"`
	CreatedAt time.Time `gorm:"index"`
	UpdatedAt time.Time

	Platform string `gorm:"not null"`
	TrackID  string `gorm:"not null"`
	Quality  string `gorm:"not null;default:''"` // requested quality

	State string `gorm:"not null;default:'queued';index"`
	// Outcome is set on completion: "downloaded", "upgraded" or "existing".
	Outcome string
	Error   string

	BytesWritten int64
	BytesTotal   int64

	LibraryTrackID uint `gorm:"index"`
	Title          string
	Artist         string

	StartedAt  *time.Time
	FinishedAt *time.Time
}

func (DownloadJobModel) TableName() string { return "download_jobs" }

// migrateLibraryTables creates or updates the library tables in the data DB.
func migrateLibraryTables(dataDB *gorm.DB) error {
	return dataDB.AutoMigrate(&LibraryTrackModel{}, &DownloadJobModel{})
}
