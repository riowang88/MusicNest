package pipeline

import (
	"context"
	"errors"
	"fmt"

	"github.com/liuran001/MusicBot-Go/bot/i18n"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"golang.org/x/sync/singleflight"
)

// Fetcher deduplicates concurrent catalog and download-info lookups. The zero
// value is ready to use; share one instance between every front end (Telegram,
// Web, library scans) so identical in-flight requests collapse into one.
type Fetcher struct {
	trackGroup        singleflight.Group
	downloadInfoGroup singleflight.Group
}

// Track fetches track metadata, collapsing identical concurrent requests.
func (f *Fetcher) Track(ctx context.Context, manager platform.Manager, platformName, trackID string) (*platform.Track, error) {
	if f == nil || manager == nil {
		return nil, errors.New("platform manager not configured")
	}
	key := fmt.Sprintf("track:%s:%s", platformName, trackID)
	key = MetadataRequestKey(ctx, platformName, key)

	value, err, _ := f.trackGroup.Do(key, func() (interface{}, error) {
		plat := manager.Get(platformName)
		if plat == nil {
			return nil, fmt.Errorf("platform not found: %s", platformName)
		}
		track, fetchErr := plat.GetTrack(ctx, trackID)
		if track == nil && fetchErr == nil {
			return nil, errors.New("invalid track result")
		}
		return track, fetchErr
	})
	if err != nil {
		return nil, err
	}
	track, ok := value.(*platform.Track)
	if !ok || track == nil {
		return nil, errors.New("invalid track result")
	}
	return track, nil
}

// DownloadInfo fetches a download descriptor, collapsing identical concurrent
// requests. Each caller receives its own copy.
func (f *Fetcher) DownloadInfo(ctx context.Context, manager platform.Manager, platformName, trackID string, quality platform.Quality) (*platform.DownloadInfo, error) {
	if f == nil || manager == nil {
		return nil, errors.New("platform manager not configured")
	}
	key := fmt.Sprintf("download_info:%s:%s:%s", platformName, trackID, quality.String())

	value, err, _ := f.downloadInfoGroup.Do(key, func() (interface{}, error) {
		plat := manager.Get(platformName)
		if plat == nil {
			return nil, fmt.Errorf("platform not found: %s", platformName)
		}
		info, fetchErr := plat.GetDownloadInfo(ctx, trackID, quality)
		if fetchErr != nil {
			return nil, fetchErr
		}
		if info == nil {
			return nil, errors.New("invalid download info result")
		}
		return CloneDownloadInfo(info), nil
	})
	if err != nil {
		return nil, err
	}
	info, ok := value.(*platform.DownloadInfo)
	if !ok || info == nil {
		return nil, errors.New("invalid download info result")
	}
	return CloneDownloadInfo(info), nil
}

// CloneDownloadInfo returns a copy whose Headers map is not shared.
func CloneDownloadInfo(info *platform.DownloadInfo) *platform.DownloadInfo {
	if info == nil {
		return nil
	}
	copy := *info
	if len(info.Headers) > 0 {
		copy.Headers = make(map[string]string, len(info.Headers))
		for k, v := range info.Headers {
			copy.Headers[k] = v
		}
	}
	return &copy
}

// MetadataRequestKey keeps names and embedded tags isolated between bot languages.
func MetadataRequestKey(ctx context.Context, platformName, key string) string {
	if IsAppleMusicPlatform(platformName) {
		return key + ":lang:" + i18n.From(ctx).Lang()
	}
	return key
}
