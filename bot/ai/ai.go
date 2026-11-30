// Package ai asks a language model for song recommendations. Two providers:
// any OpenAI-compatible chat completions endpoint (OpenAI, DeepSeek, Qwen,
// Doubao, OpenRouter, Ollama, ...) and Anthropic's Messages API.
package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

const (
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"

	DefaultOpenAIBaseURL  = "https://api.openai.com/v1"
	DefaultAnthropicModel = "claude-opus-5-5"
)

// Suggestion is one recommended song.
type Suggestion struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Reason string `json:"reason,omitempty"`
}

// Config selects and authenticates a provider.
type Config struct {
	Provider string
	BaseURL  string
	APIKey   string
	Model    string
	// HTTP is used for every request (proxy, timeouts). Nil uses a default.
	HTTP *http.Client
}

// Recommender returns song suggestions for a prompt.
type Recommender interface {
	Suggest(ctx context.Context, system, user string) ([]Suggestion, error)
}

var (
	ErrNotConfigured = errors.New("AI 未配置")
	// ErrRefused is returned when the model declines the request.
	ErrRefused = errors.New("AI 拒绝了这次请求")
)

// New builds a Recommender for cfg.
func New(cfg Config) (Recommender, error) {
	if strings.TrimSpace(cfg.APIKey) == "" && cfg.Provider != ProviderOpenAI {
		return nil, ErrNotConfigured
	}
	if cfg.HTTP == nil {
		cfg.HTTP = http.DefaultClient
	}
	switch cfg.Provider {
	case ProviderOpenAI:
		if strings.TrimSpace(cfg.Model) == "" {
			return nil, fmt.Errorf("%w：OpenAI 兼容接口需要填写模型名", ErrNotConfigured)
		}
		return &openAIClient{cfg: cfg}, nil
	case ProviderAnthropic:
		return newAnthropicClient(cfg), nil
	}
	return nil, ErrNotConfigured
}

// SongListSchema is the JSON schema both providers are asked to follow.
var SongListSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "songs": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "title":  {"type": "string"},
          "artist": {"type": "string"},
          "reason": {"type": "string"}
        },
        "required": ["title", "artist", "reason"],
        "additionalProperties": false
      }
    }
  },
  "required": ["songs"],
  "additionalProperties": false
}`)

var fenceRE = regexp.MustCompile("(?s)```(?:json)?\\s*(.*?)```")

// ParseSongs extracts suggestions from model text: a {"songs": [...]} object,
// a bare array, optionally inside a ```json fence or surrounded by prose.
func ParseSongs(text string) ([]Suggestion, error) {
	text = strings.TrimSpace(text)
	if m := fenceRE.FindStringSubmatch(text); m != nil {
		text = strings.TrimSpace(m[1])
	}
	try := func(s string) ([]Suggestion, bool) {
		var obj struct {
			Songs []Suggestion `json:"songs"`
		}
		if json.Unmarshal([]byte(s), &obj) == nil && obj.Songs != nil {
			return obj.Songs, true
		}
		var arr []Suggestion
		if json.Unmarshal([]byte(s), &arr) == nil && arr != nil {
			return arr, true
		}
		return nil, false
	}
	if out, ok := try(text); ok {
		return clean(out), nil
	}
	if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
		if out, ok := try(text[i : j+1]); ok {
			return clean(out), nil
		}
	}
	if i, j := strings.Index(text, "["), strings.LastIndex(text, "]"); i >= 0 && j > i {
		if out, ok := try(text[i : j+1]); ok {
			return clean(out), nil
		}
	}
	snippet := text
	if r := []rune(snippet); len(r) > 120 {
		snippet = string(r[:120]) + "…"
	}
	return nil, fmt.Errorf("AI 返回的内容不是歌曲列表：%s", snippet)
}

func clean(in []Suggestion) []Suggestion {
	out := in[:0]
	for _, s := range in {
		s.Title, s.Artist, s.Reason = strings.TrimSpace(s.Title), strings.TrimSpace(s.Artist), strings.TrimSpace(s.Reason)
		if s.Title != "" {
			out = append(out, s)
		}
	}
	return out
}
