package kuwo

import "testing"

func TestParseBangMenu(t *testing.T) {
	body := []byte(`{"code":200,"data":[{"name":"官方榜","list":[
	 {"sourceid":"93","name":"酷我飙升榜","intro":"飙升","pub":"今日更新","pic":"https://img1.kwcdn.kuwo.cn/a.jpg"},
	 {"sourceid":"x","name":"bad"}]},{"name":"空","list":[]}]}`)
	groups, err := parseBangMenu(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Name != "官方榜" || len(groups[0].Charts) != 1 {
		t.Fatalf("groups: %+v", groups)
	}
	c := groups[0].Charts[0]
	if c.ID != "93" || c.Title != "酷我飙升榜" || c.Updated != "今日更新" || c.URL != "https://www.kuwo.cn/rankList?bangId=93" {
		t.Fatalf("chart: %+v", c)
	}
	if _, err := parseBangMenu([]byte(`{"code":200,"data":[]}`)); err == nil {
		t.Fatal("empty menu should fail")
	}
}
