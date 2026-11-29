// Source adapted from github.com/guohuiyuan/music-lib at commit 3b22e851f4fa2f55ceab943fa846a71536fed4f9.
// Licensed under GNU AGPL v3.0; see the bundled upstream license.

package migu

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/liuran001/MusicBot-Go/plugins/musiclib/internal/model"
	utils "github.com/liuran001/MusicBot-Go/plugins/musiclib/internal/request"
	"net/url"
	"regexp"
)

// Search 搜索歌曲
func (m *Migu) Search(keyword string) ([]model.Song, error) {
	params := url.Values{}
	params.Set("ua", "Android_migu")
	params.Set("version", "5.0.1")
	params.Set("text", keyword)
	params.Set("pageNo", "1")
	params.Set("pageSize", "10")
	params.Set("searchSwitch", `{"song":1,"album":0,"singer":0,"tagSong":0,"mvSong":0,"songlist":0,"bestShow":1}`)

	apiURL := "https://pd.musicapp.migu.cn/MIGUM2.0/v1.0/content/search_all.do?" + params.Encode()

	body, err := utils.Get(m.ctx, m.client, apiURL,
		utils.WithHeader("User-Agent", UserAgent),
		utils.WithHeader("Referer", Referer),
		utils.WithHeader("Cookie", m.cookie),
	)
	if err != nil {
		return nil, err
	}

	var resp struct {
		SongResultData struct {
			Result []MiguSongItem `json:"result"`
		} `json:"songResultData"`
	}

	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("migu json parse error: %w", err)
	}

	var songs []model.Song
	for _, item := range resp.SongResultData.Result {
		song := m.convertItemToSong(item)
		if song != nil {
			songs = append(songs, *song)
		}
	}
	return songs, nil
}

func (m *Migu) Parse(link string) (*model.Song, error) {
	// 1. 提取 ContentID
	// 支持格式: https://h5.nf.migu.cn/app/v4/p/share/song/index.html?id=600902000006889366
	// 以及旧版: https://music.migu.cn/v3/music/song/60054701934
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`h5\.nf\.migu\.cn/app/v4/p/share/song(?:-new)?/index\.html\?(?:[^#]*&)?id=(\d+)`),
		regexp.MustCompile(`music\.migu\.cn/v3/music/song/(\d+)`),
	}
	for _, pattern := range patterns {
		if matches := pattern.FindStringSubmatch(link); len(matches) >= 2 {
			// Media resolution belongs to MusicBot's GetDownloadInfo operation.
			return m.fetchSongDetail(matches[1])
		}
	}
	return nil, errors.New("invalid migu link")
}
