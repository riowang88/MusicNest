package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

const maxJSONBody = 1 << 20

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": apiError{Code: code, Message: message}})
}

// writeErrorWith adds extra top-level fields next to "error".
func writeErrorWith(w http.ResponseWriter, status int, code, message string, extra map[string]any) {
	body := map[string]any{"error": apiError{Code: code, Message: message}}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	return nil
}

// platformErrorStatus maps platform errors to the HTTP status and code in
// docs/api.md §2.
func platformErrorStatus(err error) (int, string) {
	var verr *platform.VerificationRequiredError
	switch {
	case errors.Is(err, platform.ErrNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, platform.ErrUnavailable):
		return http.StatusNotFound, "unavailable"
	case errors.Is(err, platform.ErrAuthRequired), errors.As(err, &verr):
		return http.StatusConflict, "platform_auth_required"
	case errors.Is(err, platform.ErrRateLimited):
		return http.StatusTooManyRequests, "platform_rate_limited"
	case errors.Is(err, platform.ErrInvalidQuality):
		return http.StatusConflict, "quality_unavailable"
	case errors.Is(err, platform.ErrUnsupported):
		return http.StatusConflict, "not_supported"
	default:
		return http.StatusBadGateway, "upstream_error"
	}
}

func writePlatformError(w http.ResponseWriter, err error) {
	status, code := platformErrorStatus(err)
	writeError(w, status, code, err.Error())
}
