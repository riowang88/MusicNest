package web

import (
	"errors"
	"net/http"

	"golang.org/x/crypto/bcrypt"
)

type passwordChangeRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// handleAdminPassword changes the admin password from the Web UI. The new
// bcrypt hash is written to the INI config; when AdminPasswordHash comes from
// an environment variable the INI value would be ignored, so the change is
// refused instead of silently not taking effect.
func (s *Server) handleAdminPassword(w http.ResponseWriter, r *http.Request) {
	var req passwordChangeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "body must be {\"current\": \"...\", \"new\": \"...\"}")
		return
	}
	if s.opts.EnvLocked("AdminPasswordHash") {
		writeError(w, http.StatusConflict, "setting_env_locked",
			"管理员密码由环境变量 "+envNameHint("AdminPasswordHash")+" 设置，网页修改不会生效。删掉该环境变量、把哈希写进配置文件的 AdminPasswordHash 后重启，才能在网页修改。")
		return
	}
	ip := s.clientIP(r)
	if wait := s.limiter.blockedFor(ip); wait > 0 {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many failed attempts; try again later")
		return
	}
	hash := s.cfgString("AdminPasswordHash")
	if hash == "" || req.Current == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Current)) != nil {
		s.limiter.fail(ip)
		s.audit(r, roleAdmin, "auth.password_change", "", map[string]any{"error": "wrong current password"}, false)
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "当前密码不正确")
		return
	}
	s.limiter.reset(ip)
	if req.New == req.Current {
		writeError(w, http.StatusBadRequest, "weak_password", "新密码不能和当前密码相同")
		return
	}
	newHash, err := HashPassword(req.New)
	if err != nil {
		if errors.Is(err, ErrPasswordEmpty) || errors.Is(err, ErrPasswordTooShort) || errors.Is(err, ErrPasswordTooLong) {
			writeError(w, http.StatusBadRequest, "weak_password", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "hash password")
		return
	}
	if err := s.opts.Config.SetGlobalKeys(map[string]string{"AdminPasswordHash": newHash}); err != nil {
		s.audit(r, roleAdmin, "auth.password_change", "", map[string]any{"error": err.Error()}, false)
		writeError(w, http.StatusInternalServerError, "internal", "persist password: "+err.Error())
		return
	}
	keep := ""
	if p := principalFrom(r.Context()); p != nil && p.Session != nil {
		keep = p.Session.ID
	}
	revoked, err := s.opts.Store.DeleteWebSessionsByRole(r.Context(), roleAdmin, keep)
	if err != nil {
		s.logError("revoke admin sessions failed", "error", err)
	}
	s.audit(r, roleAdmin, "auth.password_change", "", map[string]any{"revoked_sessions": revoked}, true)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked_sessions": revoked})
}
