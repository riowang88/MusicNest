package library

import (
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// Metadata is the library's view of a track: what decides the file path and
// what gets written into the tags.
type Metadata struct {
	Title       string
	Artists     []string
	Album       string
	AlbumArtist string
	Year        int
	TrackNumber int
	TrackTotal  int
	DiscNumber  int
	DiscTotal   int
	ISRC        string
	Duration    time.Duration
	CoverURL    string

	// Completed maps a field name (album, year, track, ...) to the
	// "platform:trackID" it was copied from.
	Completed map[string]string
}

// MetadataFromTrack copies the catalog fields of a platform track.
func MetadataFromTrack(t *platform.Track) Metadata {
	if t == nil {
		return Metadata{}
	}
	md := Metadata{
		Title:       strings.TrimSpace(t.Title),
		Year:        t.Year,
		TrackNumber: t.TrackNumber,
		DiscNumber:  t.DiscNumber,
		ISRC:        strings.TrimSpace(t.ISRC),
		Duration:    t.Duration,
		CoverURL:    t.CoverURL,
	}
	md.Artists = artistNames(t.Artists)
	if t.Album != nil {
		md.Album = strings.TrimSpace(t.Album.Title)
		md.AlbumArtist = strings.Join(artistNames(t.Album.Artists), ", ")
		if md.Year <= 0 {
			md.Year = albumYear(t.Album)
		}
		if t.Album.TrackCount > 0 {
			md.TrackTotal = t.Album.TrackCount
		}
		if md.CoverURL == "" {
			md.CoverURL = t.Album.CoverURL
		}
	}
	return md
}

func albumYear(a *platform.Album) int {
	if a == nil {
		return 0
	}
	if a.Year > 0 {
		return a.Year
	}
	if a.ReleaseDate != nil && !a.ReleaseDate.IsZero() {
		return a.ReleaseDate.Year()
	}
	return 0
}

func artistNames(artists []platform.Artist) []string {
	out := make([]string, 0, len(artists))
	for _, a := range artists {
		if name := strings.TrimSpace(a.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// ArtistString joins the track artists the way tags are written.
func (md Metadata) ArtistString() string { return strings.Join(md.Artists, ", ") }

// NeedsCompletion reports whether album, year or track number is missing.
func (md Metadata) NeedsCompletion() bool {
	return strings.TrimSpace(md.Album) == "" || md.Year <= 0 || md.TrackNumber <= 0
}

// CompletedString renders Completed as "field=source,..." sorted by field.
func (md Metadata) CompletedString() string {
	if len(md.Completed) == 0 {
		return ""
	}
	keys := make([]string, 0, len(md.Completed))
	for k := range md.Completed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+md.Completed[k])
	}
	return strings.Join(parts, ",")
}

// ApplyToTags fills tag fields that are empty in data from md. Tag providers
// usually know title/artist/album better than md (they may be localized), so
// non-empty tag values are kept; md only adds what is missing, which covers
// the cross-platform completion results and ISRC/TrackTotal/DiscTotal.
func (md Metadata) ApplyToTags(data *id3.TagData) {
	if data == nil {
		return
	}
	if strings.TrimSpace(data.Title) == "" {
		data.Title = md.Title
	}
	if strings.TrimSpace(data.Artist) == "" {
		data.Artist = md.ArtistString()
	}
	if strings.TrimSpace(data.Album) == "" {
		data.Album = md.Album
	}
	if strings.TrimSpace(data.AlbumArtist) == "" {
		data.AlbumArtist = md.AlbumArtist
	}
	if strings.TrimSpace(data.Year) == "" && md.Year > 0 {
		data.Year = strconv.Itoa(md.Year)
	}
	if data.TrackNumber <= 0 {
		data.TrackNumber = md.TrackNumber
	}
	if data.DiscNumber <= 0 {
		data.DiscNumber = md.DiscNumber
	}
	if data.TrackTotal <= 0 {
		data.TrackTotal = md.TrackTotal
	}
	if data.DiscTotal <= 0 {
		data.DiscTotal = md.DiscTotal
	}
	if strings.TrimSpace(data.ISRC) == "" {
		data.ISRC = md.ISRC
	}
}

// NormalizeTitle folds a title for equality checks: full-width ASCII is mapped
// to half-width, letters are lower-cased, and everything that is not a letter
// or digit (spaces, punctuation, brackets) is dropped. Bracket *contents* are
// kept, so "Song (Live)" and "Song" stay different.
func NormalizeTitle(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == 0x3000:
			continue
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// normalizeKey is NormalizeTitle for short labels such as artist aliases.
func normalizeKey(s string) string { return NormalizeTitle(s) }
