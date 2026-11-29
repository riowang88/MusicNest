package pipeline

import (
	"context"
	"reflect"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestResolveQueryMatchesURLWithoutConsultingDefault(t *testing.T) {
	plat := newFakePlatform("netease")
	plat.urlRule = hostRule("music.example", "/song/")
	r := Resolver{Platforms: newTestManager(plat)}

	called := false
	name, id, ok := r.ResolveQuery(context.Background(), "listen https://music.example/song/123 ", func() string {
		called = true
		return "netease"
	})
	if !ok || name != "netease" || id != "123" {
		t.Fatalf("got (%q, %q, %v)", name, id, ok)
	}
	if called {
		t.Fatal("default platform looked up for a URL query")
	}
}

func TestResolveQueryKeywordWalksPrimaryThenFallback(t *testing.T) {
	primary := newFakePlatform("netease")
	primary.search = true
	fallback := newFakePlatform("qqmusic")
	fallback.search = true
	fallback.results = []platform.Track{{ID: ""}, {ID: "q9"}}
	r := Resolver{Platforms: newTestManager(primary, fallback), FallbackPlatform: "qqmusic"}

	name, id, ok := r.ResolveQuery(context.Background(), "some song", func() string { return "netease" })
	if !ok || name != "qqmusic" || id != "q9" {
		t.Fatalf("got (%q, %q, %v)", name, id, ok)
	}
	if primary.searchHits.Load() != 1 || fallback.searchHits.Load() != 1 {
		t.Fatalf("search hits primary=%d fallback=%d", primary.searchHits.Load(), fallback.searchHits.Load())
	}
}

func TestResolveQueryRejectsEmptyAndUnmatched(t *testing.T) {
	r := Resolver{Platforms: newTestManager(newFakePlatform("netease"))}
	if _, _, ok := r.ResolveQuery(context.Background(), "   ", nil); ok {
		t.Fatal("blank query resolved")
	}
	if _, _, ok := (&Resolver{}).ResolveQuery(context.Background(), "x", nil); ok {
		t.Fatal("nil manager resolved")
	}
	if _, _, ok := r.ResolveQuery(context.Background(), "nothing searchable", nil); ok {
		t.Fatal("query without searchable platforms resolved")
	}
}

func TestBuildSearchOrderDedupes(t *testing.T) {
	a := newFakePlatform("a")
	a.search = true
	b := newFakePlatform("b")
	b.search = true
	c := newFakePlatform("c") // not searchable
	manager := newTestManager(a, b, c)

	got := BuildSearchOrder(manager, " b ", "b")
	if want := []string{"b", "a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildSearchOrder = %v, want %v", got, want)
	}
	if got := SearchPlatforms(nil); got != nil {
		t.Fatalf("SearchPlatforms(nil) = %v", got)
	}
}
