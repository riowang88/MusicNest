package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/config"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

type sampleCookie struct{ name, value, domain string }

// samplesFor builds, for a platform spec, one cookie per required group, one
// optional cookie, an unrelated cookie on the platform domain and a cookie for
// a foreign domain (which formats with domains must drop).
func samplesFor(name string, spec cookieSpec) ([]sampleCookie, []string) {
	dom := "." + spec.Domains[0]
	var cs []sampleCookie
	var want []string
	for i, g := range spec.Required {
		cs = append(cs, sampleCookie{g[0], fmt.Sprintf("REQ%dVALUE_%s_0123456789", i, name), dom})
		want = append(want, g[0])
	}
	if len(spec.Optional) > 0 {
		cs = append(cs, sampleCookie{spec.Optional[0], "OPTVALUE_" + name + "_abcdef", dom})
		want = append(want, spec.Optional[0])
	}
	cs = append(cs, sampleCookie{"some_tracker", "TRACKERVALUE", dom})
	cs = append(cs, sampleCookie{"FOREIGN", "FOREIGNVALUE", ".example.org"})
	return cs, want
}

func renderHeader(cs []sampleCookie) string {
	var parts []string
	for _, c := range cs {
		if c.domain != ".example.org" { // a header only holds one site's cookies
			parts = append(parts, c.name+"="+c.value)
		}
	}
	return "Cookie: " + strings.Join(parts, "; ")
}

func renderCurl(host string, cs []sampleCookie) string {
	h := strings.TrimPrefix(renderHeader(cs), "Cookie: ")
	return "curl 'https://" + host + "/api/x?a=1' \\\n  -H 'accept: application/json' \\\n  -H 'cookie: " + h + "' \\\n  -H 'user-agent: Mozilla/5.0' \\\n  --compressed"
}

func renderCurlCmd(host string, cs []sampleCookie) string {
	h := strings.TrimPrefix(renderHeader(cs), "Cookie: ")
	return `curl ^"https://` + host + `/api/x?a=1^&b=2^" ^` + "\r\n" + `  -H ^"cookie: ` + h + `^" ^` + "\r\n" + `  --compressed`
}

func renderJSON(cs []sampleCookie) string {
	type jc struct {
		Domain   string `json:"domain"`
		Name     string `json:"name"`
		Value    string `json:"value"`
		Path     string `json:"path"`
		HTTPOnly bool   `json:"httpOnly"`
	}
	out := []jc{}
	for _, c := range cs {
		out = append(out, jc{c.domain, c.name, c.value, "/", true})
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b)
}

func renderNetscape(cs []sampleCookie) string {
	lines := []string{"# Netscape HTTP Cookie File", "# This is a generated file!  Do not edit.", ""}
	for i, c := range cs {
		prefix := ""
		if i == 0 {
			prefix = "#HttpOnly_"
		}
		lines = append(lines, strings.Join([]string{prefix + c.domain, "TRUE", "/", "TRUE", "1798000000", c.name, c.value}, "\t"))
	}
	return strings.Join(lines, "\n")
}

func TestCookieParserAllFormatsPerPlatform(t *testing.T) {
	for name, spec := range cookieSpecs {
		cs, want := samplesFor(name, spec)
		host := "www." + spec.Domains[0]
		inputs := map[string]struct {
			text, format string
			domains      bool
		}{
			"header":    {renderHeader(cs), cookieFormatHeader, false},
			"curl-bash": {renderCurl(host, cs), cookieFormatCurl, false},
			"curl-cmd":  {renderCurlCmd(host, cs), cookieFormatCurl, false},
			"json":      {renderJSON(cs), cookieFormatJSON, true},
			"netscape":  {renderNetscape(cs), cookieFormatNetscape, true},
		}
		for label, in := range inputs {
			t.Run(name+"/"+label, func(t *testing.T) {
				a := analyzeCookieInput(name, in.text)
				if a.Format != in.format {
					t.Fatalf("format = %s, want %s", a.Format, in.format)
				}
				if !a.OK || len(a.Missing) != 0 {
					t.Fatalf("not ok: missing=%v recognized=%v", a.Missing, a.Recognized)
				}
				for _, n := range want {
					if !slices.Contains(a.Recognized, n) {
						t.Fatalf("%s not recognized: %v", n, a.Recognized)
					}
				}
				if !slices.Contains(a.Others, "some_tracker") {
					t.Fatalf("others = %v", a.Others)
				}
				if in.domains && (a.Ignored != 1 || slices.Contains(a.Others, "FOREIGN")) {
					t.Fatalf("foreign-domain cookie not dropped: ignored=%d others=%v", a.Ignored, a.Others)
				}
				// The analysis the browser sees holds names only.
				b, _ := json.Marshal(a)
				if strings.Contains(string(b), "VALUE") {
					t.Fatalf("analysis leaks a value: %s", b)
				}
				// What the plugin receives.
				first := cs[0].value
				if spec.ValueOnly {
					if a.normalized != first {
						t.Fatalf("value-only normalized = %q", a.normalized)
					}
					return
				}
				for _, c := range cs[:len(want)] {
					if !strings.Contains(a.normalized, c.name+"="+c.value) {
						t.Fatalf("normalized %q lacks %s", a.normalized, c.name)
					}
				}
				if strings.Contains(a.normalized, "FOREIGN") {
					t.Fatalf("normalized keeps foreign cookie: %q", a.normalized)
				}
			})
		}
	}
}

func TestCookieParserMissingAndRaw(t *testing.T) {
	a := analyzeCookieInput("netease", "NMTID=abc; __csrf=def")
	if a.OK || !slices.Equal(a.Missing, []string{"MUSIC_U"}) || !slices.Contains(a.Recognized, "__csrf") {
		t.Fatalf("netease missing: %+v", a)
	}
	a = analyzeCookieInput("qqmusic", "uin=o012345; foo=bar")
	if a.OK || len(a.Missing) != 1 || !strings.Contains(a.Missing[0], "qqmusic_key") {
		t.Fatalf("qqmusic missing: %+v", a)
	}
	a = analyzeCookieInput("qqmusic", "uin=o012345; qm_keyst=Q_H_L_abc")
	if !a.OK {
		t.Fatalf("qm_keyst alternative not accepted: %+v", a)
	}
	// Bare Apple token.
	a = analyzeCookieInput("applemusic", "  AhMk0123456789TOKEN  ")
	if !a.OK || a.Format != cookieFormatRaw || a.normalized != "AhMk0123456789TOKEN" {
		t.Fatalf("apple raw: %+v %q", a, a.normalized)
	}
	// Bare garbage for a cookie platform.
	a = analyzeCookieInput("bilibili", "hello world")
	if a.OK || len(a.Missing) != 3 {
		t.Fatalf("bilibili garbage: %+v", a)
	}
	// Unknown platforms keep the legacy pass-through.
	a = analyzeCookieInput("fakedirect", "MUSIC_U=x; a=b")
	if !a.OK || a.normalized != "MUSIC_U=x; a=b" {
		t.Fatalf("passthrough: %+v %q", a, a.normalized)
	}
	// A block of request headers copied from DevTools.
	a = analyzeCookieInput("netease", "accept: */*\nCookie: MUSIC_U=abcdef; __csrf=x\nuser-agent: y")
	if !a.OK || a.Format != cookieFormatHeader {
		t.Fatalf("header block: %+v", a)
	}
}

func TestCookieParseEndpointAndSmartImport(t *testing.T) {
	h := newHarness(t)
	bili := &fakeAccountPlatform{fakePlatform: &fakePlatform{name: "bilibili"}, cfg: h.cfg}
	h.cfg.mu.Lock()
	h.cfg.plugins["bilibili"] = config.PluginConfig{}
	h.cfg.mu.Unlock()
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(bili)
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}
	curl := renderCurl("api.bilibili.com", []sampleCookie{{"SESSDATA", "SESSVALUE123456", ""}, {"bili_jct", "JCTVALUE123456", ""}, {"DedeUserID", "42", ""}, {"buvid3", "BUVIDVALUE", ""}})

	// Listener key and missing CSRF are rejected.
	expectStatus(t, h.do("POST", "/api/admin/accounts/bilibili/cookie/parse", map[string]string{"cookie": curl}, map[string]string{"X-API-Key": testAPIKey}, nil), http.StatusForbidden, "forbidden")
	expectStatus(t, h.do("POST", "/api/admin/accounts/bilibili/cookie/parse", map[string]string{"cookie": curl}, nil, admin), http.StatusForbidden, "csrf_failed")

	body := expectStatus(t, h.do("POST", "/api/admin/accounts/bilibili/cookie/parse", map[string]string{"cookie": curl}, hdr, admin), http.StatusOK, "")
	if strings.Contains(body, "VALUE") || !strings.Contains(body, `"ok":true`) || !strings.Contains(body, `"SESSDATA"`) || !strings.Contains(body, `"format":"curl"`) {
		t.Fatalf("parse response: %s", body)
	}
	// Incomplete paste: 400 with the missing names, plugin untouched.
	body = expectStatus(t, h.do("POST", "/api/admin/accounts/bilibili/cookie", map[string]string{"cookie": "SESSDATA=SESSVALUE123456"}, hdr, admin), http.StatusBadRequest, "bad_request")
	if !strings.Contains(body, "bili_jct") || strings.Contains(body, "SESSVALUE") || bili.imported != "" {
		t.Fatalf("incomplete import: %s (plugin got %q)", body, bili.imported)
	}
	// Full cURL: the plugin receives a clean cookie string.
	body = expectStatus(t, h.do("POST", "/api/admin/accounts/bilibili/cookie", map[string]string{"cookie": curl}, hdr, admin), http.StatusOK, "")
	if bili.imported != "SESSDATA=SESSVALUE123456; bili_jct=JCTVALUE123456; DedeUserID=42; buvid3=BUVIDVALUE" {
		t.Fatalf("plugin got %q", bili.imported)
	}
	if strings.Contains(body, "SESSVALUE") || strings.Contains(body, "JCTVALUE") {
		t.Fatalf("import response leaks a value: %s", body)
	}
	// Accounts list carries the guide.
	body = expectStatus(t, h.do("GET", "/api/admin/accounts", nil, nil, admin), http.StatusOK, "")
	if !strings.Contains(body, `"login_url":"https://www.bilibili.com/"`) {
		t.Fatalf("no cookie guide: %s", body)
	}
}

func TestCookieParserSodaWrongDomain(t *testing.T) {
	partner := []sampleCookie{{"sessionid", "PARTNERSESSIONVALUE", ".qishui.com"}, {"sid_tt", "PARTNERSIDVALUE", ".qishui.com"}, {"passport_csrf_token", "CSRFVALUE", ".qishui.com"}}
	for label, text := range map[string]string{
		"json":     renderJSON(partner),
		"netscape": renderNetscape(partner),
		"curl":     renderCurl("partner.qishui.com", partner),
	} {
		a := analyzeCookieInput("soda", text)
		if a.OK || len(a.Missing) == 0 || len(a.Warnings) == 0 || !strings.Contains(a.Warnings[0], "www.douyin.com") || !slices.Contains(a.IgnoredDomains, "qishui.com") && !slices.Contains(a.IgnoredDomains, "partner.qishui.com") {
			t.Fatalf("%s: partner cookies not rejected with a hint: %+v", label, a)
		}
		if b, _ := json.Marshal(a); strings.Contains(string(b), "VALUE") {
			t.Fatalf("%s: analysis leaks a value: %s", label, b)
		}
	}
	// douyin.com cookies plus stray qishui.com ones: accepted, with a warning.
	mixed := append([]sampleCookie{{"sessionid", "DOUYINSESSION", ".douyin.com"}}, partner...)
	a := analyzeCookieInput("soda", renderJSON(mixed))
	if !a.OK || len(a.Warnings) != 1 || strings.Contains(a.normalized, "PARTNER") || !strings.Contains(a.normalized, "sessionid=DOUYINSESSION") {
		t.Fatalf("mixed: %+v %q", a, a.normalized)
	}
	// cURL from www.douyin.com is clean.
	a = analyzeCookieInput("soda", renderCurl("www.douyin.com", []sampleCookie{{"sessionid", "DOUYINSESSION", ""}, {"ttwid", "TTWID", ""}}))
	if !a.OK || len(a.Warnings) != 0 {
		t.Fatalf("www.douyin.com curl: %+v", a)
	}
	// music.douyin.com is the partner back office: accepted (same cookie
	// domain) but warned.
	a = analyzeCookieInput("soda", renderCurl("music.douyin.com", []sampleCookie{{"sessionid", "DOUYINSESSION", ""}}))
	if !a.OK || len(a.Warnings) != 1 || !strings.Contains(a.Warnings[0], "合作平台") {
		t.Fatalf("music.douyin.com curl: %+v", a)
	}
}

func TestSmartImportYouTubeMusicAndSpotify(t *testing.T) {
	h := newHarness(t)
	ytm := &fakeAccountPlatform{fakePlatform: &fakePlatform{name: "youtubemusic"}, cfg: h.cfg}
	sp := &fakeAccountPlatform{fakePlatform: &fakePlatform{name: "spotify"}, cfg: h.cfg}
	h.cfg.mu.Lock()
	h.cfg.plugins["youtubemusic"] = config.PluginConfig{}
	h.cfg.plugins["spotify"] = config.PluginConfig{}
	h.cfg.mu.Unlock()
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(ytm)
	h.srv.opts.Platforms.(*platform.DefaultManager).Register(sp)
	admin := h.login(testAdminPassword)
	hdr := map[string]string{csrfHeader: admin.csrf}

	// Cookie-Editor export from music.youtube.com, with a google.com cookie mixed in.
	export := renderJSON([]sampleCookie{{"SID", "SIDVALUE", ".youtube.com"}, {"SAPISID", "SAPISIDVALUE", ".youtube.com"}, {"LOGIN_INFO", "LIVALUE", ".youtube.com"}, {"NID", "GOOGLEVALUE", ".google.com"}})
	body := expectStatus(t, h.do("POST", "/api/admin/accounts/youtubemusic/cookie", map[string]string{"cookie": export}, hdr, admin), http.StatusOK, "")
	if ytm.imported != "SID=SIDVALUE; SAPISID=SAPISIDVALUE; LOGIN_INFO=LIVALUE" || strings.Contains(body, "VALUE") {
		t.Fatalf("ytm plugin got %q; body %s", ytm.imported, body)
	}
	// Missing SAPISID is refused with the name.
	body = expectStatus(t, h.do("POST", "/api/admin/accounts/youtubemusic/cookie", map[string]string{"cookie": "SID=x"}, hdr, admin), http.StatusBadRequest, "bad_request")
	if !strings.Contains(body, "SAPISID") {
		t.Fatalf("missing names not reported: %s", body)
	}
	// Spotify gets only the sp_dc value, from a cURL or a bare value.
	curl := renderCurl("open.spotify.com", []sampleCookie{{"sp_t", "SPT", ""}, {"sp_dc", "AQSPDC0123456789", ""}})
	expectStatus(t, h.do("POST", "/api/admin/accounts/spotify/cookie", map[string]string{"cookie": curl}, hdr, admin), http.StatusOK, "")
	if sp.imported != "AQSPDC0123456789" {
		t.Fatalf("spotify plugin got %q", sp.imported)
	}
	expectStatus(t, h.do("POST", "/api/admin/accounts/spotify/cookie", map[string]string{"cookie": "AQBAREVALUE987654"}, hdr, admin), http.StatusOK, "")
	if sp.imported != "AQBAREVALUE987654" {
		t.Fatalf("spotify bare value: %q", sp.imported)
	}
}
