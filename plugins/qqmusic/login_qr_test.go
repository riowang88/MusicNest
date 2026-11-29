package qqmusic

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type qqRewrite struct{ target *url.URL }

func (rt qqRewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = rt.target.Scheme, rt.target.Host
	return http.DefaultTransport.RoundTrip(r2)
}

func fakeQQ(t *testing.T, polls ...string) (*Client, *map[string]string) {
	t.Helper()
	var mu sync.Mutex
	i := 0
	persisted := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ptqrshow":
			http.SetCookie(w, &http.Cookie{Name: "qrsig", Value: "QRSIGVALUE", Path: "/", Domain: "ptlogin2.qq.com"})
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfakepng"))
		case "/ptqrlogin":
			if r.URL.Query().Get("ptqrtoken") != strconv.FormatInt(hash33("QRSIGVALUE"), 10) {
				t.Errorf("bad ptqrtoken %q", r.URL.Query().Get("ptqrtoken"))
			}
			if ck, _ := r.Cookie("qrsig"); ck == nil || ck.Value != "QRSIGVALUE" {
				t.Errorf("qrsig cookie not sent")
			}
			mu.Lock()
			code := polls[min(i, len(polls)-1)]
			i++
			mu.Unlock()
			jump := ""
			if code == "0" {
				jump = "https://ssl.ptlogin2.graph.qq.com/check_sig?pttype=1&uin=10001&ptsigx=SIGX"
			}
			_, _ = w.Write([]byte("ptuiCB('" + code + "','0','" + jump + "','0','msg', 'nick')"))
		case "/check_sig":
			http.SetCookie(w, &http.Cookie{Name: "p_skey", Value: "PSKEYVALUE", Path: "/", Domain: "graph.qq.com"})
			w.Header().Set("Location", "https://graph.qq.com/oauth2.0/login_jump")
			w.WriteHeader(http.StatusFound)
		case "/oauth2.0/authorize":
			_ = r.ParseForm()
			if r.Form.Get("g_tk") != strconv.FormatInt(gtk("PSKEYVALUE"), 10) || r.Form.Get("client_id") != qqMusicOAuthAID {
				t.Errorf("bad authorize form: %v", r.Form)
			}
			if ck, _ := r.Cookie("p_skey"); ck == nil {
				t.Errorf("p_skey not sent to authorize")
			}
			w.Header().Set("Location", "https://y.qq.com/portal/wx_redirect.html?login_type=1&code=OAUTHCODE&state=state")
			w.WriteHeader(http.StatusFound)
		case "/cgi-bin/musicu.fcg":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"code":"OAUTHCODE"`) || !strings.Contains(string(b), "QQConnectLogin.LoginServer") {
				t.Errorf("bad musicu body: %s", b)
			}
			_, _ = w.Write([]byte(`{"code":0,"req":{"code":0,"data":{"musicid":10001,"str_musicid":"10001","musickey":"Q_H_L_MUSICKEY","musickeyCreateTime":1764400000,"refresh_token":"REFRESH","access_token":"ACCESS","openid":"OPENID","unionid":"UNION","encryptUin":"EUIN"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	c := NewClient("", 10*time.Second, nil, false, 0, func(m map[string]string) error {
		mu.Lock()
		defer mu.Unlock()
		for k, v := range m {
			persisted[k] = v
		}
		return nil
	})
	c.httpClient = &http.Client{Transport: qqRewrite{u}, Timeout: 10 * time.Second}
	return c, &persisted
}

func runQQQR(t *testing.T, c *Client) []platform.QRLoginUpdate {
	t.Helper()
	p := NewPlatform(c)
	s, err := p.StartQRLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Image.PNG) == 0 || s.CancelID == "" {
		t.Fatalf("bad session: %+v", s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ups []platform.QRLoginUpdate
	s.Poll(ctx, func(u platform.QRLoginUpdate, err error) {
		if err != nil {
			t.Fatalf("poll error: %v", err)
		}
		ups = append(ups, u)
	})
	return ups
}

func TestQQMusicQRLoginFullFlow(t *testing.T) {
	c, persisted := fakeQQ(t, "66", "67", "0")
	ups := runQQQR(t, c)
	var states []string
	for _, u := range ups {
		states = append(states, u.State)
	}
	if strings.Join(states, ",") != "pending,scanned,success" {
		t.Fatalf("states = %v", states)
	}
	if last := ups[len(ups)-1]; last.Status == nil || !last.Status.LoggedIn || last.Status.UserID != "10001" {
		t.Fatalf("status after success: %+v", last.Status)
	}
	ck := parseCookie(c.Cookie())
	if ck["uin"] != "10001" || ck["qqmusic_key"] != "Q_H_L_MUSICKEY" || ck["psrf_qqrefresh_token"] != "REFRESH" || ck["psrf_musickey_createtime"] != "1764400000" {
		t.Fatalf("cookie = %v", ck)
	}
	if !strings.Contains((*persisted)["cookie"], "qqmusic_key=Q_H_L_MUSICKEY") {
		t.Fatalf("cookie not persisted: %v", *persisted)
	}
}

func TestQQMusicQRLoginExpiredAndRefused(t *testing.T) {
	c, _ := fakeQQ(t, "66", "65")
	ups := runQQQR(t, c)
	if last := ups[len(ups)-1]; last.State != "expired" || !last.Final {
		t.Fatalf("ups = %+v", ups)
	}
	c, _ = fakeQQ(t, "68")
	ups = runQQQR(t, c)
	if len(ups) != 1 || ups[0].State != "failed" {
		t.Fatalf("ups = %+v", ups)
	}
}

func TestQQMusicQRCancel(t *testing.T) {
	c, _ := fakeQQ(t, "66")
	p := NewPlatform(c)
	s, err := p.StartQRLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan platform.QRLoginUpdate, 4)
	go s.Poll(context.Background(), func(u platform.QRLoginUpdate, err error) { done <- u })
	time.Sleep(100 * time.Millisecond)
	if err := p.CancelQRLogin(context.Background(), s.CancelID); err != nil {
		t.Fatal(err)
	}
	for u := range done {
		if u.State == "cancelled" {
			return
		}
	}
}

func TestHash33AndGTK(t *testing.T) {
	// Same formulas evaluated independently in Python:
	// e += (e<<5)+ord(c) & 2147483647 (e0=0) / h0=5381 & 0x7fffffff.
	if hash33("abc") != 108966 {
		t.Fatalf("hash33(abc) = %d", hash33("abc"))
	}
	if gtk("abc") != 193485963 {
		t.Fatalf("gtk(abc) = %d", gtk("abc"))
	}
}
