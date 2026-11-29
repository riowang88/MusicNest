package web

import (
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxUpstreamMessage bounds platform-provided text echoed to the client.
const maxUpstreamMessage = 300

var (
	htmlTitlePattern   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	htmlDropPattern    = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>`)
	htmlTagPattern     = regexp.MustCompile(`(?s)<[a-zA-Z!/][^>]*>`)
	htmlLookingPattern = regexp.MustCompile(`(?i)<!doctype|<html|<body|<div|<head|<script|<p[ >]|<br`)
	spacePattern       = regexp.MustCompile(`\s+`)
)

// sanitizeUpstreamText makes platform messages safe and readable to show:
// an HTML error page (e.g. a CDN or captcha page returned by a cookie check)
// becomes "<title>: <visible text>" with tags removed, whitespace is
// collapsed, and the result is cut to maxUpstreamMessage runes.
func sanitizeUpstreamText(text string) string {
	if text == "" {
		return text
	}
	if htmlLookingPattern.MatchString(text) {
		title := ""
		if m := htmlTitlePattern.FindStringSubmatch(text); m != nil {
			title = strings.TrimSpace(html.UnescapeString(htmlTagPattern.ReplaceAllString(m[1], " ")))
		}
		body := htmlDropPattern.ReplaceAllString(text, " ")
		body = html.UnescapeString(htmlTagPattern.ReplaceAllString(body, " "))
		body = strings.TrimSpace(spacePattern.ReplaceAllString(body, " "))
		switch {
		case title != "" && body != "" && !strings.HasPrefix(body, title):
			text = title + ": " + body
		case title != "" && body == "":
			text = title
		default:
			text = body
		}
		if text == "" {
			text = "upstream returned an HTML page"
		}
	}
	text = strings.TrimSpace(spacePattern.ReplaceAllString(text, " "))
	if utf8.RuneCountInString(text) > maxUpstreamMessage {
		r := []rune(text)
		text = string(r[:maxUpstreamMessage]) + "…"
	}
	return text
}
