package id3

import (
	"context"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type TagData struct {
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	Year        string
	TrackNumber int
	DiscNumber  int
	Genre       string
	Comment     string
	CoverURL    string
	Lyrics      string
	Extra       map[string]any

	// ISRC is the International Standard Recording Code. Written as TSRC
	// (ID3v2), ISRC (Vorbis comments) or ----:com.apple.iTunes:ISRC (MP4).
	ISRC string
	// TrackTotal is the number of tracks on the disc/release. Written as the
	// "n/total" part of TRCK/trkn, or TRACKTOTAL for Vorbis comments.
	TrackTotal int
	// DiscTotal is the number of discs in the release. Written as the
	// "n/total" part of TPOS/disk, or DISCTOTAL for Vorbis comments.
	DiscTotal int
}

type ID3TagProvider interface {
	GetTagData(ctx context.Context, track *platform.Track, info *platform.DownloadInfo) (*TagData, error)
}
