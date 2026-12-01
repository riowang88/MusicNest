package qqmusic

import (
	"context"
	"testing"

	"github.com/liuran001/MusicBot-Go/bot/platform"
)

func TestParseToplistMenu(t *testing.T) {
	body := []byte(`{"code":0,"req":{"code":0,"data":{"group":[{"groupName":"巅峰榜","toplist":[
	 {"topId":62,"title":"飙升榜","intro":"1. 榜单定义：飙升最快。<br>2. 每日更新。","updateTime":"2026-12-01","totalNum":100,
	  "frontPicUrl":"http://y.gtimg.cn/a.jpg","song":[{"rank":1,"title":"巷口","singerName":"梓渝"},{"rank":2,"title":"B","singerName":"b"},{"rank":3,"title":"C","singerName":"c"},{"rank":4,"title":"D","singerName":"d"}]},
	 {"topId":0,"title":"bad"}]},{"groupName":"空组","toplist":[]}]}}}`)
	groups, err := parseToplistMenu(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Name != "巅峰榜" || len(groups[0].Charts) != 1 {
		t.Fatalf("groups: %+v", groups)
	}
	c := groups[0].Charts[0]
	if c.ID != "62" || c.TrackCount != 100 || c.CoverURL != "https://y.gtimg.cn/a.jpg" || len(c.Top) != 3 ||
		c.Top[0] != (platform.ToplistEntry{Title: "巷口", Artist: "梓渝"}) || c.Intro != "1. 榜单定义：飙升最快。\n2. 每日更新。" ||
		c.URL != "https://y.qq.com/n/ryqq/toplist/62" {
		t.Fatalf("chart: %+v", c)
	}
	if _, err := parseToplistMenu([]byte(`{"code":0,"req":{"code":500}}`)); err == nil {
		t.Fatal("expected error for failed request")
	}
}

func TestParseToplistDetail(t *testing.T) {
	body := []byte(`{"code":0,"req":{"code":0,"data":{"data":{"topId":26,"title":"热歌榜","totalNum":299,"updateTime":"2026-12-01"},
	 "songInfoList":[{"id":746815272,"mid":"004N1WI313yVZh","name":"巷口","title":"巷口","interval":231,
	   "singer":[{"mid":"002Mp50T4HjMya","name":"梓渝"}],"album":{"mid":"002NxiF00T5YRT","name":"巷口"}}]}}}`)
	pl, err := parseToplistDetail(body, "26")
	if err != nil {
		t.Fatal(err)
	}
	if pl.ID != "top:26" || pl.Title != "热歌榜" || pl.TrackCount != 299 || len(pl.Tracks) != 1 {
		t.Fatalf("playlist: %+v", pl)
	}
	tr := pl.Tracks[0]
	if tr.ID != "004N1WI313yVZh" || tr.Title != "巷口" || tr.Artists[0].Name != "梓渝" || tr.Duration.Seconds() != 231 || tr.Album.Title != "巷口" {
		t.Fatalf("track: %+v", tr)
	}
}

func TestGetPlaylistRoutesToplistIDs(t *testing.T) {
	q := &QQMusicPlatform{}
	if _, err := q.GetPlaylist(context.Background(), "top:26"); err == nil {
		t.Fatal("nil client should fail")
	}
	if _, err := (&Client{}).GetToplist(context.Background(), "abc", 0, 10); err == nil {
		t.Fatal("non-numeric toplist id should fail")
	}
}
