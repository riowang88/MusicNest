package platform

import (
	"context"
	"strings"
)

// ToplistCollectionPrefix marks a chart (toplist) ID in the playlist ID
// namespace: GetPlaylist(ctx, "top:<id>") returns the chart's tracks, paged
// with WithPlaylistOffset / WithPlaylistLimit like any playlist.
const ToplistCollectionPrefix = "top:"

// EncodeToplistCollectionID returns the GetPlaylist ID of a chart.
func EncodeToplistCollectionID(chartID string) string {
	chartID = strings.TrimSpace(chartID)
	if chartID == "" {
		return ""
	}
	return ToplistCollectionPrefix + chartID
}

// ParseToplistCollectionID reports whether rawID names a chart and returns
// the platform's chart ID.
func ParseToplistCollectionID(rawID string) (isToplist bool, id string) {
	rawID = strings.TrimSpace(rawID)
	if strings.HasPrefix(rawID, ToplistCollectionPrefix) {
		return true, strings.TrimSpace(strings.TrimPrefix(rawID, ToplistCollectionPrefix))
	}
	return false, rawID
}

// ToplistProvider is implemented by platforms that publish charts.
type ToplistProvider interface {
	// ListToplists returns the platform's charts in its own grouping.
	ListToplists(ctx context.Context) ([]ToplistGroup, error)
}

// ToplistGroup is a platform-defined section of charts ("官方榜", "全球榜"…).
type ToplistGroup struct {
	Name   string    `json:"name"`
	Charts []Toplist `json:"charts"`
}

// Toplist describes one chart. Top holds the first few entries when the
// platform's chart list includes them, so a chart card needs no extra call.
type Toplist struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	Intro      string         `json:"intro,omitempty"`
	Updated    string         `json:"updated,omitempty"`
	CoverURL   string         `json:"cover_url,omitempty"`
	TrackCount int            `json:"track_count,omitempty"`
	URL        string         `json:"url,omitempty"`
	Top        []ToplistEntry `json:"top,omitempty"`
}

// ToplistEntry is a chart position shown on a chart card.
type ToplistEntry struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
}
