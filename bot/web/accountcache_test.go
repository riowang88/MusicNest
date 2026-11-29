package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type slowStatusPlatform struct {
	*fakePlatform
	delay time.Duration
	calls atomic.Int32
	mu    sync.Mutex
	nick  string
}

func (p *slowStatusPlatform) AccountStatus(ctx context.Context) (platform.AccountStatus, error) {
	p.calls.Add(1)
	time.Sleep(p.delay) // deliberately ignores ctx, like a stuck upstream call
	p.mu.Lock()
	defer p.mu.Unlock()
	return platform.AccountStatus{LoggedIn: true, Nickname: p.nick, Summary: "- 状态: 已登录"}, nil
}

func getAccounts(t *testing.T, h *harness, s *session, path string) (map[string]accountDTO, time.Duration) {
	t.Helper()
	start := time.Now()
	body := expectStatus(t, h.do("GET", path, nil, nil, s), http.StatusOK, "")
	took := time.Since(start)
	var list struct {
		Accounts []accountDTO `json:"accounts"`
		Account  *accountDTO  `json:"account"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]accountDTO{}
	for _, a := range list.Accounts {
		out[a.Platform] = a
	}
	if list.Account != nil {
		out[list.Account.Platform] = *list.Account
	}
	return out, took
}

func TestAccountsServeCacheAndRefreshPerCard(t *testing.T) {
	h := newHarness(t)
	slow := &slowStatusPlatform{fakePlatform: &fakePlatform{name: "slowplat"}, delay: 400 * time.Millisecond, nick: "first"}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(slow)
	admin := h.login(testAdminPassword)

	// Cold: the list does not wait for the slow probe.
	accts, took := getAccounts(t, h, admin, "/api/admin/accounts")
	if took > 300*time.Millisecond {
		t.Fatalf("cold list took %v", took)
	}
	if a := accts["slowplat"]; a.View.State != "loading" || !a.Refreshing || a.Status != nil {
		t.Fatalf("cold slowplat = %+v", a.View)
	}
	// The per-card endpoint joins the running probe (single flight).
	accts, _ = getAccounts(t, h, admin, "/api/admin/accounts/slowplat")
	if a := accts["slowplat"]; a.View.State != "logged_in" || a.CheckedAt == nil || a.Refreshing {
		t.Fatalf("card = %+v", a)
	}
	if n := slow.calls.Load(); n != 1 {
		t.Fatalf("AccountStatus called %d times, want 1", n)
	}
	// Warm: served from cache, fast, no new probe.
	accts, took = getAccounts(t, h, admin, "/api/admin/accounts")
	if took > 200*time.Millisecond || accts["slowplat"].View.State != "logged_in" || accts["slowplat"].Refreshing {
		t.Fatalf("warm list took %v: %+v", took, accts["slowplat"].View)
	}
	if n := slow.calls.Load(); n != 1 {
		t.Fatalf("warm list probed again (%d)", n)
	}
	// Stale cache: still served instantly, refresh starts in the background.
	h.now = h.now.Add(accountStatusMaxAge + time.Second)
	accts, took = getAccounts(t, h, admin, "/api/admin/accounts")
	if took > 200*time.Millisecond || accts["slowplat"].View.State != "logged_in" || !accts["slowplat"].Refreshing {
		t.Fatalf("stale list took %v: %+v", took, accts["slowplat"])
	}
}

func TestAccountStatusTimeoutAndLateResult(t *testing.T) {
	h := newHarness(t)
	h.srv.statusCache.timeout = 150 * time.Millisecond
	stuck := &slowStatusPlatform{fakePlatform: &fakePlatform{name: "stuck"}, delay: 500 * time.Millisecond, nick: "late"}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(stuck)
	admin := h.login(testAdminPassword)

	accts, took := getAccounts(t, h, admin, "/api/admin/accounts/stuck")
	if took > 400*time.Millisecond {
		t.Fatalf("timed-out card took %v", took)
	}
	if a := accts["stuck"]; a.View.State != "timeout" || a.View.Label != "检查超时" {
		t.Fatalf("stuck card = %+v", a.View)
	}
	// The late result replaces the timeout entry.
	time.Sleep(500 * time.Millisecond)
	accts, _ = getAccounts(t, h, admin, "/api/admin/accounts")
	if a := accts["stuck"]; a.View.State != "logged_in" || a.Status == nil || a.Status.Nickname != "late" {
		t.Fatalf("late result not cached: %+v", a.View)
	}
}

func TestAccountStatusForcedAfterChange(t *testing.T) {
	h := newHarness(t)
	slow := &slowStatusPlatform{fakePlatform: &fakePlatform{name: "slowplat"}, delay: 50 * time.Millisecond, nick: "before"}
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(slow)
	admin := h.login(testAdminPassword)
	getAccounts(t, h, admin, "/api/admin/accounts/slowplat")
	slow.mu.Lock()
	slow.nick = "after"
	slow.mu.Unlock()
	// buildAccount (used after import / QR success) always re-probes.
	if a := h.srv.buildAccount(context.Background(), "slowplat"); a.Status == nil || a.Status.Nickname != "after" {
		t.Fatalf("forced refresh = %+v", a.Status)
	}
	accts, _ := getAccounts(t, h, admin, "/api/admin/accounts")
	if accts["slowplat"].Status.Nickname != "after" {
		t.Fatal("cache not updated by forced refresh")
	}
}
