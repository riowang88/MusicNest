package library

import (
	"context"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestNormalizeTitle(t *testing.T) {
	cases := map[string]string{
		"Hello, World!":  "helloworld",
		"Ｈｅｌｌｏ　Ｗｏｒｌｄ":    "helloworld",
		"晴天 (Live)":      "晴天live",
		"  Don't Stop  ": "dontstop",
	}
	for in, want := range cases {
		if got := NormalizeTitle(in); got != want {
			t.Errorf("NormalizeTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAcceptCandidate(t *testing.T) {
	src := Metadata{Title: "Hello, World", Duration: 200 * time.Second}
	cases := []struct {
		name string
		cand *platform.Track
		want bool
	}{
		{"exact", &platform.Track{Title: "Hello World", Duration: 200 * time.Second}, true},
		{"within +3s", &platform.Track{Title: "hello world", Duration: 203 * time.Second}, true},
		{"within -3s", &platform.Track{Title: "HELLO WORLD!", Duration: 197 * time.Second}, true},
		{"just over 3s", &platform.Track{Title: "Hello World", Duration: 203*time.Second + time.Millisecond}, false},
		{"different title", &platform.Track{Title: "Hello World (Live)", Duration: 200 * time.Second}, false},
		{"unknown duration", &platform.Track{Title: "Hello World"}, false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := AcceptCandidate(src, tc.cand); got != tc.want {
			t.Errorf("%s: AcceptCandidate = %v, want %v", tc.name, got, tc.want)
		}
	}
	if AcceptCandidate(Metadata{Title: "x"}, &platform.Track{Title: "x", Duration: time.Second}) {
		t.Error("source without duration must not accept")
	}
}

func TestFillEmptyOnlyEmptyFields(t *testing.T) {
	md := Metadata{Title: "T", Album: "Mine", Year: 0, TrackNumber: 0}
	cand := &platform.Track{
		ID: "9", Platform: "kuwo", Title: "T", Year: 2001, TrackNumber: 5,
		Album: &platform.Album{Title: "Theirs"},
	}
	filled := FillEmpty(&md, cand)
	if md.Album != "Mine" {
		t.Fatalf("album overwritten: %q", md.Album)
	}
	if md.Year != 2001 {
		t.Fatalf("year not filled: %d", md.Year)
	}
	if md.TrackNumber != 0 {
		t.Fatalf("track number from a different album must not be used, got %d", md.TrackNumber)
	}
	if len(filled) != 1 || filled[0] != "year" || md.Completed["year"] != "kuwo:9" {
		t.Fatalf("filled=%v completed=%v", filled, md.Completed)
	}

	md2 := Metadata{Title: "T"}
	cand.Album = &platform.Album{Title: "Theirs", Artists: []platform.Artist{{Name: "AA"}}, TrackCount: 10}
	FillEmpty(&md2, cand)
	if md2.Album != "Theirs" || md2.AlbumArtist != "AA" || md2.TrackNumber != 5 || md2.TrackTotal != 10 || md2.Year != 2001 {
		t.Fatalf("unexpected fill: %+v", md2)
	}
	if got := md2.CompletedString(); got != "album=kuwo:9,album_artist=kuwo:9,track=kuwo:9,track_total=kuwo:9,year=kuwo:9" {
		t.Fatalf("CompletedString = %q", got)
	}
}

func TestCompleterAcceptsOnlyMatchingCandidates(t *testing.T) {
	src := &fakePlatform{name: "netease", search: true}
	wrongDur := &fakePlatform{name: "aaa", search: true, results: []platform.Track{
		{ID: "w1", Title: "Song", Duration: 230 * time.Second, Album: &platform.Album{Title: "Wrong"}, Year: 1999, TrackNumber: 9},
	}}
	wrongTitle := &fakePlatform{name: "bbb", search: true, results: []platform.Track{
		{ID: "w2", Title: "Song (Remix)", Duration: 200 * time.Second, Album: &platform.Album{Title: "Wrong2"}, Year: 1998, TrackNumber: 8},
	}}
	good := &fakePlatform{name: "kuwo", search: true,
		results: []platform.Track{{ID: "g1", Title: "song", Duration: 202 * time.Second}},
		tracks: map[string]*platform.Track{"g1": {
			ID: "g1", Platform: "kuwo", Title: "Song", Duration: 202 * time.Second,
			Album: &platform.Album{Title: "Right Album"}, Year: 2010, TrackNumber: 4,
		}},
	}
	manager := platform.NewManager()
	for _, p := range []*fakePlatform{src, wrongDur, wrongTitle, good} {
		manager.Register(p)
	}
	c := &completer{
		platforms: func() []string { return []string{"netease", "aaa", "bbb", "kuwo"} },
		get:       manager.Get,
		track: func(ctx context.Context, name, id string) (*platform.Track, error) {
			return manager.Get(name).GetTrack(ctx, id)
		},
	}
	md := Metadata{Title: "Song", Artists: []string{"X"}, Duration: 200 * time.Second}
	c.complete(context.Background(), "netease", &md)
	if src.searchHits.Load() != 0 {
		t.Fatal("source platform must not be searched")
	}
	if md.Album != "Right Album" || md.Year != 2010 || md.TrackNumber != 4 {
		t.Fatalf("unexpected completion: %+v", md)
	}
	if md.Completed["album"] != "kuwo:g1" {
		t.Fatalf("completed = %v", md.Completed)
	}

	// Nothing to complete: no searches at all.
	before := good.searchHits.Load()
	full := Metadata{Title: "Song", Album: "A", Year: 1, TrackNumber: 1, Duration: time.Second}
	c.complete(context.Background(), "netease", &full)
	if good.searchHits.Load() != before {
		t.Fatal("complete searched although nothing was missing")
	}
}
