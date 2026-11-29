package lyric

import (
	"strings"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestLyricPayloadFrom(t *testing.T) {
	lyrics := &platform.Lyrics{
		Plain:       "[00:01.00]hello",
		Translation: "[00:01.00]你好",
		Roma:        "[00:01.00]haro",
		RawYRC:      "[1000,500](1000,500,0)hello",
		RawQRC:      "[1000,500]hello(1000,500)",
	}
	p := PayloadFrom(lyrics, "qqmusic")
	if p.Source != "tencent" {
		t.Errorf("qqmusic source should map to tencent, got %q", p.Source)
	}
	if p.RawYRC == "" || p.RawQRC == "" || p.Translation == "" || p.Roma == "" {
		t.Errorf("payload lost a track: %+v", p)
	}
}

func TestLyricPayloadFromTimestampedOnly(t *testing.T) {
	lyrics := &platform.Lyrics{
		Timestamped: []platform.LyricLine{
			{Time: time.Second, Text: "hello"},
			{Time: 3 * time.Second, Text: "world"},
		},
	}
	p := PayloadFrom(lyrics, "applemusic")
	if !strings.Contains(p.Lyric, "[00:01.00]hello") {
		t.Errorf("derived LRC wrong: %q", p.Lyric)
	}
	// And it should convert to text fine.
	out := Convert(p, "txt", Options{})
	if !strings.Contains(out, "hello") || !strings.Contains(out, "world") {
		t.Errorf("txt convert wrong: %q", out)
	}
}
