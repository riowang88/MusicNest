package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type openAIClient struct{ cfg Config }

func (c *openAIClient) endpoint() string {
	base := strings.TrimRight(strings.TrimSpace(c.cfg.BaseURL), "/")
	if base == "" {
		base = DefaultOpenAIBaseURL
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func (c *openAIClient) Suggest(ctx context.Context, system, user string) ([]Suggestion, error) {
	body := map[string]any{
		"model": c.cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		// json_object is the widest-supported JSON mode (DeepSeek, Qwen,
		// Doubao, OpenRouter, Ollama); the schema itself goes in the prompt.
		"response_format": map[string]string{"type": "json_object"},
		"temperature":     0.9,
	}
	text, status, err := c.post(ctx, body)
	if err != nil && status == http.StatusBadRequest && strings.Contains(strings.ToLower(err.Error()), "response_format") {
		// Some endpoints reject response_format; retry without it.
		delete(body, "response_format")
		text, _, err = c.post(ctx, body)
	}
	if err != nil {
		return nil, err
	}
	return ParseSongs(text)
}

func (c *openAIClient) post(ctx context.Context, body map[string]any) (string, int, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(), bytes.NewReader(raw))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if k := strings.TrimSpace(c.cfg.APIKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("连接 AI 接口失败：%w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		msg := strings.TrimSpace(string(data))
		if json.Unmarshal(data, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		if r := []rune(msg); len(r) > 300 {
			msg = string(r[:300])
		}
		return "", resp.StatusCode, fmt.Errorf("AI 接口返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Choices) == 0 {
		return "", resp.StatusCode, fmt.Errorf("AI 接口返回格式无法识别")
	}
	if out.Choices[0].FinishReason == "content_filter" {
		return "", resp.StatusCode, ErrRefused
	}
	return out.Choices[0].Message.Content, resp.StatusCode, nil
}
