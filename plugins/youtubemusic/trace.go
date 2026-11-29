package youtubemusic

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// slowCallThreshold: calls slower than this (or failing) are logged at Info
// with their phase breakdown; others at Debug.
const slowCallThreshold = 2 * time.Second

// callTrace records how far an HTTP call got, so a hang can be attributed to
// DNS, TCP connect, TLS handshake or waiting for the response.
type callTrace struct {
	mu                         sync.Mutex
	start                      time.Time
	phase                      string
	addr                       string
	dns, connect, tls, ttfb    time.Duration
	dnsAt, connectAt, tlsAt    time.Time
	reused, viaProxy, gotFirst bool
}

func newCallTrace() *callTrace { return &callTrace{start: time.Now(), phase: "排队/建连"} }

func (t *callTrace) set(fn func()) {
	t.mu.Lock()
	fn()
	t.mu.Unlock()
}

func (t *callTrace) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GetConn:  func(hostPort string) { t.set(func() { t.phase = "获取连接" }) },
		GotConn:  func(i httptrace.GotConnInfo) { t.set(func() { t.reused = i.Reused; t.phase = "发送请求" }) },
		DNSStart: func(httptrace.DNSStartInfo) { t.set(func() { t.phase = "DNS 解析"; t.dnsAt = time.Now() }) },
		DNSDone:  func(httptrace.DNSDoneInfo) { t.set(func() { t.dns = time.Since(t.dnsAt) }) },
		ConnectStart: func(_, addr string) {
			t.set(func() { t.phase = "TCP 连接"; t.addr = addr; t.connectAt = time.Now() })
		},
		ConnectDone: func(_, addr string, _ error) { t.set(func() { t.connect = time.Since(t.connectAt) }) },
		TLSHandshakeStart: func() {
			t.set(func() { t.phase = "TLS 握手"; t.tlsAt = time.Now() })
		},
		TLSHandshakeDone:     func(tls.ConnectionState, error) { t.set(func() { t.tls = time.Since(t.tlsAt) }) },
		WroteRequest:         func(httptrace.WroteRequestInfo) { t.set(func() { t.phase = "等待响应" }) },
		GotFirstResponseByte: func() { t.set(func() { t.ttfb = time.Since(t.start); t.gotFirst = true; t.phase = "读取响应" }) },
	}
}

func (t *callTrace) summary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := fmt.Sprintf("total=%s dns=%s connect=%s tls=%s ttfb=%s", time.Since(t.start).Round(time.Millisecond), t.dns.Round(time.Millisecond), t.connect.Round(time.Millisecond), t.tls.Round(time.Millisecond), t.ttfb.Round(time.Millisecond))
	if t.addr != "" {
		s += " remote=" + t.addr
	}
	if t.reused {
		s += " reused"
	}
	return s
}

func (t *callTrace) stuckAt() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.addr != "" {
		return fmt.Sprintf("%s（远端 %s）", t.phase, t.addr)
	}
	return t.phase
}

// do sends req with phase tracing and logs the call. On failure the error
// names the phase the call was stuck in.
func (c *Client) do(req *http.Request, name string) (*http.Response, error) {
	tr := newCallTrace()
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), tr.clientTrace()))
	resp, err := c.client().Do(req)
	elapsed := time.Since(tr.start)
	if c.logger != nil {
		args := []any{"call", name, "trace", tr.summary()}
		switch {
		case err != nil:
			c.logger.Info("youtubemusic http call failed", append(args, "stuck_at", tr.stuckAt(), "error", err.Error())...)
		case elapsed > slowCallThreshold:
			c.logger.Info("youtubemusic http call slow", append(args, "status", resp.StatusCode)...)
		default:
			c.logger.Debug("youtubemusic http call", append(args, "status", resp.StatusCode)...)
		}
	}
	if err != nil {
		return nil, &callError{err: err, phase: tr.stuckAt(), elapsed: elapsed}
	}
	return resp, nil
}

// callError keeps the original error (errors.Is works) and adds where the
// call was stuck.
type callError struct {
	err     error
	phase   string
	elapsed time.Duration
}

func (e *callError) Error() string {
	return fmt.Sprintf("%v（卡在 %s，%s）", e.err, e.phase, e.elapsed.Round(100*time.Millisecond))
}
func (e *callError) Unwrap() error { return e.err }

// withTimeout bounds a single best-effort call.
func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}
