package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// GetLibraryTrack returns the library row for a source track, or nil when the
// track is not in the library.
func (r *Repository) GetLibraryTrack(ctx context.Context, platformName, trackID string) (*LibraryTrackModel, error) {
	var row LibraryTrackModel
	err := r.dataDB.WithContext(ctx).Where("platform = ? AND track_id = ?", platformName, trackID).First(&row).Error
	return libraryRowOrNil(&row, err)
}

// GetLibraryTrackByID returns a library row by primary key, or nil.
func (r *Repository) GetLibraryTrackByID(ctx context.Context, id uint) (*LibraryTrackModel, error) {
	var row LibraryTrackModel
	err := r.dataDB.WithContext(ctx).First(&row, id).Error
	return libraryRowOrNil(&row, err)
}

// GetLibraryTrackByPath returns the row owning relPath, or nil.
func (r *Repository) GetLibraryTrackByPath(ctx context.Context, relPath string) (*LibraryTrackModel, error) {
	var row LibraryTrackModel
	err := r.dataDB.WithContext(ctx).Where("rel_path = ?", relPath).First(&row).Error
	return libraryRowOrNil(&row, err)
}

// SaveLibraryTrack inserts the row when ID is zero, otherwise updates it.
func (r *Repository) SaveLibraryTrack(ctx context.Context, row *LibraryTrackModel) error {
	if row == nil {
		return errors.New("nil library track")
	}
	return r.dataDB.WithContext(ctx).Save(row).Error
}

// DeleteLibraryTrack hard-deletes a library row. It does not touch files.
func (r *Repository) DeleteLibraryTrack(ctx context.Context, id uint) error {
	return r.dataDB.WithContext(ctx).Delete(&LibraryTrackModel{}, id).Error
}

// ListLibraryTracks pages through the library ordered by album artist, album,
// disc and track number. It also returns the total row count.
func (r *Repository) ListLibraryTracks(ctx context.Context, offset, limit int) ([]LibraryTrackModel, int64, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	q := r.dataDB.WithContext(ctx).Model(&LibraryTrackModel{})
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []LibraryTrackModel
	err := r.dataDB.WithContext(ctx).
		Order("album_artist, album, disc_number, track_number, title, id").
		Offset(offset).Limit(limit).Find(&rows).Error
	return rows, total, err
}

// CreateDownloadJob inserts a new job row and fills its ID.
func (r *Repository) CreateDownloadJob(ctx context.Context, job *DownloadJobModel) error {
	if job == nil {
		return errors.New("nil download job")
	}
	if strings.TrimSpace(job.State) == "" {
		job.State = DownloadJobQueued
	}
	return r.dataDB.WithContext(ctx).Create(job).Error
}

// UpdateDownloadJob persists every field of an existing job.
func (r *Repository) UpdateDownloadJob(ctx context.Context, job *DownloadJobModel) error {
	if job == nil || job.ID == 0 {
		return errors.New("download job without id")
	}
	return r.dataDB.WithContext(ctx).Save(job).Error
}

// GetDownloadJob returns a job by ID, or nil.
func (r *Repository) GetDownloadJob(ctx context.Context, id uint) (*DownloadJobModel, error) {
	var job DownloadJobModel
	err := r.dataDB.WithContext(ctx).First(&job, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// ListDownloadJobs returns the newest jobs first, optionally filtered by state.
func (r *Repository) ListDownloadJobs(ctx context.Context, states []string, limit int) ([]DownloadJobModel, error) {
	if limit <= 0 {
		limit = 100
	}
	q := r.dataDB.WithContext(ctx).Order("id DESC").Limit(limit)
	if len(states) > 0 {
		q = q.Where("state IN ?", states)
	}
	var jobs []DownloadJobModel
	return jobs, q.Find(&jobs).Error
}

// ListQueuedDownloadJobs returns queued jobs oldest first, for resuming after
// a restart.
func (r *Repository) ListQueuedDownloadJobs(ctx context.Context) ([]DownloadJobModel, error) {
	var jobs []DownloadJobModel
	err := r.dataDB.WithContext(ctx).Where("state = ?", DownloadJobQueued).Order("id ASC").Find(&jobs).Error
	return jobs, err
}

// RequeueRunningDownloadJobs moves jobs left "running" by a previous process
// back to "queued" and returns how many were moved.
func (r *Repository) RequeueRunningDownloadJobs(ctx context.Context) (int64, error) {
	res := r.dataDB.WithContext(ctx).Model(&DownloadJobModel{}).
		Where("state = ?", DownloadJobRunning).
		Updates(map[string]any{"state": DownloadJobQueued, "bytes_written": 0, "updated_at": time.Now()})
	return res.RowsAffected, res.Error
}

func libraryRowOrNil(row *LibraryTrackModel, err error) (*LibraryTrackModel, error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("library track lookup: %w", err)
	}
	return row, nil
}
