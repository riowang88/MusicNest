package lyric

import (
	"fmt"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// PayloadFrom builds a Payload from a platform.Lyrics, deriving a
// plain LRC track when only timestamped lines are present.
func PayloadFrom(lyrics *platform.Lyrics, platformName string) Payload {
	if lyrics == nil {
		return Payload{}
	}
	plain := strings.TrimSpace(lyrics.Plain)
	if plain == "" && len(lyrics.Timestamped) > 0 {
		plain = buildLRCFromTimestamped(lyrics.Timestamped)
	} else if plain != "" {
		plain = platform.NormalizeLRCTimestamps(lyrics.Plain)
	}
	source := platformName
	if source == "qqmusic" {
		source = "tencent"
	}
	return Payload{
		Lyric:       plain,
		Translation: lyrics.Translation,
		Roma:        lyrics.Roma,
		RawYRC:      lyrics.RawYRC,
		RawQRC:      lyrics.RawQRC,
		RawLYS:      lyrics.RawLYS,
		RawTTML:     lyrics.RawTTML,
		Source:      source,
	}
}

func buildLRCFromTimestamped(lines []platform.LyricLine) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		text := strings.TrimSpace(line.Text)
		if text == "" {
			continue
		}
		out = append(out, fmt.Sprintf("[%s]%s", FormatLRCTimestamp(line.Time), text))
	}
	return strings.Join(out, "\n")
}

// FormatLRCTimestamp renders d as an LRC "mm:ss.cc" timestamp.
func FormatLRCTimestamp(d time.Duration) string {
	minutes := int(d / time.Minute)
	seconds := int((d % time.Minute) / time.Second)
	centis := int((d % time.Second) / (10 * time.Millisecond))
	return fmt.Sprintf("%02d:%02d.%02d", minutes, seconds, centis)
}
