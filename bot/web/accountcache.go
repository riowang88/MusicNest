package web

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// Account status is slow to compute: most plugins probe their upstream, and a
// few (soda) chain several requests. The admin page used to wait for the
// slowest platform on every open (~10 s, the old per-call cap). Statuses are
// now cached in memory and refreshed in the background, one refresh per
// platform at a time; the page renders from the cache and asks for each stale
// card separately.

const (
	// accountStatusTimeout caps one plugin's AccountStatus. A probe still
	// running after this is reported as 检查超时; its late result still lands
	// in the cache.
	accountStatusTimeout = 6 * time.Second
	// accountStatusMaxAge: older cached statuses are refreshed in the
	// background when the list is opened.
	accountStatusMaxAge = 2 * time.Minute
	// accountStatusFreshAge: GET /api/admin/accounts/{platform} reuses a
	// status this recent instead of probing again.
	accountStatusFreshAge = 15 * time.Second
)

type statusResult struct {
	Status    *accountStatusDTO
	StatusErr *string
	Supported []string
	CheckedAt time.Time
	Duration  time.Duration
	TimedOut  bool
}

type statusEntry struct {
	last     *statusResult // last completed (or timed-out) result
	inflight chan struct{} // closed when the running refresh finishes
	running  *statusResult // result of the running refresh, set before close
}

type statusCache struct {
	mu      sync.Mutex
	entries map[string]*statusEntry
	// timeout is accountStatusTimeout; tests shorten it before any request.
	timeout time.Duration
}

func newStatusCache() *statusCache {
	return &statusCache{entries: map[string]*statusEntry{}, timeout: accountStatusTimeout}
}

func (c *statusCache) entry(name string) *statusEntry {
	e := c.entries[name]
	if e == nil {
		e = &statusEntry{}
		c.entries[name] = e
	}
	return e
}

func (c *statusCache) cached(name string) *statusResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[name]; e != nil {
		return e.last
	}
	return nil
}

// invalidate makes the next fresh read probe again.
func (c *statusCache) invalidate(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[name]; e != nil && e.last != nil {
		stale := *e.last
		stale.CheckedAt = time.Time{}
		e.last = &stale
	}
}

func (c *statusCache) refreshing(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[name]
	return e != nil && e.inflight != nil
}

// refresh starts (or joins) a background status probe for name and returns a
// channel closed when it completes.
func (s *Server) refreshStatus(name string, sp platform.AccountStatusProvider) <-chan struct{} {
	c := s.statusCache
	c.mu.Lock()
	e := c.entry(name)
	if e.inflight != nil {
		ch := e.inflight
		c.mu.Unlock()
		return ch
	}
	done := make(chan struct{})
	e.inflight = done
	c.mu.Unlock()

	go func() {
		res := s.probeStatus(name, sp)
		c.mu.Lock()
		e.last = res
		e.inflight = nil
		c.mu.Unlock()
		close(done)
	}()
	return done
}

// probeStatus runs one plugin's AccountStatus with a hard cap. When the cap
// hits, the plugin call keeps running and its eventual result replaces the
// timeout entry.
func (s *Server) probeStatus(name string, sp platform.AccountStatusProvider) *statusResult {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), s.statusCache.timeout)
	type out struct {
		st  platform.AccountStatus
		err error
	}
	ch := make(chan out, 1)
	go func() {
		st, err := sp.AccountStatus(ctx)
		ch <- out{st, err}
	}()
	select {
	case o := <-ch:
		cancel()
		res := s.statusResultFrom(name, o.st, o.err, start)
		s.logInfo("account status", "platform", name, "duration_ms", res.Duration.Milliseconds(), "logged_in", res.Status != nil && res.Status.LoggedIn, "error", res.StatusErr != nil)
		return res
	case <-ctx.Done():
		prev := s.statusCache.cached(name)
		res := &statusResult{CheckedAt: s.opts.Now(), Duration: time.Since(start), TimedOut: true}
		if prev != nil { // keep showing what we knew
			res.Status, res.StatusErr, res.Supported = prev.Status, prev.StatusErr, prev.Supported
		}
		s.logWarn("account status timed out", "platform", name, "timeout_ms", s.statusCache.timeout.Milliseconds())
		go func() { // late result still updates the cache
			o := <-ch
			cancel()
			late := s.statusResultFrom(name, o.st, o.err, start)
			s.logInfo("account status (late)", "platform", name, "duration_ms", late.Duration.Milliseconds())
			s.statusCache.mu.Lock()
			if e := s.statusCache.entries[name]; e != nil && e.inflight == nil {
				e.last = late
			}
			s.statusCache.mu.Unlock()
		}()
		return res
	}
}

func (s *Server) statusResultFrom(name string, st platform.AccountStatus, err error, start time.Time) *statusResult {
	res := &statusResult{CheckedAt: s.opts.Now(), Duration: time.Since(start)}
	if err != nil {
		msg := s.redact(name, err.Error())
		res.StatusErr = &msg
		return res
	}
	res.Status = &accountStatusDTO{
		LoggedIn:      st.LoggedIn,
		UserID:        st.UserID,
		Nickname:      s.redact(name, st.Nickname),
		Summary:       s.redactLines(name, st.Summary),
		AuthMode:      st.AuthMode,
		SessionSource: st.SessionSource,
		ExpiresAt:     st.ExpiresAt,
	}
	res.Supported = st.SupportedLogins
	return res
}

type statusMode int

const (
	statusCached statusMode = iota // never block; refresh in background when stale
	statusFresh                    // reuse if very recent, else probe and wait
	statusForce                    // always probe after any running one (import/QR/check)
)

// accountStatus returns the status to render for name and whether a refresh
// is still running for it.
func (s *Server) accountStatus(ctx context.Context, name string, sp platform.AccountStatusProvider, mode statusMode) (*statusResult, bool) {
	cached := s.statusCache.cached(name)
	switch mode {
	case statusCached:
		if cached == nil || s.opts.Now().Sub(cached.CheckedAt) > accountStatusMaxAge || cached.TimedOut {
			s.refreshStatus(name, sp)
		}
		return cached, s.statusCache.refreshing(name)
	case statusFresh:
		if cached != nil && !cached.TimedOut && s.opts.Now().Sub(cached.CheckedAt) < accountStatusFreshAge && !s.statusCache.refreshing(name) {
			return cached, false
		}
	case statusForce:
		// A refresh that started before the change may report the old
		// state: wait it out, then probe again.
		if s.statusCache.refreshing(name) {
			select {
			case <-s.refreshStatus(name, sp):
			case <-ctx.Done():
				return s.statusCache.cached(name), true
			}
		}
	}
	select {
	case <-s.refreshStatus(name, sp):
	case <-ctx.Done():
	case <-time.After(s.statusCache.timeout + time.Second):
	}
	return s.statusCache.cached(name), s.statusCache.refreshing(name)
}

// handleAccount returns one platform's account, probing it when the cached
// status is not fresh. The page calls it per card so cards fill in
// independently.
func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	name, ok := s.resolvePlatformName(r.PathValue("platform"))
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown platform")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": s.buildAccountMode(r.Context(), name, statusFresh)})
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	mode := statusCached
	if r.URL.Query().Get("fresh") == "1" {
		mode = statusFresh
	}
	accounts := []accountDTO{}
	if s.opts.Platforms != nil {
		names := s.opts.Platforms.List()
		sort.Strings(names)
		results := make([]accountDTO, len(names))
		var wg sync.WaitGroup
		for i, name := range names {
			wg.Add(1)
			go func(i int, name string) {
				defer wg.Done()
				results[i] = s.buildAccountMode(r.Context(), name, mode)
			}(i, name)
		}
		wg.Wait()
		// QR-capable first, then cookie import, then status-only, then
		// platforms without accounts; name order within each group.
		sort.SliceStable(results, func(i, j int) bool { return accountGroup(results[i]) < accountGroup(results[j]) })
		accounts = results
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}
