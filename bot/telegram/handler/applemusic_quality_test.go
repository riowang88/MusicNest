package handler

import (
	"testing"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
)

func TestIsReusableCachedSongInvalidatesLegacyAppleEnhancedCache(t *testing.T) {
	legacy := &botpkg.SongInfo{AudioValidated: true, Platform: "applemusic", Quality: "hires", QualityVerified: true}
	if isReusableCachedSong(legacy, "applemusic", "hires") {
		t.Fatal("legacy Apple Music enhanced cache should be bypassed")
	}

	current := &botpkg.SongInfo{
		AudioValidated:  true,
		Platform:        "applemusic",
		Quality:         "hires",
		QualityVerified: true,
		QualityRevision: botpkg.AppleMusicQualityRevision,
	}
	if !isReusableCachedSong(current, "applemusic", "hires") {
		t.Fatal("current verified Apple Music cache should be reusable")
	}

	if !isReusableCachedSong(legacy, "netease", "hires") {
		t.Fatal("Apple Music classifier revision must not invalidate other platforms")
	}
	if !isReusableCachedSong(legacy, "applemusic", "high") {
		t.Fatal("Apple Music AAC cache should not require enhanced classifier revision")
	}
}
