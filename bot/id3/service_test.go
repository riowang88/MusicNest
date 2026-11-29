package id3

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.senan.xyz/taglib"
)

func TestBuildTaglibTagsNumberTotals(t *testing.T) {
	full := &TagData{
		Title:       "Song",
		ISRC:        " usrc17607839 ",
		TrackNumber: 3,
		TrackTotal:  12,
		DiscNumber:  1,
		DiscTotal:   2,
	}
	cases := []struct {
		name string
		ext  string
		tag  *TagData
		want map[string][]string
	}{
		{
			name: "id3 slash form",
			ext:  ".mp3",
			tag:  full,
			want: map[string][]string{
				taglib.Title: {"Song"}, taglib.ISRC: {"USRC17607839"},
				taglib.TrackNumber: {"3/12"}, taglib.DiscNumber: {"1/2"},
			},
		},
		{
			name: "mp4 slash form",
			ext:  ".m4a",
			tag:  full,
			want: map[string][]string{
				taglib.Title: {"Song"}, taglib.ISRC: {"USRC17607839"},
				taglib.TrackNumber: {"3/12"}, taglib.DiscNumber: {"1/2"},
			},
		},
		{
			name: "vorbis separate totals",
			ext:  ".flac",
			tag:  full,
			want: map[string][]string{
				taglib.Title: {"Song"}, taglib.ISRC: {"USRC17607839"},
				taglib.TrackNumber: {"3"}, taglibTrackTotal: {"12"},
				taglib.DiscNumber: {"1"}, taglibDiscTotal: {"2"},
			},
		},
		{
			name: "opus separate totals",
			ext:  ".opus",
			tag:  &TagData{TrackNumber: 3, TrackTotal: 12},
			want: map[string][]string{taglib.TrackNumber: {"3"}, taglibTrackTotal: {"12"}},
		},
		{
			name: "empty values write nothing",
			ext:  ".flac",
			tag:  &TagData{ISRC: "  ", TrackTotal: 12, DiscTotal: 2},
			want: map[string][]string{},
		},
		{
			name: "total without number is dropped",
			ext:  ".mp3",
			tag:  &TagData{TrackTotal: 12},
			want: map[string][]string{},
		},
		{
			name: "total smaller than number is dropped",
			ext:  ".mp3",
			tag:  &TagData{TrackNumber: 5, TrackTotal: 3},
			want: map[string][]string{taglib.TrackNumber: {"5"}},
		},
		{
			name: "number without total keeps old behavior",
			ext:  ".ogg",
			tag:  &TagData{TrackNumber: 7, DiscNumber: 2},
			want: map[string][]string{taglib.TrackNumber: {"7"}, taglib.DiscNumber: {"2"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildTaglibTags(tc.tag, tc.ext)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// probeTags is the subset of ffprobe output used to check written tags.
type probeTags struct {
	Format  struct{ Tags map[string]string } `json:"format"`
	Streams []struct {
		CodecName string            `json:"codec_name"`
		CodecType string            `json:"codec_type"`
		Tags      map[string]string `json:"tags"`
	} `json:"streams"`
}

// ffprobeTags returns all format and audio stream tags with upper-cased keys
// (ffprobe reports Ogg comments on the stream, others on the format).
func ffprobeTags(t *testing.T, ffprobe, audioPath string) (map[string]string, string) {
	t.Helper()
	out, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format_tags:stream=codec_name,codec_type:stream_tags", "-of", "json", audioPath).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	if os.Getenv("ID3_DUMP_FFPROBE") != "" {
		t.Logf("ffprobe %s:\n%s", filepath.Base(audioPath), out)
	}
	var parsed probeTags
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("parse ffprobe: %v", err)
	}
	merged := map[string]string{}
	for k, v := range parsed.Format.Tags {
		merged[strings.ToUpper(k)] = v
	}
	codec := ""
	for _, s := range parsed.Streams {
		if s.CodecType != "audio" {
			continue
		}
		if codec == "" {
			codec = s.CodecName
		}
		for k, v := range s.Tags {
			merged[strings.ToUpper(k)] = v
		}
	}
	return merged, codec
}

func TestEmbedTagsWritesISRCAndTotalsToRealFiles(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required for real audio fixtures")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe required for tag verification")
	}

	// ffprobe key names differ per container: ID3v2 TSRC and MP4 freeform
	// ISRC both surface as "ISRC"/"TSRC"; ID3/MP4 totals live in "track"/"disc".
	formats := []struct {
		name      string
		ext       string
		codec     string
		wantCodec string
		vorbis    bool
	}{
		{name: "mp3", ext: ".mp3", codec: "libmp3lame", wantCodec: "mp3"},
		{name: "flac", ext: ".flac", codec: "flac", wantCodec: "flac", vorbis: true},
		{name: "m4a-aac", ext: ".m4a", codec: "aac", wantCodec: "aac"},
		{name: "ogg-vorbis", ext: ".ogg", codec: "libvorbis", wantCodec: "vorbis", vorbis: true},
		{name: "ogg-opus", ext: ".ogg", codec: "libopus", wantCodec: "opus", vorbis: true},
		{name: "opus", ext: ".opus", codec: "libopus", wantCodec: "opus", vorbis: true},
	}
	for _, format := range formats {
		t.Run(format.name, func(t *testing.T) {
			dir := t.TempDir()
			audioPath := filepath.Join(dir, "audio"+format.ext)
			cmd := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.3",
				"-c:a", format.codec, "-y", audioPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("generate fixture: %v: %s", err, out)
			}
			beforeAudio := decodedAudioHash(t, ffmpeg, audioPath)

			coverPath := filepath.Join(dir, "cover.png")
			cover := tinyPNG(t)
			if err := os.WriteFile(coverPath, cover, 0o644); err != nil {
				t.Fatal(err)
			}

			tag := &TagData{
				Title:       "晴天",
				Artist:      "周杰伦",
				Album:       "叶惠美",
				Year:        "2003",
				TrackNumber: 3,
				TrackTotal:  11,
				DiscNumber:  1,
				DiscTotal:   2,
				ISRC:        "TWK970300103",
			}
			if err := NewID3Service(nil).EmbedTags(audioPath, tag, coverPath); err != nil {
				t.Fatalf("EmbedTags: %v", err)
			}

			// TagLib read-back: canonical property names regardless of container.
			got, err := taglib.ReadTags(audioPath)
			if err != nil {
				t.Fatalf("read tags: %v", err)
			}
			want := map[string][]string{
				taglib.Title: {"晴天"},
				taglib.ISRC:  {"TWK970300103"},
			}
			if format.vorbis {
				want[taglib.TrackNumber] = []string{"3"}
				want[taglibTrackTotal] = []string{"11"}
				want[taglib.DiscNumber] = []string{"1"}
				want[taglibDiscTotal] = []string{"2"}
			} else {
				want[taglib.TrackNumber] = []string{"3/11"}
				want[taglib.DiscNumber] = []string{"1/2"}
			}
			for key, v := range want {
				if !reflect.DeepEqual(got[key], v) {
					t.Errorf("taglib %s = %q, want %q", key, got[key], v)
				}
			}
			if img, err := taglib.ReadImage(audioPath); err != nil || !bytes.Equal(img, cover) {
				t.Errorf("cover not embedded (err=%v, %d bytes)", err, len(img))
			}

			// ffprobe read-back: independent parser, proves players see the tags.
			probed, codec := ffprobeTags(t, ffprobe, audioPath)
			if codec != format.wantCodec {
				t.Errorf("codec = %q, want %q", codec, format.wantCodec)
			}
			if probed["TITLE"] != "晴天" {
				t.Errorf("ffprobe title = %q", probed["TITLE"])
			}
			isrc := probed["ISRC"]
			if isrc == "" {
				isrc = probed["TSRC"]
			}
			if isrc != "TWK970300103" {
				t.Errorf("ffprobe ISRC missing: %v", probed)
			}
			if format.vorbis {
				if probed["TRACK"] != "3" && probed["TRACKNUMBER"] != "3" {
					t.Errorf("ffprobe track number wrong: %v", probed)
				}
				if probed["TRACKTOTAL"] != "11" || probed["DISCTOTAL"] != "2" {
					t.Errorf("ffprobe totals wrong: %v", probed)
				}
			} else {
				if probed["TRACK"] != "3/11" || probed["DISC"] != "1/2" {
					t.Errorf("ffprobe track/disc wrong: %v", probed)
				}
			}

			if afterAudio := decodedAudioHash(t, ffmpeg, audioPath); afterAudio != beforeAudio {
				t.Errorf("decoded audio changed after tagging")
			}
		})
	}
}

// Ogg-encapsulated FLAC in a .ogg file is not writable: TagLib picks its
// parser by extension and the Vorbis parser rejects FLAC streams. No platform
// delivers Ogg FLAC, so this pins the behavior: an error, and the audio intact.
func TestEmbedTagsOggFLACFailsWithoutCorruption(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required for real audio fixtures")
	}
	audioPath := filepath.Join(t.TempDir(), "audio.ogg")
	if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=duration=0.2",
		"-c:a", "flac", "-y", audioPath).CombinedOutput(); err != nil {
		t.Fatalf("generate: %v: %s", err, out)
	}
	before := decodedAudioHash(t, ffmpeg, audioPath)
	beforeBytes, err := os.ReadFile(audioPath)
	if err != nil {
		t.Fatal(err)
	}
	err = NewID3Service(nil).EmbedTags(audioPath, &TagData{Title: "T", ISRC: "X"}, "")
	if err == nil || !strings.Contains(err.Error(), "unsupported ogg stream") {
		t.Fatalf("error = %v, want unsupported ogg stream (if TagLib now supports Ogg FLAC, move it to the supported list)", err)
	}
	afterBytes, err := os.ReadFile(audioPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterBytes, beforeBytes) {
		t.Error("file modified despite rejection")
	}
	if after := decodedAudioHash(t, ffmpeg, audioPath); after != before {
		t.Error("audio changed after failed tag write")
	}
}

func TestEmbedTagsOmitsEmptyNewFields(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required for real audio fixtures")
	}
	for _, f := range []struct{ ext, codec string }{
		{".mp3", "libmp3lame"}, {".flac", "flac"}, {".m4a", "aac"}, {".ogg", "libvorbis"}, {".opus", "libopus"},
	} {
		t.Run(f.ext, func(t *testing.T) {
			audioPath := filepath.Join(t.TempDir(), "audio"+f.ext)
			if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=duration=0.2",
				"-c:a", f.codec, "-y", audioPath).CombinedOutput(); err != nil {
				t.Fatalf("generate: %v: %s", err, out)
			}
			// Strip anything the encoder wrote so only our tags remain.
			if err := taglib.WriteTags(audioPath, map[string][]string{}, taglib.Clear); err != nil {
				t.Fatalf("clear: %v", err)
			}
			tag := &TagData{Title: "T", TrackNumber: 2, TrackTotal: 0, DiscTotal: 3, ISRC: " "}
			if err := NewID3Service(nil).EmbedTags(audioPath, tag, ""); err != nil {
				t.Fatalf("EmbedTags: %v", err)
			}
			got, err := taglib.ReadTags(audioPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{taglib.ISRC, taglibTrackTotal, taglibDiscTotal, taglib.DiscNumber} {
				if v, ok := got[key]; ok {
					t.Errorf("unexpected %s = %q", key, v)
				}
			}
			if !reflect.DeepEqual(got[taglib.TrackNumber], []string{"2"}) {
				t.Errorf("TRACKNUMBER = %q, want [2]", got[taglib.TrackNumber])
			}
		})
	}
}
