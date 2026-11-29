package pipeline

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	botpkg "github.com/liuran001/MusicBot-Go/bot"
	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// oneSecondWAV is one second of 8 kHz mono PCM, enough for VerifyFullAudio.
func oneSecondWAV(t *testing.T) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe required for prepare tests")
	}
	const dataSize = 8000 * 2
	data := make([]byte, 44+dataSize)
	copy(data, "RIFF")
	binary.LittleEndian.PutUint32(data[4:], uint32(len(data)-8))
	copy(data[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(data[16:], 16)
	binary.LittleEndian.PutUint16(data[20:], 1)
	binary.LittleEndian.PutUint16(data[22:], 1)
	binary.LittleEndian.PutUint32(data[24:], 8000)
	binary.LittleEndian.PutUint32(data[28:], 16000)
	binary.LittleEndian.PutUint16(data[32:], 2)
	binary.LittleEndian.PutUint16(data[34:], 16)
	copy(data[36:], "data")
	binary.LittleEndian.PutUint32(data[40:], dataSize)
	return data
}

func TestPrepareProducesVerifiedFileAndReportsProgress(t *testing.T) {
	payload := oneSecondWAV(t)
	cacheDir := t.TempDir()
	p := &Preparer{CacheDir: cacheDir, Download: download.NewDownloadService(download.DownloadServiceOptions{})}
	info := &platform.DownloadInfo{URL: "test://audio", Format: "wav", Downloader: func(_ context.Context, _ *platform.DownloadInfo, path string, progress func(int64, int64)) (int64, error) {
		progress(int64(len(payload))/2, int64(len(payload)))
		progress(int64(len(payload)), int64(len(payload)))
		return int64(len(payload)), os.WriteFile(path, payload, 0o600)
	}}
	track := &platform.Track{ID: "42", Title: "Song", Duration: time.Second}
	song := &botpkg.SongInfo{SongName: "Song", SongArtists: "A/B"}

	var calls int
	var lastWritten, lastTotal int64
	musicPath, picPath, cleanup, err := p.Prepare(context.Background(), newFakePlatform("test"), track, track.ID, info, song, func(written, total int64) {
		calls++
		lastWritten, lastTotal = written, total
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if calls != 2 || lastWritten != lastTotal || lastTotal != int64(len(payload)) {
		t.Fatalf("progress not forwarded: calls=%d written=%d total=%d", calls, lastWritten, lastTotal)
	}
	if !song.AudioValidated || song.Duration != 1 || song.FileExt != "wav" || song.MusicSize != len(payload) {
		t.Fatalf("song info not filled: %+v", song)
	}
	if picPath != "" {
		t.Fatalf("no cover expected, got %q", picPath)
	}
	if filepath.Base(musicPath) != "A,B - Song.wav" || !strings.HasPrefix(musicPath, cacheDir) {
		t.Fatalf("unexpected final path %q", musicPath)
	}
	if _, err := os.Stat(musicPath); err != nil {
		t.Fatalf("final file missing: %v", err)
	}
	if err := CleanupFiles(cleanup...); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if entries, _ := os.ReadDir(cacheDir); len(entries) != 0 {
		t.Fatalf("cleanup list incomplete, left %v", entries)
	}
}

func TestPrepareRejectsPreviewAndCleansUp(t *testing.T) {
	payload := oneSecondWAV(t)
	cacheDir := t.TempDir()
	p := &Preparer{CacheDir: cacheDir, Download: download.NewDownloadService(download.DownloadServiceOptions{})}
	info := &platform.DownloadInfo{URL: "test://audio", Format: "wav", Downloader: func(_ context.Context, _ *platform.DownloadInfo, path string, _ func(int64, int64)) (int64, error) {
		return int64(len(payload)), os.WriteFile(path, payload, 0o600)
	}}
	track := &platform.Track{ID: "1", Title: "Preview", Duration: time.Minute}
	song := &botpkg.SongInfo{}
	path, _, _, err := p.Prepare(context.Background(), newFakePlatform("test"), track, track.ID, info, song, nil)
	if !errors.Is(err, platform.ErrIncompleteAudio) || path != "" || song.AudioValidated {
		t.Fatalf("preview escaped: path=%q validated=%t err=%v", path, song.AudioValidated, err)
	}
	if entries, _ := os.ReadDir(cacheDir); len(entries) != 0 {
		t.Fatalf("rejected audio not cleaned: %v", entries)
	}
}

func TestPrepareValidatesInputsBeforeDownloading(t *testing.T) {
	noDownload := &platform.DownloadInfo{URL: "test://audio", Downloader: func(context.Context, *platform.DownloadInfo, string, func(int64, int64)) (int64, error) {
		t.Fatal("download attempted")
		return 0, nil
	}}
	track := &platform.Track{Title: "T", Duration: time.Second}

	if _, _, _, err := (&Preparer{}).Prepare(context.Background(), nil, track, "1", noDownload, &botpkg.SongInfo{}, nil); err == nil || !strings.Contains(err.Error(), "download service not configured") {
		t.Fatalf("missing download service: %v", err)
	}
	p := &Preparer{CacheDir: t.TempDir(), Download: download.NewDownloadService(download.DownloadServiceOptions{})}
	if _, _, _, err := p.Prepare(context.Background(), nil, track, "1", &platform.DownloadInfo{}, &botpkg.SongInfo{}, nil); err == nil || !strings.Contains(err.Error(), "download info unavailable") {
		t.Fatalf("missing URL: %v", err)
	}
	if _, _, _, err := p.Prepare(context.Background(), nil, &platform.Track{Title: "T"}, "1", noDownload, &botpkg.SongInfo{}, nil); !errors.Is(err, platform.ErrIncompleteAudio) {
		t.Fatalf("missing duration: %v", err)
	}
	if _, _, _, err := p.Prepare(context.Background(), nil, track, "1", noDownload, nil, nil); !errors.Is(err, platform.ErrIncompleteAudio) {
		t.Fatalf("nil song info: %v", err)
	}
}
