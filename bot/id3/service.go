package id3

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"go.senan.xyz/taglib"
)

type ID3Service struct {
	logger botpkg.Logger
}

func NewID3Service(logger botpkg.Logger) *ID3Service {
	return &ID3Service{logger: logger}
}

func (s *ID3Service) EmbedTags(audioPath string, tag *TagData, coverPath string) error {
	if tag == nil {
		return nil
	}

	ext := strings.ToLower(filepath.Ext(audioPath))
	if !isSupportedTagExtension(ext) {
		return errors.New("unsupported audio format for tags")
	}

	if err := ensureTaglibCanRead(audioPath, ext); err != nil {
		return err
	}

	workingTag := cloneTagData(tag)
	if workingTag == nil {
		workingTag = &TagData{}
	}

	if err := s.writeTagsWithTaglib(audioPath, ext, workingTag); err != nil {
		return err
	}

	if err := s.writeCoverWithTaglib(audioPath, coverPath, ext); err != nil {
		return err
	}

	return nil
}

func isSupportedTagExtension(ext string) bool {
	switch ext {
	case ".mp3", ".flac", ".m4a", ".mp4", ".ogg", ".opus":
		return true
	default:
		return false
	}
}

// ensureTaglibCanRead rejects Ogg payloads TagLib cannot tag reliably before
// anything is written. Vorbis and Opus report Format "ogg". Ogg FLAC reports
// Format "flac" and TagLib's writer leaves it unreadable to TagLib (and fails
// cover writes), so it is refused rather than half-tagged.
func ensureTaglibCanRead(audioPath, ext string) error {
	if ext != ".ogg" && ext != ".opus" {
		return nil
	}
	props, err := taglib.ReadProperties(audioPath)
	if err != nil {
		return fmt.Errorf("unsupported ogg stream for tags: %w", err)
	}
	if props.Format != "ogg" {
		return fmt.Errorf("unsupported ogg stream for tags: format %q", props.Format)
	}
	switch props.InnerCodec {
	case "vorbis", "opus":
		return nil
	default:
		return fmt.Errorf("unsupported ogg stream for tags: codec %q", props.InnerCodec)
	}
}

func (s *ID3Service) writeTagsWithTaglib(audioPath, ext string, tagData *TagData) error {
	tags := buildTaglibTags(tagData, ext)
	if len(tags) == 0 {
		return nil
	}
	return taglib.WriteTags(audioPath, tags, 0)
}

func (s *ID3Service) writeCoverWithTaglib(audioPath, coverPath, ext string) error {
	if strings.TrimSpace(coverPath) == "" {
		return nil
	}

	artwork, err := readCoverWithLimit(coverPath, 10*1024*1024)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("failed to read cover for tag embedding", "format", ext, "error", err)
		}
		return nil
	}

	if len(artwork) == 0 {
		return nil
	}

	return taglib.WriteImage(audioPath, artwork)
}

// Property keys TagLib understands for Vorbis comments but go-taglib does not
// export as constants.
const (
	taglibTrackTotal = "TRACKTOTAL"
	taglibDiscTotal  = "DISCTOTAL"
)

// usesVorbisComments reports whether the container stores tags as Vorbis
// comments, where track/disc totals are separate fields. ID3v2 and MP4 store
// them in the same frame/atom as the number ("n/total").
func usesVorbisComments(ext string) bool {
	switch ext {
	case ".flac", ".ogg", ".opus":
		return true
	default:
		return false
	}
}

// buildTaglibTags maps TagData to TagLib property keys for the given file
// extension (lower-case, with leading dot). Empty/zero values are omitted.
func buildTaglibTags(tagData *TagData, ext string) map[string][]string {
	tags := make(map[string][]string)
	if tagData == nil {
		return tags
	}

	addTaglibValue(tags, taglib.Title, tagData.Title)
	addTaglibValue(tags, taglib.Artist, tagData.Artist)
	addTaglibValue(tags, taglib.Album, tagData.Album)
	addTaglibValue(tags, taglib.AlbumArtist, tagData.AlbumArtist)
	addTaglibValue(tags, taglib.Date, tagData.Year)
	addTaglibValue(tags, taglib.Genre, tagData.Genre)
	addTaglibValue(tags, taglib.Comment, tagData.Comment)

	addTaglibValue(tags, taglib.ISRC, strings.ToUpper(tagData.ISRC))
	addNumberWithTotal(tags, ext, taglib.TrackNumber, taglibTrackTotal, tagData.TrackNumber, tagData.TrackTotal)
	addNumberWithTotal(tags, ext, taglib.DiscNumber, taglibDiscTotal, tagData.DiscNumber, tagData.DiscTotal)

	if lyrics := normalizedLyrics(tagData); lyrics != "" {
		tags[taglib.Lyrics] = []string{lyrics}
	}

	return tags
}

// addNumberWithTotal writes a track/disc number and its total. A total is only
// written alongside a positive number, so no format gets a "0/total" or a
// dangling total field.
func addNumberWithTotal(tags map[string][]string, ext, numberKey, totalKey string, number, total int) {
	if number <= 0 {
		return
	}
	if total < number {
		total = 0
	}
	switch {
	case total <= 0:
		tags[numberKey] = []string{strconv.Itoa(number)}
	case usesVorbisComments(ext):
		tags[numberKey] = []string{strconv.Itoa(number)}
		tags[totalKey] = []string{strconv.Itoa(total)}
	default:
		tags[numberKey] = []string{strconv.Itoa(number) + "/" + strconv.Itoa(total)}
	}
}

func addTaglibValue(tags map[string][]string, key, value string) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return
	}
	tags[key] = []string{trimmed}
}

func normalizedLyrics(tagData *TagData) string {
	if tagData == nil {
		return ""
	}
	return platform.NormalizeLRCTimestamps(tagData.Lyrics)
}

func cloneTagData(tagData *TagData) *TagData {
	if tagData == nil {
		return nil
	}
	cloned := *tagData
	if tagData.Extra != nil {
		cloned.Extra = make(map[string]any, len(tagData.Extra))
		for k, v := range tagData.Extra {
			cloned.Extra[k] = v
		}
	}
	return &cloned
}

func readCoverWithLimit(path string, maxSize int64) ([]byte, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if stat.Size() > maxSize {
		return nil, fmt.Errorf("cover image too large: %d bytes (max %d)", stat.Size(), maxSize)
	}
	return os.ReadFile(path)
}
