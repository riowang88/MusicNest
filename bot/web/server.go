// Package web serves the MusicNest HTTP API (docs/api.md) over the standard
// library's net/http. It has no Telegram dependency.
package web

import (
	"context"
	"errors"
	"github.com/liuran001/MusicBot-Go/bot/ai"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/httpproxy"
	"github.com/liuran001/MusicBot-Go/bot/pipeline"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// Config is the subset of *config.Config the server reads and writes.
type Config interface {
	GetString(key string) string
	GetInt(key string) int
	GetBool(key string) bool
	GetPluginConfig(name string) (config.PluginConfig, bool)
	SetGlobalKeys(pairs map[string]string) error
	PersistPluginConfig(plugin string, pairs map[string]string) error
	ResolveAPIProxyConfig(plugin string) httpproxy.Config
	ResolveDownloadProxy(plugin string) string
}

// Store persists sessions and the admin audit log. *db.Repository implements it.
type Store interface {
	CreateWebSession(ctx context.Context, s *db.WebSessionModel) error
	FindWebSession(ctx context.Context, id string, now time.Time) (*db.WebSessionModel, error)
	TouchWebSession(ctx context.Context, id string, now time.Time) error
	DeleteWebSession(ctx context.Context, id string) error
	DeleteExpiredWebSessions(ctx context.Context, now time.Time) (int64, error)
	DeleteWebSessionsByRole(ctx context.Context, role, keepID string) (int64, error)
	AppendWebAudit(ctx context.Context, entry *db.WebAuditLogModel) error
	ListWebAudit(ctx context.Context, limit int, beforeID uint) ([]db.WebAuditLogModel, error)
}

// Logger is the logging surface the server needs.
type Logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// Options configures a Server.
type Options struct {
	Config    Config
	Platforms platform.Manager
	Store     Store
	Logger    Logger
	// Fetcher dedupes track / download-info lookups. Nil creates a private one;
	// SetFetcher can swap in a shared instance later.
	Fetcher *pipeline.Fetcher
	// Library is the music library service (*library.Service). Nil disables
	// the download, event, library and playlist endpoints (503
	// library_disabled) and the library hit in /api/play.
	Library Library
	// Data persists library rows and playlists. *db.Repository implements it.
	// Required whenever Library is set.
	Data DataStore
	// Version is reported by /api/health.
	Version string
	// TelegramEnabled is reported by /api/health and settings.
	TelegramEnabled bool
	// HTTPClient performs proxied playback requests. Nil uses a default.
	HTTPClient *http.Client
	// EnvLocked reports whether a setting is pinned by an environment
	// variable. Nil uses config.IsEnvOverridden.
	EnvLocked func(key string) bool
	// BrowserDownloadDir overrides the temp area for "download to this
	// device" jobs (default CacheDir/web-downloads). It is emptied on start.
	BrowserDownloadDir string
	// Static, when set, serves every non-/api path (the embedded frontend).
	Static http.Handler
	// Now overrides the clock in tests.
	Now func() time.Time
	// AIFactory overrides how the AI radio client is built (tests).
	AIFactory func(ai.Config) (ai.Recommender, error)
}

// Server is the MusicNest HTTP API.
type Server struct {
	opts    Options
	fetcher atomic.Pointer[pipeline.Fetcher]
	events  *eventHub
	browser *browserDownloads
	closing chan struct{}
	closeMu sync.Once

	trackMetaMu sync.Mutex
	trackMeta   map[string]trackMeta
	client      *http.Client
	limiter     *loginLimiter
	qr          *qrManager
	statusCache *statusCache
	charts      *chartCache
	// egressURL overrides the egress lookup in connection tests (tests).
	egressURL string
	handler   http.Handler

	secretsMu   sync.Mutex
	seenSecrets map[string]map[string]struct{}

	mu          sync.Mutex
	server      *http.Server
	addr        string
	stopJanitor context.CancelFunc
}

// New builds a Server. It does not listen; call Start or use Handler.
func New(opts Options) *Server {
	if opts.Fetcher == nil {
		opts.Fetcher = &pipeline.Fetcher{}
	}
	if opts.EnvLocked == nil {
		opts.EnvLocked = config.IsEnvOverridden
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.Static = staticOr(opts.Static) // embedded frontend (web/) unless overridden
	client := opts.HTTPClient
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = 20 * time.Second
		client = &http.Client{Transport: transport}
	}
	s := &Server{
		opts:        opts,
		client:      client,
		limiter:     newLoginLimiter(5, 15*time.Minute, opts.Now),
		closing:     make(chan struct{}),
		qr:          newQRManager(),
		statusCache: newStatusCache(),
		charts:      newChartCache(),
		trackMeta:   make(map[string]trackMeta),
	}
	s.fetcher.Store(opts.Fetcher)
	s.events = newEventHub(s)
	s.browser = newBrowserDownloads(s)
	if s.libraryEnabled() {
		s.events.start()
		s.browser.start()
	}
	s.handler = s.routes()
	return s
}

// SetFetcher swaps the lookup deduplicator, e.g. to share the Telegram
// handler's instance. Nil is ignored.
func (s *Server) SetFetcher(f *pipeline.Fetcher) {
	if f != nil {
		s.fetcher.Store(f)
	}
}

func (s *Server) getFetcher() *pipeline.Fetcher { return s.fetcher.Load() }

// Close ends long-lived responses (SSE streams) and the event fan-out. It is
// called by Shutdown; tests using Handler directly call it themselves.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeMu.Do(func() {
		close(s.closing)
		s.qr.close()
		s.browser.close()
	})
}

// Handler returns the root handler (useful for httptest).
func (s *Server) Handler() http.Handler { return s.handler }

// Addr returns the bound address after Start.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Start listens on addr and serves in the background.
func (s *Server) Start(addr string) error {
	listener, err := net.Listen("tcp", strings.TrimSpace(addr))
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: proxied playback is a long streaming response.
		IdleTimeout: 120 * time.Second,
	}
	janitorCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.server = srv
	s.addr = listener.Addr().String()
	s.stopJanitor = cancel
	s.mu.Unlock()

	go s.sessionJanitor(janitorCtx)
	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logError("web server stopped", "error", err)
		}
	}()
	s.logInfo("web api listening", "addr", listener.Addr().String())
	return nil
}

// Shutdown stops the listener. A nil receiver or a server that never started
// is a no-op.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	// SSE handlers never go idle on their own; end them first so
	// http.Server.Shutdown does not wait for its deadline.
	s.Close()
	s.mu.Lock()
	srv, cancel := s.server, s.stopJanitor
	s.server, s.stopJanitor = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func (s *Server) sessionJanitor(ctx context.Context) {
	if s.opts.Store == nil {
		return
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if _, err := s.opts.Store.DeleteExpiredWebSessions(ctx, s.opts.Now()); err != nil && ctx.Err() == nil {
			s.logWarn("failed to prune expired web sessions", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.require(levelListener, s.handleLogout))
	mux.HandleFunc("GET /api/auth/me", s.require(levelListener, s.handleMe))

	mux.HandleFunc("GET /api/platforms", s.require(levelListener, s.handlePlatforms))
	mux.HandleFunc("GET /api/search", s.require(levelListener, s.handleSearch))
	mux.HandleFunc("GET /api/resolve", s.require(levelListener, s.handleResolve))
	mux.HandleFunc("GET /api/tracks/{platform}/{id...}", s.require(levelListener, s.handleTrack))
	mux.HandleFunc("GET /api/play/{platform}/{id...}", s.require(levelListener, s.handlePlay, allowQueryKey))
	mux.HandleFunc("GET /api/lyrics/{platform}/{id...}", s.require(levelListener, s.handleOnlineLyrics))
	mux.HandleFunc("GET /api/quick", s.require(levelListener, s.handleQuick, allowQueryKey))

	mux.HandleFunc("POST /api/downloads", s.require(levelListener, s.needLibrary(s.handleDownloadCreate)))
	mux.HandleFunc("GET /api/downloads", s.require(levelListener, s.needLibrary(s.handleDownloadList)))
	mux.HandleFunc("GET /api/downloads/{id}", s.require(levelListener, s.needLibrary(s.handleDownloadGet)))
	mux.HandleFunc("DELETE /api/downloads/{id}", s.require(levelListener, s.needLibrary(s.handleDownloadDelete)))
	mux.HandleFunc("POST /api/downloads/{id}/retry", s.require(levelListener, s.needLibrary(s.handleDownloadRetry)))
	mux.HandleFunc("GET /api/downloads/{id}/file", s.require(levelListener, s.needLibrary(s.handleBrowserFile), allowQueryKey))
	mux.HandleFunc("GET /api/events", s.require(levelListener, s.needLibrary(s.handleEvents)))

	mux.HandleFunc("GET /api/library/tracks", s.require(levelListener, s.needLibrary(s.handleLibraryList)))
	mux.HandleFunc("GET /api/library/artists", s.require(levelListener, s.needLibrary(s.handleLibraryArtists)))
	mux.HandleFunc("GET /api/library/albums", s.require(levelListener, s.needLibrary(s.handleLibraryAlbums)))
	mux.HandleFunc("GET /api/library/tracks/{id}", s.require(levelListener, s.needLibrary(s.handleLibraryGet)))
	mux.HandleFunc("GET /api/library/tracks/{id}/stream", s.require(levelListener, s.needLibrary(s.handleLibraryStream), allowQueryKey))
	mux.HandleFunc("GET /api/library/tracks/{id}/cover", s.require(levelListener, s.needLibrary(s.handleLibraryCover), allowQueryKey))
	mux.HandleFunc("GET /api/library/tracks/{id}/download", s.require(levelListener, s.needLibrary(s.handleLibraryDownload), allowQueryKey))
	mux.HandleFunc("GET /api/library/zip", s.require(levelListener, s.needLibrary(s.handleLibraryZip), allowQueryKey))
	mux.HandleFunc("GET /api/library/tracks/{id}/lyrics", s.require(levelListener, s.needLibrary(s.handleLibraryLyrics)))
	mux.HandleFunc("DELETE /api/library/tracks/{id}", s.require(levelAdmin, s.needLibrary(s.handleLibraryDelete)))

	mux.HandleFunc("GET /api/playlists", s.require(levelListener, s.needLibrary(s.handlePlaylistList)))
	mux.HandleFunc("POST /api/playlists", s.require(levelListener, s.needLibrary(s.handlePlaylistCreate)))
	mux.HandleFunc("POST /api/playlists/import", s.require(levelListener, s.needLibrary(s.handlePlaylistImport)))
	mux.HandleFunc("GET /api/playlists/{id}", s.require(levelListener, s.needLibrary(s.handlePlaylistGet)))
	mux.HandleFunc("PATCH /api/playlists/{id}", s.require(levelListener, s.needLibrary(s.handlePlaylistPatch)))
	mux.HandleFunc("DELETE /api/playlists/{id}", s.require(levelListener, s.needLibrary(s.handlePlaylistDelete)))
	mux.HandleFunc("POST /api/playlists/{id}/items", s.require(levelListener, s.needLibrary(s.handlePlaylistAddItems)))
	mux.HandleFunc("DELETE /api/playlists/{id}/items/{item_id}", s.require(levelListener, s.needLibrary(s.handlePlaylistDeleteItem)))
	mux.HandleFunc("PUT /api/playlists/{id}/items/order", s.require(levelListener, s.needLibrary(s.handlePlaylistReorder)))
	mux.HandleFunc("POST /api/playlists/{id}/sync", s.require(levelListener, s.needLibrary(s.handlePlaylistSync)))
	mux.HandleFunc("POST /api/playlists/{id}/download", s.require(levelListener, s.needLibrary(s.handlePlaylistDownload)))
	mux.HandleFunc("GET /api/playlists/{id}/m3u8", s.require(levelListener, s.needLibrary(s.handlePlaylistM3U8)))
	mux.HandleFunc("GET /api/playlists/{id}/zip", s.require(levelListener, s.needLibrary(s.handlePlaylistZip), allowQueryKey))
	mux.HandleFunc("POST /api/playlists/{id}/export", s.require(levelListener, s.needLibrary(s.handlePlaylistExport)))

	mux.HandleFunc("GET /api/admin/accounts", s.require(levelAdmin, s.handleAccounts))
	mux.HandleFunc("GET /api/admin/accounts/{platform}", s.require(levelAdmin, s.handleAccount))
	mux.HandleFunc("GET /api/admin/accounts/{platform}/proxy", s.require(levelAdmin, s.handlePlatformProxyGet))
	mux.HandleFunc("PUT /api/admin/accounts/{platform}/proxy", s.require(levelAdmin, s.handlePlatformProxyPut))
	mux.HandleFunc("POST /api/admin/accounts/{platform}/proxy/test", s.require(levelAdmin, s.handlePlatformProxyTest))
	mux.HandleFunc("GET /api/admin/proxy", s.require(levelAdmin, s.handleGlobalProxyGet))
	mux.HandleFunc("PUT /api/admin/proxy", s.require(levelAdmin, s.handleGlobalProxyPut))
	mux.HandleFunc("POST /api/admin/accounts/{platform}/cookie", s.require(levelAdmin, s.handleAccountCookie))
	mux.HandleFunc("POST /api/admin/accounts/{platform}/cookie/parse", s.require(levelAdmin, s.handleAccountCookieParse))
	mux.HandleFunc("POST /api/admin/accounts/{platform}/check", s.require(levelAdmin, s.handleAccountCheck))
	mux.HandleFunc("POST /api/admin/accounts/{platform}/qr", s.require(levelAdmin, s.handleQRStart))
	mux.HandleFunc("GET /api/admin/accounts/{platform}/qr/{session_id}", s.require(levelAdmin, s.handleQRStatus))
	mux.HandleFunc("DELETE /api/admin/accounts/{platform}/qr/{session_id}", s.require(levelAdmin, s.handleQRCancel))
	mux.HandleFunc("GET /api/admin/settings", s.require(levelAdmin, s.handleSettingsGet))
	mux.HandleFunc("PATCH /api/admin/settings", s.require(levelAdmin, s.handleSettingsPatch))
	mux.HandleFunc("GET /api/admin/audit", s.require(levelAdmin, s.handleAudit))
	mux.HandleFunc("POST /api/admin/password", s.require(levelAdmin, s.handleAdminPassword))
	mux.HandleFunc("GET /api/admin/ai", s.require(levelAdmin, s.handleAIConfigGet))
	mux.HandleFunc("PUT /api/admin/ai", s.require(levelAdmin, s.handleAIConfigPut))
	mux.HandleFunc("POST /api/admin/ai/test", s.require(levelAdmin, s.handleAIConfigTest))
	mux.HandleFunc("POST /api/history", s.require(levelListener, s.needLibrary(s.handleHistoryAppend)))
	mux.HandleFunc("GET /api/history", s.require(levelListener, s.needLibrary(s.handleHistoryList)))
	mux.HandleFunc("GET /api/charts", s.require(levelListener, s.handleChartList))
	mux.HandleFunc("GET /api/charts/{platform}/{id}", s.require(levelListener, s.handleChartGet))
	mux.HandleFunc("GET /api/radio/status", s.require(levelListener, s.needLibrary(s.handleRadioStatus)))
	mux.HandleFunc("POST /api/radio/next", s.require(levelListener, s.needLibrary(s.handleRadioNext)))

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	if s.opts.Static != nil {
		mux.Handle("/", s.opts.Static)
	}
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"version":  s.opts.Version,
		"telegram": s.opts.TelegramEnabled,
	})
}

func (s *Server) logInfo(msg string, args ...any) {
	if s.opts.Logger != nil {
		s.opts.Logger.Info(msg, args...)
	}
}

func (s *Server) logWarn(msg string, args ...any) {
	if s.opts.Logger != nil {
		s.opts.Logger.Warn(msg, args...)
	}
}

func (s *Server) logError(msg string, args ...any) {
	if s.opts.Logger != nil {
		s.opts.Logger.Error(msg, args...)
	}
}

// cfgString reads a config value, tolerating a nil Config in tests.
func (s *Server) cfgString(key string) string {
	if s.opts.Config == nil {
		return ""
	}
	return strings.TrimSpace(s.opts.Config.GetString(key))
}
