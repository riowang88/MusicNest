package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/liuran001/MusicBot-Go/bot/web"
)

// startWeb starts the Web/API server when WebListenAddr is set. It must run
// before the Telegram early return in Start so Web-only mode serves. A bind
// failure is fatal: the operator asked for the listener explicitly, and in
// Web-only mode the process would otherwise do nothing.
func (a *App) startWeb(ctx context.Context) error {
	if a.Config == nil || !a.Config.WebEnabled() {
		return nil
	}
	addr := strings.TrimSpace(a.Config.GetString("WebListenAddr"))
	version := a.Build.BinVersion
	if version == "" {
		version = "dev"
	}
	opts := web.Options{
		Config:          a.Config,
		Platforms:       a.PlatformManager,
		Version:         version,
		TelegramEnabled: a.Telegram != nil,
		Fetcher:         a.fetcher,
	}
	if a.DB != nil {
		opts.Store = a.DB
		opts.Data = a.DB
	}
	// Assign only a non-nil service: a typed nil in the interface would look
	// enabled to the web layer.
	if a.Library != nil {
		opts.Library = a.Library
	}
	if a.Logger != nil {
		opts.Logger = a.Logger
	}
	srv := web.New(opts)
	if err := srv.Start(addr); err != nil {
		return fmt.Errorf("start web api on %s: %w", addr, err)
	}
	a.web = srv
	if a.Logger != nil && a.Config.GetString("AdminPasswordHash") == "" && a.Config.GetString("ListenerPassword") == "" {
		a.Logger.Warn("web api has no AdminPasswordHash or ListenerPassword; login is disabled until one is set (generate a hash with -hash-password)")
	}
	return nil
}

// shutdownWeb stops the Web/API server; a server that never started is a no-op.
func (a *App) shutdownWeb(ctx context.Context) {
	if a.web == nil {
		return
	}
	if err := a.web.Shutdown(ctx); err != nil && a.Logger != nil {
		a.Logger.Warn("failed to stop web api", "error", err)
	}
	a.web = nil
}
