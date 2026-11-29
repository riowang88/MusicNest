package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-flac/go-flac"
	botpkg "github.com/liuran001/MusicBot-Go/bot"
)

var (
	probeExtractedAudioCodec = detectExtractedAudioCodec
	probePreparedAudioStream = detectPreparedAudioStream
	extractEmbeddedFLAC      = extractEmbeddedFLACFromContainer
	remuxExtractedAudioM4A   = remuxExtractedAudioToM4A
	downloadURLPattern       = regexp.MustCompile(`(?i)https?://[^\s]+`)
)

type preparedAudioStreamProbe struct {
	Codec         string
	SampleRate    int
	BitsPerRaw    int
	BitsPerSample int
}

// deriveBitrateFromFile derives bitrate and updates songInfo from actual file metrics.
// Uses file size and duration (from track or FLAC streaminfo if available).
// If duration is missing, attempts ffprobe as fallback.
// If duration still unknown, clears placeholder bitrate (>=900 kbps).
// Errors are silently ignored.
func deriveBitrateFromFile(filePath string, songInfo *botpkg.SongInfo) {
	if songInfo == nil || strings.TrimSpace(filePath) == "" {
		return
	}

	// Get file size
	stat, err := os.Stat(filePath)
	if err != nil || stat.Size() <= 0 {
		return
	}
	fileSizeBytes := stat.Size()

	// Correct file extension if FLAC header detected
	if isValidFLACFile(filePath) && !strings.EqualFold(songInfo.FileExt, "flac") {
		songInfo.FileExt = "flac"
	}

	// Determine duration: try existing, then FLAC, then ffprobe
	durationSeconds := songInfo.Duration
	if durationSeconds <= 0 || strings.EqualFold(songInfo.FileExt, "flac") {
		// Try FLAC streaminfo
		flacDuration := parseFLACDuration(filePath)
		if flacDuration > 0 {
			durationSeconds = flacDuration
			songInfo.Duration = flacDuration
		}
	}

	// Fallback: try ffprobe if duration still unknown
	if durationSeconds <= 0 {
		ffprobeDuration := getFFprobeDuration(filePath)
		if ffprobeDuration > 0 {
			durationSeconds = ffprobeDuration
			songInfo.Duration = ffprobeDuration
		}
	}

	// Prefer ffprobe-reported bitrate if available
	ffprobeBitrate := getFFprobeBitrate(filePath)
	if ffprobeBitrate > 0 {
		songInfo.BitRate = ffprobeBitrate
	} else if durationSeconds > 0 {
		bits := fileSizeBytes * 8
		bitRateBps := int(bits / int64(durationSeconds))
		if bitRateBps > 0 {
			songInfo.BitRate = bitRateBps
		}
	} else if songInfo.BitRate >= 900000 {
		// Duration still unknown: clear placeholder bitrate (>= 900 kbps = 900000 bps)
		songInfo.BitRate = 0
	}

	// Always update file size from actual file
	songInfo.MusicSize = int(fileSizeBytes)
}

// parseFLACDuration extracts duration in seconds from FLAC file's streaminfo block.
// Returns 0 if unable to parse or format is invalid.
func parseFLACDuration(filePath string) int {
	file, err := os.Open(filePath)
	if err != nil {
		return 0
	}
	defer file.Close()

	parsed, err := flac.ParseMetadata(file)
	if err != nil {
		return 0
	}

	streamInfo, err := parsed.GetStreamInfo()
	if err != nil || streamInfo == nil {
		return 0
	}

	if streamInfo.SampleRate > 0 && streamInfo.SampleCount > 0 {
		durationSeconds := int(streamInfo.SampleCount / int64(streamInfo.SampleRate))
		return durationSeconds
	}

	return 0
}

func isValidFLACFile(filePath string) bool {
	file, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer file.Close()

	header := make([]byte, 4)
	if _, err := io.ReadFull(file, header); err != nil {
		return false
	}

	return header[0] == 0x66 && header[1] == 0x4C && header[2] == 0x61 && header[3] == 0x43
}

func getFFprobeDuration(filePath string) int {
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffprobePath,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		filePath,
	)

	output, err := cmd.Output()
	if err != nil {
		return 0
	}

	durStr := strings.TrimSpace(string(output))
	if durStr == "" {
		return 0
	}

	durationFloat, err := strconv.ParseFloat(durStr, 64)
	if err != nil {
		return 0
	}

	if durationFloat <= 0 {
		return 0
	}

	return int(durationFloat)
}

func getFFprobeBitrate(filePath string) int {
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffprobePath,
		"-v", "error",
		"-show_entries", "format=bit_rate",
		"-of", "default=noprint_wrappers=1:nokey=1",
		filePath,
	)

	output, err := cmd.Output()
	if err != nil {
		return 0
	}

	bitrateStr := strings.TrimSpace(string(output))
	if bitrateStr == "" || strings.EqualFold(bitrateStr, "N/A") {
		return 0
	}

	bitrateFloat, err := strconv.ParseFloat(bitrateStr, 64)
	if err != nil || bitrateFloat <= 0 {
		return 0
	}

	return int(bitrateFloat)
}

func detectPreparedAudioStream(filePath string) (preparedAudioStreamProbe, error) {
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return preparedAudioStreamProbe{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffprobePath,
		"-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "stream=codec_name,sample_rate,bits_per_raw_sample,bits_per_sample",
		"-of", "default=noprint_wrappers=1",
		filePath,
	)
	output, err := cmd.Output()
	if err != nil {
		return preparedAudioStreamProbe{}, err
	}

	var probe preparedAudioStreamProbe
	for _, rawLine := range strings.Split(string(output), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(rawLine), "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "codec_name":
			probe.Codec = strings.ToLower(value)
		case "sample_rate":
			probe.SampleRate, _ = strconv.Atoi(value)
		case "bits_per_raw_sample":
			probe.BitsPerRaw, _ = strconv.Atoi(value)
		case "bits_per_sample":
			probe.BitsPerSample, _ = strconv.Atoi(value)
		}
	}
	if probe.Codec == "" {
		return preparedAudioStreamProbe{}, errors.New("ffprobe returned no audio codec")
	}
	return probe, nil
}

func classifyPreparedAppleMusicQuality(probe preparedAudioStreamProbe, current string) (string, bool) {
	codec := strings.ToLower(strings.TrimSpace(probe.Codec))
	switch codec {
	case "alac":
		if probe.SampleRate <= 0 {
			return "", false
		}
		if probe.SampleRate > 48000 {
			return "hires", true
		}
		return "lossless", true
	case "eac3", "ec-3", "ec+3":
		// ffprobe exposes the 5.1 E-AC-3 core but does not reliably surface the
		// JOC object metadata. Only verify Atmos when the selected HLS rendition
		// was already identified as Atmos by its group/CHANNELS attributes.
		if strings.EqualFold(strings.TrimSpace(current), "atmos") {
			return "atmos", true
		}
	}
	return "", false
}

func normalizeExtractedAudioPath(filePath, currentExt string) (string, string) {
	trimmedPath := strings.TrimSpace(filePath)
	if trimmedPath == "" {
		return filePath, currentExt
	}
	if _, err := os.Stat(trimmedPath); err != nil {
		base := strings.TrimSuffix(trimmedPath, filepath.Ext(trimmedPath))
		for _, candidateExt := range []string{".flac", ".m4a", ".mp4", ".mp3"} {
			candidate := base + candidateExt
			if _, statErr := os.Stat(candidate); statErr == nil {
				return candidate, strings.TrimPrefix(candidateExt, ".")
			}
		}
		return filePath, currentExt
	}
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(trimmedPath)))
	if ext == "" {
		ext = strings.ToLower(strings.TrimSpace(currentExt))
	}
	// Decide by what the bytes are, not by what the file is called. A platform
	// may name a download after its codec rather than its container: bilibili
	// serves lossless audio as FLAC inside MP4 (mimeType audio/mp4, codecs
	// fLaC, .m4s segments) and the plugin names it .flac. Such a file used to
	// skip this whole normalisation, so it reached the tagger as an MP4 wearing
	// a .flac name -- which TagLib resolves by extension, giving it a FLAC
	// parser for MP4 bytes and failing every save.
	if ext != ".mp4" && ext != ".m4a" && !hasISOBaseMediaHeader(trimmedPath) {
		if ext != "" {
			return filePath, strings.TrimPrefix(ext, ".")
		}
		return filePath, currentExt
	}
	codec, err := probeExtractedAudioCodec(trimmedPath)
	if err != nil {
		return filePath, currentExt
	}
	codec = strings.ToLower(strings.TrimSpace(codec))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	switch codec {
	case "flac":
		base := strings.TrimSuffix(trimmedPath, filepath.Ext(trimmedPath))
		newPath := base + ".flac"
		// Extract through a temporary file rather than straight to newPath: the
		// source may already carry the .flac name while holding an MP4, and
		// ffmpeg cannot read and write the same path.
		tmpPath := base + ".extract.flac"
		if err := extractEmbeddedFLAC(ctx, trimmedPath, tmpPath); err == nil {
			if err := os.Rename(tmpPath, newPath); err == nil {
				if newPath != trimmedPath {
					_ = os.Remove(trimmedPath)
				}
				return newPath, "flac"
			}
		}
		_ = os.Remove(tmpPath)
		return trimmedPath, "flac"
	case "aac", "alac":
		newPath := strings.TrimSuffix(trimmedPath, filepath.Ext(trimmedPath)) + ".m4a"
		if newPath != trimmedPath {
			if err := remuxExtractedAudioM4A(ctx, trimmedPath, newPath); err == nil {
				if removeErr := os.Remove(trimmedPath); removeErr == nil || os.IsNotExist(removeErr) {
					return newPath, "m4a"
				}
				_ = os.Remove(newPath)
			} else {
				_ = os.Remove(newPath)
			}
		}
		return trimmedPath, "m4a"
	default:
		if ext != "" {
			return trimmedPath, strings.TrimPrefix(ext, ".")
		}
		return trimmedPath, currentExt
	}
}

func detectExtractedAudioCodec(filePath string) (string, error) {
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffprobePath,
		"-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "stream=codec_name",
		"-of", "default=noprint_wrappers=1:nokey=1",
		filePath,
	)
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func extractEmbeddedFLACFromContainer(ctx context.Context, srcPath, dstPath string) error {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, "-y", "-i", srcPath, "-vn", "-c:a", "copy", dstPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("extract flac from audio container: %w, stderr: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func remuxExtractedAudioToM4A(ctx context.Context, srcPath, dstPath string) error {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, ffmpegPath, "-y", "-i", srcPath, "-vn", "-c:a", "copy", dstPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("remux extracted audio container: %w, stderr: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// hasISOBaseMediaHeader reports whether a file is an ISO base media container
// (MP4/M4A/MOV), which is identified by an "ftyp" box at offset 4 rather than
// by its name. Reading twelve bytes is cheap enough to run on every download;
// probing with ffprobe would not be.
func hasISOBaseMediaHeader(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	var header [12]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return false
	}
	return string(header[4:8]) == "ftyp"
}
