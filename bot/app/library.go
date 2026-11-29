package app

import (
	"context"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/download"
	"github.com/liuran001/MusicBot-Go/bot/id3"
	"github.com/liuran001/MusicBot-Go/bot/library"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/telegram/handler"
)

// initMediaServices builds the download and tag services shared by Telegram
// and the library. It runs before Start's Telegram early return, so Web/API-only
// mode has them as well. Idempotent.
func (a *App) initMediaServices() {
	if a.downloadService == nil {
		a.downloadService = download.NewDownloadService(download.DownloadServiceOptions{
			Timeout:              time.Duration(a.Config.GetInt("DownloadTimeout")) * time.Second,
			Proxy:                strings.TrimSpace(a.Config.GetString("DownloadProxy")),
			ProxyForPlatform:     a.Config.ResolveDownloadProxy,
			CheckMD5:             a.Config.GetBool("CheckMD5"),
			MaxRetries:           a.Config.GetInt("DownloadMaxRetries"),
			EnableMultipart:      a.Config.GetBool("EnableMultipartDownload"),
			MultipartConcurrency: a.Config.GetInt("MultipartConcurrency"),
			MultipartMinSize:     int64(a.Config.GetInt("MultipartMinSizeMB")) * 1024 * 1024,
		})
	}
	if a.id3Service == nil {
		a.id3Service = id3.NewID3Service(a.Logger)
	}
	if a.fetcher == nil {
		a.fetcher = &pipeline.Fetcher{}
	}
}

// startLibrary builds App.Library from the Library* config keys and resumes
// queued jobs. A failure is logged and leaves Library nil; it never stops the
// Telegram bot from starting.
func (a *App) startLibrary(ctx context.Context) {
	if a.Library != nil || a.Config == nil || a.DB == nil || a.PlatformManager == nil {
		return
	}
	dir := strings.TrimSpace(a.Config.GetString("LibraryDir"))
	if dir == "" {
		return
	}
	svc, err := library.New(library.Options{
		Dir:            dir,
		WriteLRC:       a.Config.GetBool("LibraryWriteLRC"),
		LRCTranslation: a.Config.GetBool("LibraryLRCTranslation"),
		Concurrency:    a.Config.GetInt("LibraryConcurrency"),
		Store:          a.DB,
		Platforms:      a.PlatformManager,
		Download:       a.downloadService,
		Tags:           a.id3Service,
		TagProviders:   func() map[string]id3.ID3TagProvider { return a.TagProviders },
		Fetcher:        a.fetcher,
		Logger:         a.Logger,
	})
	if err != nil {
		if a.Logger != nil {
			a.Logger.Error("music library disabled", "dir", dir, "error", err)
		}
		return
	}
	if err := svc.Start(ctx); err != nil && a.Logger != nil {
		a.Logger.Warn("music library: failed to resume queued jobs", "error", err)
	}
	a.Library = svc
	if a.Logger != nil {
		a.Logger.Info("music library ready", "dir", svc.Dir(), "concurrency", a.Config.GetInt("LibraryConcurrency"))
	}
}

// shareLibraryFetcher lets Telegram, the library and the Web API collapse
// identical in-flight track / download-info lookups into one request. Before
// Telegram starts (and in Web-only mode) library and web already share
// a.fetcher; this swaps both to the Telegram handler's instance.
func (a *App) shareLibraryFetcher(h *handler.MusicHandler) {
	if h == nil {
		return
	}
	shared := h.SharedFetcher()
	a.fetcher = shared
	if a.Library != nil {
		a.Library.SetFetcher(shared)
	}
	if a.web != nil {
		a.web.SetFetcher(shared)
	}
}

// closeLibrary stops library workers; interrupted jobs resume on next start.
func (a *App) closeLibrary(ctx context.Context) {
	if a.Library == nil {
		return
	}
	if err := a.Library.Close(ctx); err != nil && a.Logger != nil {
		a.Logger.Warn("music library: shutdown incomplete", "error", err)
	}
	a.Library = nil
}
