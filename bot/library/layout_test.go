package library

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestTrackRelPath(t *testing.T) {
	cases := []struct {
		name string
		md   Metadata
		ext  string
		want string
	}{
		{
			name: "single disc",
			md:   Metadata{Title: "Hello", Artists: []string{"Adele"}, AlbumArtist: "Adele", Album: "25", TrackNumber: 1, DiscNumber: 1, DiscTotal: 1},
			ext:  "flac",
			want: "Adele/25/01 Hello.flac",
		},
		{
			name: "multi disc by total",
			md:   Metadata{Title: "Track", AlbumArtist: "Band", Album: "Live", TrackNumber: 7, DiscNumber: 1, DiscTotal: 2},
			ext:  ".MP3",
			want: "Band/Live/1-07 Track.mp3",
		},
		{
			name: "multi disc by number",
			md:   Metadata{Title: "Track", AlbumArtist: "Band", Album: "Live", TrackNumber: 12, DiscNumber: 2},
			ext:  "m4a",
			want: "Band/Live/2-12 Track.m4a",
		},
		{
			name: "three digit track",
			md:   Metadata{Title: "X", AlbumArtist: "A", Album: "Box", TrackNumber: 5, TrackTotal: 120},
			ext:  "mp3",
			want: "A/Box/005 X.mp3",
		},
		{
			name: "no track number",
			md:   Metadata{Title: "Loose", Artists: []string{"Solo"}, Album: "Singles"},
			ext:  "mp3",
			want: "Solo/Singles/Loose.mp3",
		},
		{
			name: "first track artist when no album artist",
			md:   Metadata{Title: "Duet", Artists: []string{"A", "B"}, Album: "Alb", TrackNumber: 2},
			ext:  "mp3",
			want: "A/Alb/02 Duet.mp3",
		},
		{
			name: "various artists alias",
			md:   Metadata{Title: "Hit", Artists: []string{"Someone"}, AlbumArtist: "群星", Album: "Hits 2020", TrackNumber: 4},
			ext:  "mp3",
			want: "Various Artists/Hits 2020/04 Hit.mp3",
		},
		{
			name: "various artists english",
			md:   Metadata{Title: "Hit", AlbumArtist: "Various Artists", Album: "Now", TrackNumber: 1},
			ext:  "mp3",
			want: "Various Artists/Now/01 Hit.mp3",
		},
		{
			name: "missing everything",
			md:   Metadata{},
			ext:  "",
			want: "Unknown Artist/Unknown Album/Untitled.mp3",
		},
		{
			name: "sanitize separators and reserved chars",
			md:   Metadata{Title: `What/is: "it"?`, AlbumArtist: `AC/DC`, Album: `Back <in> Black|*`, TrackNumber: 1},
			ext:  "flac",
			want: "AC DC/Back in Black/01 What is it.flac",
		},
		{
			name: "dot components cannot traverse",
			md:   Metadata{Title: "..", AlbumArtist: "..", Album: ".hidden.", TrackNumber: 0},
			ext:  "mp3",
			want: "Unknown Artist/hidden/Untitled.mp3",
		},
		{
			name: "control characters dropped",
			md:   Metadata{Title: "a\x00b\nc", AlbumArtist: "x\ty", Album: "z", TrackNumber: 9},
			ext:  "ogg",
			want: "xy/z/09 abc.ogg",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filepath.ToSlash(TrackRelPath(tc.md, tc.ext))
			if got != tc.want {
				t.Fatalf("TrackRelPath = %q, want %q", got, tc.want)
			}
			for _, part := range strings.Split(got, "/") {
				if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
					t.Fatalf("unsafe component %q in %q", part, got)
				}
			}
		})
	}
}

func TestTrackRelPathLongTitleKeepsExtension(t *testing.T) {
	md := Metadata{Title: strings.Repeat("长", 200), AlbumArtist: "A", Album: "B", TrackNumber: 1}
	got := TrackRelPath(md, "flac")
	if !strings.HasSuffix(got, ".flac") {
		t.Fatalf("extension lost: %q", got)
	}
	if n := len(filepath.Base(got)); n > 200 {
		t.Fatalf("file name too long: %d bytes", n)
	}
}

func TestLyricsRelPath(t *testing.T) {
	if got := LyricsRelPath("A/B/01 X.flac"); got != "A/B/01 X.lrc" {
		t.Fatalf("got %q", got)
	}
}

func TestMetadataFromTrackAndApplyToTags(t *testing.T) {
	tr := &platform.Track{
		Title:   "T",
		Artists: []platform.Artist{{Name: "A1"}, {Name: "A2"}},
		ISRC:    "USRC17607839",
		Album: &platform.Album{
			Title: "Alb", Artists: []platform.Artist{{Name: "AA"}}, TrackCount: 11,
			ReleaseDate: func() *time.Time { tt := time.Date(2019, 5, 1, 0, 0, 0, 0, time.UTC); return &tt }(),
		},
		TrackNumber: 4,
		DiscNumber:  1,
	}
	md := MetadataFromTrack(tr)
	if md.Year != 2019 || md.TrackTotal != 11 || md.AlbumArtist != "AA" || md.ArtistString() != "A1, A2" {
		t.Fatalf("unexpected metadata: %+v", md)
	}
	md.DiscTotal = 2
	tags := &id3.TagData{Title: "Localized", Album: "Provider Album", TrackNumber: 4}
	md.ApplyToTags(tags)
	if tags.Title != "Localized" || tags.Album != "Provider Album" {
		t.Fatalf("non-empty provider fields overwritten: %+v", tags)
	}
	if tags.ISRC != "USRC17607839" || tags.TrackTotal != 11 || tags.DiscTotal != 2 || tags.Year != "2019" || tags.AlbumArtist != "AA" || tags.Artist != "A1, A2" {
		t.Fatalf("empty fields not filled: %+v", tags)
	}
}

func TestDecide(t *testing.T) {
	S, H, L, R, A := platform.QualityStandard, platform.QualityHigh, platform.QualityLossless, platform.QualityHiRes, platform.QualityAtmos
	cases := []struct {
		has       bool
		existing  platform.Quality
		requested platform.Quality
		want      Decision
	}{
		{false, S, L, DecisionDownload},
		{true, L, L, DecisionUseExisting},
		{true, L, H, DecisionUseExisting},
		{true, R, S, DecisionUseExisting},
		{true, H, L, DecisionReplace},
		{true, S, H, DecisionReplace},
		{true, L, R, DecisionReplace},
		{true, L, A, DecisionReplace},
		{true, A, R, DecisionUseExisting},
		{true, A, A, DecisionUseExisting},
	}
	for _, tc := range cases {
		if got := Decide(tc.has, tc.existing, tc.requested); got != tc.want {
			t.Errorf("Decide(%v, %s, %s) = %s, want %s", tc.has, tc.existing, tc.requested, got, tc.want)
		}
	}
}
