package db

import (
	"context"
	"fmt"
	"strings"
)

// libraryArtistExpr groups tracks by album artist, falling back to the track
// artist for rows without one (matches the folder the library files them in).
const libraryArtistExpr = "COALESCE(NULLIF(album_artist, ''), artist)"

// LibraryArtist is one artist in the library with counts.
type LibraryArtist struct {
	Name         string
	TrackCount   int
	AlbumCount   int
	CoverTrackID *uint // a track of this artist with a cover, or nil
}

// LibraryAlbum is one album in the library with counts.
type LibraryAlbum struct {
	Album        string
	AlbumArtist  string
	Year         int
	TrackCount   int
	DurationSec  int
	CoverTrackID *uint
}

// LibraryAggregateQuery filters and pages the artist / album listings.
type LibraryAggregateQuery struct {
	Q      string // whitespace-separated terms, each a substring of the name (artist) or album/album artist (album)
	Artist string // albums only: exact album artist
	Sort   string // "name" (default) or "added" (newest first)
	Offset int
	Limit  int
}

func likeTerms(fields []string, q string) (string, []any) {
	var clauses []string
	var args []any
	for _, term := range strings.Fields(q) {
		like := "%" + escapeLike(term) + "%"
		var ors []string
		for _, f := range fields {
			ors = append(ors, f+" LIKE ? ESCAPE '\\'")
			args = append(args, like)
		}
		clauses = append(clauses, "("+strings.Join(ors, " OR ")+")")
	}
	return strings.Join(clauses, " AND "), args
}

func normalizePage(q *LibraryAggregateQuery) error {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	switch q.Sort {
	case "", "name", "added":
		return nil
	}
	return fmt.Errorf("unknown sort %q", q.Sort)
}

// ListLibraryArtists returns artists with track/album counts and the total
// number of matching artists.
func (r *Repository) ListLibraryArtists(ctx context.Context, q LibraryAggregateQuery) ([]LibraryArtist, int64, error) {
	if err := normalizePage(&q); err != nil {
		return nil, 0, err
	}
	where, args := likeTerms([]string{libraryArtistExpr}, q.Q)
	if where != "" {
		where = " WHERE " + where
	}
	inner := "SELECT " + libraryArtistExpr + " AS name, COUNT(*) AS track_count, COUNT(DISTINCT album) AS album_count," +
		" MIN(CASE WHEN cover_rel_path <> '' THEN id END) AS cover_track_id, MAX(created_at) AS added_at" +
		" FROM library_tracks" + where + " GROUP BY " + libraryArtistExpr
	var total int64
	if err := r.dataDB.WithContext(ctx).Raw("SELECT COUNT(*) FROM ("+inner+")", args...).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	order := " ORDER BY name COLLATE NOCASE"
	if q.Sort == "added" {
		order = " ORDER BY added_at DESC, name COLLATE NOCASE"
	}
	var rows []LibraryArtist
	err := r.dataDB.WithContext(ctx).
		Raw("SELECT name, track_count, album_count, cover_track_id FROM ("+inner+")"+order+" LIMIT ? OFFSET ?", append(args, q.Limit, q.Offset)...).
		Scan(&rows).Error
	return rows, total, err
}

// ListLibraryAlbums returns albums (grouped by album and album artist) with
// counts and the total number of matching albums.
func (r *Repository) ListLibraryAlbums(ctx context.Context, q LibraryAggregateQuery) ([]LibraryAlbum, int64, error) {
	if err := normalizePage(&q); err != nil {
		return nil, 0, err
	}
	where, args := likeTerms([]string{"album", libraryArtistExpr}, q.Q)
	if a := strings.TrimSpace(q.Artist); a != "" {
		if where != "" {
			where += " AND "
		}
		where += libraryArtistExpr + " = ?"
		args = append(args, a)
	}
	if where != "" {
		where = " WHERE " + where
	}
	inner := "SELECT album, " + libraryArtistExpr + " AS album_artist, MAX(year) AS year, COUNT(*) AS track_count," +
		" SUM(duration_sec) AS duration_sec, MIN(CASE WHEN cover_rel_path <> '' THEN id END) AS cover_track_id," +
		" MAX(created_at) AS added_at FROM library_tracks" + where + " GROUP BY album, " + libraryArtistExpr
	var total int64
	if err := r.dataDB.WithContext(ctx).Raw("SELECT COUNT(*) FROM ("+inner+")", args...).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	order := " ORDER BY album_artist COLLATE NOCASE, album COLLATE NOCASE"
	if q.Sort == "added" {
		order = " ORDER BY added_at DESC, album COLLATE NOCASE"
	}
	var rows []LibraryAlbum
	err := r.dataDB.WithContext(ctx).
		Raw("SELECT album, album_artist, year, track_count, duration_sec, cover_track_id FROM ("+inner+")"+order+" LIMIT ? OFFSET ?", append(args, q.Limit, q.Offset)...).
		Scan(&rows).Error
	return rows, total, err
}
