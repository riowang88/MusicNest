package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseSongs(t *testing.T) {
	cases := []string{
		`{"songs":[{"title":"晴天","artist":"周杰伦","reason":"r"}]}`,
		"好的：\n```json\n{\"songs\":[{\"title\":\"晴天\",\"artist\":\"周杰伦\"}]}\n```",
		`[{"title":"晴天","artist":"周杰伦"}]`,
		`推荐如下 {"songs":[{"title":" 晴天 ","artist":"周杰伦"},{"title":"","artist":"x"}]} 希望喜欢`,
	}
	for _, c := range cases {
		got, err := ParseSongs(c)
		if err != nil || len(got) != 1 || got[0].Title != "晴天" || got[0].Artist != "周杰伦" {
			t.Fatalf("ParseSongs(%q) = %+v, %v", c, got, err)
		}
	}
	if _, err := ParseSongs("抱歉，我无法回答"); err == nil {
		t.Fatal("prose accepted")
	}
}

func TestOpenAICompatible(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("path %s auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "deepseek-chat" {
			t.Errorf("model = %v", body["model"])
		}
		if calls == 1 {
			if body["response_format"] == nil {
				t.Error("first call should ask for json_object")
			}
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"response_format is not supported"}}`)
			return
		}
		if body["response_format"] != nil {
			t.Error("retry should drop response_format")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"songs\":[{\"title\":\"稻香\",\"artist\":\"周杰伦\",\"reason\":\"x\"}]}"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	r, err := New(Config{Provider: ProviderOpenAI, BaseURL: srv.URL + "/v1/", APIKey: "sk-test", Model: "deepseek-chat"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Suggest(context.Background(), "sys", "user")
	if err != nil || len(got) != 1 || got[0].Title != "稻香" || calls != 2 {
		t.Fatalf("got %+v err %v calls %d", got, err, calls)
	}
}

func TestOpenAIErrorMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
	}))
	defer srv.Close()
	r, _ := New(Config{Provider: ProviderOpenAI, BaseURL: srv.URL, APIKey: "bad", Model: "m"})
	_, err := r.Suggest(context.Background(), "s", "u")
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("err = %v", err)
	}
}

func TestAnthropicRequestShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-ant-test" || r.Header.Get("Anthropic-Version") == "" {
			t.Errorf("headers: auth %q version %q", r.Header.Get("Authorization"), r.Header.Get("Anthropic-Version"))
		}
		if !strings.Contains(r.Header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
			t.Errorf("beta header = %q", r.Header.Get("Anthropic-Beta"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != DefaultAnthropicModel || body["fallbacks"] != "default" {
			t.Errorf("model %v fallbacks %v", body["model"], body["fallbacks"])
		}
		oc, _ := body["output_config"].(map[string]any)
		if oc["effort"] != "low" || oc["format"] == nil {
			t.Errorf("output_config = %v", oc)
		}
		if _, forced := body["tool_choice"]; forced {
			t.Error("tool_choice must not be sent")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn",
		  "content":[{"type":"text","text":"{\"songs\":[{\"title\":\"七里香\",\"artist\":\"周杰伦\",\"reason\":\"同风格\"}]}"}],
		  "usage":{"input_tokens":10,"output_tokens":20}}`)
	}))
	defer srv.Close()
	r, err := New(Config{Provider: ProviderAnthropic, BaseURL: srv.URL, APIKey: "sk-ant-test"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Suggest(context.Background(), "sys", "user")
	if err != nil || len(got) != 1 || got[0].Title != "七里香" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestAnthropicRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"m","stop_reason":"refusal","content":[],"usage":{"input_tokens":1,"output_tokens":0}}`)
	}))
	defer srv.Close()
	r, _ := New(Config{Provider: ProviderAnthropic, BaseURL: srv.URL, APIKey: "k"})
	if _, err := r.Suggest(context.Background(), "s", "u"); err != ErrRefused {
		t.Fatalf("err = %v", err)
	}
}

func TestNotConfigured(t *testing.T) {
	if _, err := New(Config{Provider: ProviderAnthropic}); err == nil {
		t.Fatal("missing key accepted")
	}
	if _, err := New(Config{Provider: "off", APIKey: "k"}); err == nil {
		t.Fatal("provider off accepted")
	}
}
