package library

import (
	"context"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// CompletionTolerance is the maximum duration difference for a cross-platform
// candidate to be accepted.
const CompletionTolerance = 3 * time.Second

const (
	completionTotalTimeout    = 20 * time.Second
	completionPlatformTimeout = 6 * time.Second
	completionSearchLimit     = 5
)

// AcceptCandidate is the completion rule: a candidate from another platform
// is the same recording only if both durations are known and within ±3s and
// the normalized titles are equal.
func AcceptCandidate(src Metadata, cand *platform.Track) bool {
	if cand == nil || src.Duration <= 0 || cand.Duration <= 0 {
		return false
	}
	diff := src.Duration - cand.Duration
	if diff < 0 {
		diff = -diff
	}
	if diff > CompletionTolerance {
		return false
	}
	a, b := NormalizeTitle(src.Title), NormalizeTitle(cand.Title)
	return a != "" && a == b
}

// FillEmpty copies fields that are empty in md from an accepted candidate and
// returns the names of the filled fields. Album-position fields (track/disc
// number and totals) are only taken when the candidate's album title equals
// md's album after the album itself was filled, so a track number from a
// different edition or a compilation is never mixed in.
func FillEmpty(md *Metadata, cand *platform.Track) []string {
	if md == nil || cand == nil {
		return nil
	}
	cmd := MetadataFromTrack(cand)
	source := cand.Platform + ":" + cand.ID
	var filled []string
	set := func(field string) {
		filled = append(filled, field)
		if md.Completed == nil {
			md.Completed = make(map[string]string)
		}
		md.Completed[field] = source
	}
	if strings.TrimSpace(md.Album) == "" && cmd.Album != "" {
		md.Album = cmd.Album
		set("album")
		if strings.TrimSpace(md.AlbumArtist) == "" && cmd.AlbumArtist != "" {
			md.AlbumArtist = cmd.AlbumArtist
			set("album_artist")
		}
	}
	if md.Year <= 0 && cmd.Year > 0 {
		md.Year = cmd.Year
		set("year")
	}
	sameAlbum := cmd.Album != "" && NormalizeTitle(cmd.Album) == NormalizeTitle(md.Album)
	if sameAlbum {
		if md.TrackNumber <= 0 && cmd.TrackNumber > 0 {
			md.TrackNumber = cmd.TrackNumber
			set("track")
			if md.DiscNumber <= 0 && cmd.DiscNumber > 0 {
				md.DiscNumber = cmd.DiscNumber
				set("disc")
			}
		}
		if md.TrackTotal <= 0 && cmd.TrackTotal > 0 {
			md.TrackTotal = cmd.TrackTotal
			set("track_total")
		}
	}
	if md.ISRC == "" && cmd.ISRC != "" {
		md.ISRC = cmd.ISRC
		set("isrc")
	}
	if md.CoverURL == "" && cmd.CoverURL != "" {
		md.CoverURL = cmd.CoverURL
		set("cover")
	}
	return filled
}

// completer looks up other platforms to fill missing album/year/track number.
type completer struct {
	platforms func() []string
	get       func(name string) platform.Platform
	track     func(ctx context.Context, platformName, trackID string) (*platform.Track, error)
	logf      func(msg string, args ...any)
}

// complete searches every other searchable platform until album, year and
// track number are all known or the platforms are exhausted. Errors are
// logged and ignored: completion is best effort.
func (c *completer) complete(ctx context.Context, sourcePlatform string, md *Metadata) {
	if c == nil || md == nil || !md.NeedsCompletion() || md.Title == "" || md.Duration <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, completionTotalTimeout)
	defer cancel()
	query := md.Title
	if len(md.Artists) > 0 {
		query += " " + md.Artists[0]
	}
	for _, name := range c.platforms() {
		if !md.NeedsCompletion() || ctx.Err() != nil {
			return
		}
		if strings.EqualFold(name, sourcePlatform) {
			continue
		}
		plat := c.get(name)
		if plat == nil || !plat.SupportsSearch() {
			continue
		}
		c.tryPlatform(ctx, plat, query, md)
	}
}

func (c *completer) tryPlatform(ctx context.Context, plat platform.Platform, query string, md *Metadata) {
	pctx, cancel := context.WithTimeout(ctx, completionPlatformTimeout)
	defer cancel()
	results, err := plat.Search(pctx, query, completionSearchLimit)
	if err != nil {
		c.log("library completion search failed", "platform", plat.Name(), "error", err)
		return
	}
	for i := range results {
		cand := &results[i]
		if cand.Platform == "" {
			cand.Platform = plat.Name()
		}
		if !AcceptCandidate(*md, cand) {
			continue
		}
		// Search results are often abbreviated; the full track usually carries
		// the album position and release year.
		if c.track != nil && cand.ID != "" && (cand.Album == nil || cand.TrackNumber <= 0 || cand.Year <= 0) {
			if full, ferr := c.track(pctx, cand.Platform, cand.ID); ferr == nil && full != nil {
				if full.Platform == "" {
					full.Platform = cand.Platform
				}
				if AcceptCandidate(*md, full) {
					cand = full
				}
			}
		}
		if filled := FillEmpty(md, cand); len(filled) > 0 {
			c.log("library completion filled fields", "platform", cand.Platform, "trackID", cand.ID, "fields", strings.Join(filled, ","))
		}
		// One accepted candidate per platform is enough; it is the best match
		// the platform's ranking offers.
		return
	}
}

func (c *completer) log(msg string, args ...any) {
	if c != nil && c.logf != nil {
		c.logf(msg, args...)
	}
}
