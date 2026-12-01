package qqmusic

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// QQ Music charts come from musicu.fcg's musicToplist.ToplistInfoServer:
// GetAll lists every chart (with its top 3), GetDetail pages one chart's
// songs. Both answer anonymously.

const toplistMenuTTL = 6 * time.Hour

// toplistMaxPage is the largest page GetDetail is asked for.
const toplistMaxPage = 100

var (
	toplistMenuMu    sync.Mutex
	toplistMenuCache = map[*Client]toplistMenuEntry{}
	introTagPattern  = regexp.MustCompile(`<[^>]+>`)
)

type toplistMenuEntry struct {
	groups []platform.ToplistGroup
	at     time.Time
}

type toplistWire struct {
	TopID      int    `json:"topId"`
	Title      string `json:"title"`
	Intro      string `json:"intro"`
	Period     string `json:"period"`
	UpdateTime string `json:"updateTime"`
	TotalNum   int    `json:"totalNum"`
	HeadPicURL string `json:"headPicUrl"`
	FrontPic   string `json:"frontPicUrl"`
	Song       []struct {
		Rank       int    `json:"rank"`
		Title      string `json:"title"`
		SingerName string `json:"singerName"`
	} `json:"song"`
}

func toplistRequest(method string, param map[string]any) map[string]any {
	return map[string]any{
		"comm": map[string]any{"ct": 24, "cv": 0},
		"req":  map[string]any{"module": "musicToplist.ToplistInfoServer", "method": method, "param": param},
	}
}

func buildToplistURL(id string) string { return "https://y.qq.com/n/ryqq/toplist/" + id }

// cleanIntro turns the HTML-ish chart intro into plain text.
func cleanIntro(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = introTagPattern.ReplaceAllString(s, "")
	return strings.TrimSpace(html.UnescapeString(s))
}

func httpsURL(u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, "http://") {
		return "https://" + strings.TrimPrefix(u, "http://")
	}
	return u
}

func (t toplistWire) toToplist() platform.Toplist {
	id := strconv.Itoa(t.TopID)
	out := platform.Toplist{
		ID:         id,
		Title:      strings.TrimSpace(t.Title),
		Intro:      cleanIntro(t.Intro),
		Updated:    strings.TrimSpace(t.UpdateTime),
		CoverURL:   httpsURL(t.FrontPic),
		TrackCount: t.TotalNum,
		URL:        buildToplistURL(id),
	}
	if out.Updated == "" {
		out.Updated = strings.TrimSpace(t.Period)
	}
	if out.CoverURL == "" {
		out.CoverURL = httpsURL(t.HeadPicURL)
	}
	for _, s := range t.Song {
		if len(out.Top) >= 3 {
			break
		}
		out.Top = append(out.Top, platform.ToplistEntry{Title: strings.TrimSpace(s.Title), Artist: strings.TrimSpace(s.SingerName)})
	}
	return out
}

// ListToplists returns QQ Music's charts, cached for toplistMenuTTL.
func (c *Client) ListToplists(ctx context.Context) ([]platform.ToplistGroup, error) {
	if c == nil {
		return nil, platform.NewUnavailableError("qqmusic", "toplist", "menu")
	}
	toplistMenuMu.Lock()
	if e, ok := toplistMenuCache[c]; ok && time.Since(e.at) < toplistMenuTTL {
		toplistMenuMu.Unlock()
		return e.groups, nil
	}
	toplistMenuMu.Unlock()

	body, err := c.postJSON(ctx, musicuEndpoint+"?format=json&inCharset=utf8&outCharset=utf8", toplistRequest("GetAll", map[string]any{}))
	if err != nil {
		return nil, err
	}
	groups, err := parseToplistMenu(body)
	if err != nil {
		return nil, err
	}
	toplistMenuMu.Lock()
	toplistMenuCache[c] = toplistMenuEntry{groups: groups, at: time.Now()}
	toplistMenuMu.Unlock()
	return groups, nil
}

func parseToplistMenu(body []byte) ([]platform.ToplistGroup, error) {
	var resp struct {
		Code int `json:"code"`
		Req  struct {
			Code int `json:"code"`
			Data struct {
				Group []struct {
					GroupName string        `json:"groupName"`
					Toplist   []toplistWire `json:"toplist"`
				} `json:"group"`
			} `json:"data"`
		} `json:"req"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("qqmusic: decode toplist menu: %w", err)
	}
	if resp.Code != 0 || resp.Req.Code != 0 {
		return nil, platform.NewUnavailableError("qqmusic", "toplist", "menu")
	}
	var groups []platform.ToplistGroup
	for _, g := range resp.Req.Data.Group {
		group := platform.ToplistGroup{Name: strings.TrimSpace(g.GroupName)}
		for _, t := range g.Toplist {
			if t.TopID <= 0 || strings.TrimSpace(t.Title) == "" {
				continue
			}
			group.Charts = append(group.Charts, t.toToplist())
		}
		if len(group.Charts) > 0 {
			groups = append(groups, group)
		}
	}
	if len(groups) == 0 {
		return nil, platform.NewUnavailableError("qqmusic", "toplist", "menu")
	}
	return groups, nil
}

// GetToplist fetches one page of a chart as a playlist.
func (c *Client) GetToplist(ctx context.Context, topID string, offset, limit int) (*platform.Playlist, error) {
	id, err := strconv.Atoi(strings.TrimSpace(topID))
	if err != nil || id <= 0 {
		return nil, platform.NewNotFoundError("qqmusic", "toplist", topID)
	}
	if c == nil {
		return nil, platform.NewUnavailableError("qqmusic", "toplist", topID)
	}
	if limit <= 0 || limit > toplistMaxPage {
		limit = toplistMaxPage
	}
	if offset < 0 {
		offset = 0
	}
	param := map[string]any{"topId": id, "offset": offset, "num": limit, "period": ""}
	body, err := c.postJSON(ctx, musicuEndpoint+"?format=json&inCharset=utf8&outCharset=utf8", toplistRequest("GetDetail", param))
	if err != nil {
		return nil, err
	}
	return parseToplistDetail(body, topID)
}

func parseToplistDetail(body []byte, topID string) (*platform.Playlist, error) {
	var resp struct {
		Code int `json:"code"`
		Req  struct {
			Code int `json:"code"`
			Data struct {
				Data         toplistWire      `json:"data"`
				SongInfoList []qqPlaylistSong `json:"songInfoList"`
			} `json:"data"`
		} `json:"req"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("qqmusic: decode toplist detail: %w", err)
	}
	if resp.Code != 0 || resp.Req.Code != 0 {
		return nil, platform.NewUnavailableError("qqmusic", "toplist", topID)
	}
	meta := resp.Req.Data.Data
	if meta.TopID == 0 && len(resp.Req.Data.SongInfoList) == 0 {
		return nil, platform.NewNotFoundError("qqmusic", "toplist", topID)
	}
	chart := meta.toToplist()
	tracks := make([]platform.Track, 0, len(resp.Req.Data.SongInfoList))
	for _, song := range resp.Req.Data.SongInfoList {
		if t := convertPlaylistSong(song); strings.TrimSpace(t.ID) != "" {
			tracks = append(tracks, t)
		}
	}
	total := chart.TrackCount
	if total <= 0 {
		total = len(tracks)
	}
	return &platform.Playlist{
		ID:          platform.EncodeToplistCollectionID(topID),
		Platform:    "qqmusic",
		Title:       chart.Title,
		Description: chart.Intro,
		CoverURL:    chart.CoverURL,
		TrackCount:  total,
		Tracks:      tracks,
		URL:         buildToplistURL(topID),
	}, nil
}
