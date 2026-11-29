package netease

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// NetEase top-level response codes that mean "the request was refused" rather
// than "here is your data". Successful eapi responses carry code 200.
const (
	neteaseCodeOK = 200
	// neteaseCodeNeedLogin is returned by endpoints that require MUSIC_U.
	neteaseCodeNeedLogin = 301
	// neteaseCodeRiskControl (-462) is the anti-abuse gate: the response body is
	// a captcha challenge ({"data":{"verifyType":..,"verifyUrl":..}}) instead of
	// the payload. It is keyed on the egress IP (datacenter / overseas / proxy
	// IPs and bursts of anonymous calls trip it), not on the request format.
	neteaseCodeRiskControl = -462
	// neteaseCodeCheat (-460) is the older form of the same gate.
	neteaseCodeCheat = -460
)

// APIError is a non-200 top-level NetEase response. It unwraps to the matching
// platform sentinel so callers (web API, Telegram handlers, platform manager)
// can classify it with errors.Is.
type APIError struct {
	Code       int
	Message    string
	VerifyType int
}

func (e *APIError) Error() string {
	switch e.Code {
	case neteaseCodeRiskControl, neteaseCodeCheat:
		return fmt.Sprintf("netease api code %d: blocked by risk control (verifyType=%d); "+
			"this egress IP is flagged (proxy/datacenter/overseas or too many anonymous requests) - "+
			"use a mainland residential network or configure MUSIC_U", e.Code, e.VerifyType)
	case neteaseCodeNeedLogin:
		return fmt.Sprintf("netease api code %d: login required (configure MUSIC_U)", e.Code)
	}
	if e.Message != "" {
		return fmt.Sprintf("netease api code %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("netease api code %d", e.Code)
}

func (e *APIError) Unwrap() error {
	switch e.Code {
	case neteaseCodeRiskControl, neteaseCodeCheat:
		return platform.ErrRateLimited
	case neteaseCodeNeedLogin:
		return platform.ErrAuthRequired
	}
	return nil
}

// isNonRetryableAPIError reports errors that another immediate attempt cannot
// fix. Retrying a risk-control rejection only deepens the block.
func isNonRetryableAPIError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Code {
	case neteaseCodeRiskControl, neteaseCodeCheat, neteaseCodeNeedLogin:
		return true
	}
	return false
}

// parseAPIError inspects a raw response body and returns an *APIError when the
// top-level code is present and not 200. Bodies without a numeric code (or
// that are not JSON objects) are left to the typed decoder.
func parseAPIError(body string) *APIError {
	var envelope struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Msg     string          `json:"msg"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil || envelope.Code == nil {
		return nil
	}
	code := *envelope.Code
	if code == neteaseCodeOK || code == 0 {
		return nil
	}
	apiErr := &APIError{Code: code, Message: strings.TrimSpace(envelope.Message)}
	if apiErr.Message == "" {
		apiErr.Message = strings.TrimSpace(envelope.Msg)
	}
	if len(envelope.Data) > 0 && envelope.Data[0] == '{' {
		var challenge struct {
			VerifyType int    `json:"verifyType"`
			BlockText  string `json:"blockText"`
		}
		if json.Unmarshal(envelope.Data, &challenge) == nil {
			apiErr.VerifyType = challenge.VerifyType
			if apiErr.Message == "" {
				apiErr.Message = strings.TrimSpace(challenge.BlockText)
			}
		}
	}
	return apiErr
}

// normalizeMusicU returns the MUSIC_U value to use, or "" when the configured
// value is empty or still the template placeholder (e.g. YOUR_MUSIC_U_COOKIE
// from config_example.ini). Sending a placeholder as a real cookie makes every
// call look like an invalid session instead of an anonymous one.
func normalizeMusicU(raw string) string {
	v := strings.TrimSpace(raw)
	v = strings.Trim(v, "`\"'")
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	upper := strings.ToUpper(v)
	if strings.HasPrefix(upper, "YOUR_") || strings.HasPrefix(upper, "<") || upper == "CHANGEME" || upper == "NONE" {
		return ""
	}
	return v
}
