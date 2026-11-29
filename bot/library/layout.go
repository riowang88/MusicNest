package library

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/liuran001/MusicBot-Go/bot/pipeline"
)

// Names used when metadata is missing. They are Chinese to match the rest of
// a Chinese-language library. Existing files under the earlier English names
// ("Unknown Artist" / "Unknown Album" / "Untitled") keep working: rows store
// their own rel_path, nothing is moved.
const (
	VariousArtists = "Various Artists"
	UnknownArtist  = "未知歌手"
	UnknownAlbum   = "未知专辑"
	UnknownTitle   = "未知歌曲"
	CoverFileName  = "cover.jpg"
)

// variousArtistsAliases are album-artist values that mean "compilation".
// Compared after normalizeKey.
var variousArtistsAliases = map[string]struct{}{
	"variousartists": {},
	"various":        {},
	"va":             {},
	"群星":             {},
	"多位艺术家":          {},
	"多位藝術家":          {},
	"華語群星":           {},
	"华语群星":           {},
	"vartist":        {},
}

// IsVariousArtists reports whether an album-artist value denotes a compilation.
func IsVariousArtists(name string) bool {
	_, ok := variousArtistsAliases[normalizeKey(name)]
	return ok
}

// FolderArtist picks the artist folder for a track: the album artist when
// known (compilations collapse to "Various Artists"), otherwise the first track
// artist. Using only the first track artist keeps duets ("A, B") in the same
// folder as A's other songs.
func FolderArtist(md Metadata) string {
	if aa := strings.TrimSpace(md.AlbumArtist); aa != "" {
		if IsVariousArtists(aa) {
			return VariousArtists
		}
		return aa
	}
	for _, a := range md.Artists {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if IsVariousArtists(a) {
			return VariousArtists
		}
		return a
	}
	return UnknownArtist
}

// IsMultiDisc reports whether the D-NN file-name form should be used.
func IsMultiDisc(md Metadata) bool {
	return md.DiscTotal > 1 || md.DiscNumber > 1
}

// TrackFileBase returns the file name without extension: "NN Title",
// "D-NN Title" for multi-disc albums, or just "Title" when the track number is
// unknown.
func TrackFileBase(md Metadata) string {
	title := strings.TrimSpace(md.Title)
	if title == "" {
		title = UnknownTitle
	}
	if md.TrackNumber <= 0 {
		return title
	}
	width := 2
	if md.TrackTotal >= 100 || md.TrackNumber >= 100 {
		width = 3
	}
	num := fmt.Sprintf("%0*d", width, md.TrackNumber)
	if IsMultiDisc(md) {
		disc := md.DiscNumber
		if disc <= 0 {
			disc = 1
		}
		num = fmt.Sprintf("%d-%s", disc, num)
	}
	return num + " " + title
}

// AlbumRelDir returns "<Artist>/<Album>" relative to the library root.
func AlbumRelDir(md Metadata) string {
	album := strings.TrimSpace(md.Album)
	if album == "" {
		album = UnknownAlbum
	}
	return filepath.Join(SanitizeComponent(FolderArtist(md), UnknownArtist), SanitizeComponent(album, UnknownAlbum))
}

// TrackRelPath returns "<Artist>/<Album>/<NN Title>.<ext>" relative to the
// library root. ext may be given with or without the leading dot.
func TrackRelPath(md Metadata, ext string) string {
	return trackRelPathWithSuffix(md, ext, "")
}

func trackRelPathWithSuffix(md Metadata, ext, suffix string) string {
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "" {
		ext = "mp3"
	}
	base := TrackFileBase(md)
	if suffix != "" {
		base += " " + suffix
	}
	name := SanitizeComponent(base, UnknownTitle)
	// Sanitize the extension separately so a long title cannot truncate it away.
	return filepath.Join(AlbumRelDir(md), name+"."+SanitizeComponent(ext, "mp3"))
}

// SanitizeComponent makes one path component safe: pipeline.SanitizeFileName
// strips separators and characters invalid on Windows/SMB, whitespace runs are
// collapsed to one space, then leading dots
// (hidden files, "." and "..") and trailing dots/spaces (invalid on Windows)
// are removed. An empty result becomes fallback.
func SanitizeComponent(name, fallback string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	cleaned := pipeline.SanitizeFileName(name)
	if strings.TrimSpace(name) == "" {
		cleaned = ""
	}
	// Replaced characters become spaces; collapse the runs they leave.
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	cleaned = strings.TrimLeft(cleaned, ". ")
	cleaned = strings.TrimRight(cleaned, ". ")
	if cleaned == "" {
		return fallback
	}
	return cleaned
}

// LyricsRelPath returns the sidecar .lrc path for an audio path.
func LyricsRelPath(audioRel string) string {
	return strings.TrimSuffix(audioRel, filepath.Ext(audioRel)) + ".lrc"
}
