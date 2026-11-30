package web

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
)

type playEventRequest struct {
	Platform    string `json:"platform"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	Event       string `json:"event"`
	PositionSec int    `json:"position_sec"`
	DurationSec int    `json:"duration_sec"`
	Source      string `json:"source"`
}

type playEventDTO struct {
	ID          uint      `json:"id"`
	Platform    string    `json:"platform"`
	TrackID     string    `json:"track_id"`
	Title       string    `json:"title"`
	Artist      string    `json:"artist"`
	Album       string    `json:"album,omitempty"`
	Event       string    `json:"event"`
	PositionSec int       `json:"position_sec"`
	DurationSec int       `json:"duration_sec"`
	Source      string    `json:"source,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

var validPlayEvents = map[string]struct{}{
	db.PlayEventPlay: {}, db.PlayEventComplete: {}, db.PlayEventSkip: {}, db.PlayEventLike: {}, db.PlayEventDislike: {},
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *Server) handleHistoryAppend(w http.ResponseWriter, r *http.Request) {
	var req playEventRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if _, ok := validPlayEvents[req.Event]; !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "event must be play, complete, skip, like or dislike")
		return
	}
	if strings.TrimSpace(req.Platform) == "" || strings.TrimSpace(req.ID) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "platform and id are required")
		return
	}
	source := ""
	if req.Source == "radio" {
		source = "radio"
	}
	e := &db.PlayEventModel{
		CreatedAt:   s.opts.Now().UTC(),
		Platform:    clip(req.Platform, 32),
		TrackID:     clip(req.ID, 256),
		Title:       clip(req.Title, 200),
		Artist:      clip(req.Artist, 200),
		Album:       clip(req.Album, 200),
		Event:       req.Event,
		PositionSec: max(0, req.PositionSec),
		DurationSec: max(0, req.DurationSec),
		Source:      source,
	}
	if err := s.opts.Data.AppendPlayEvent(r.Context(), e); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "store play event")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleHistoryList(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseUint(r.URL.Query().Get("before"), 10, 64)
	rows, err := s.opts.Data.ListPlayEvents(r.Context(), limit, uint(before))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "list play events")
		return
	}
	out := make([]playEventDTO, 0, len(rows))
	for _, e := range rows {
		out = append(out, playEventDTO{
			ID: e.ID, Platform: e.Platform, TrackID: e.TrackID, Title: e.Title, Artist: e.Artist, Album: e.Album,
			Event: e.Event, PositionSec: e.PositionSec, DurationSec: e.DurationSec, Source: e.Source, CreatedAt: e.CreatedAt.UTC(),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// ---- taste ----

type tasteSong struct {
	Title  string
	Artist string
	Score  float64
}

// taste is a compact summary of the play history used to steer AI radio.
type taste struct {
	Events    int
	Liked     []tasteSong // highest score first
	Artists   []tasteSong // Title empty; highest score first
	Avoid     []tasteSong // skipped or disliked, most negative first
	RecentKey map[string]struct{}
}

// eventWeight scores one signal. Recent events count more (half-life 14 days).
func eventWeight(event string) float64 {
	switch event {
	case db.PlayEventLike:
		return 3
	case db.PlayEventComplete:
		return 1
	case db.PlayEventPlay:
		return 0.2
	case db.PlayEventSkip:
		return -1
	case db.PlayEventDislike:
		return -4
	}
	return 0
}

func songKey(title, artist string) string {
	return normalizeName(title) + "\x00" + normalizeName(artist)
}

func (s *Server) buildTaste(ctx context.Context, days int) (*taste, error) {
	now := s.opts.Now()
	rows, err := s.opts.Data.ListPlayEventsSince(ctx, now.Add(-time.Duration(days)*24*time.Hour), 5000)
	if err != nil {
		return nil, err
	}
	t := &taste{Events: len(rows), RecentKey: map[string]struct{}{}}
	songs := map[string]*tasteSong{}
	artists := map[string]*tasteSong{}
	for i, e := range rows {
		if strings.TrimSpace(e.Title) == "" {
			continue
		}
		age := now.Sub(e.CreatedAt).Hours() / 24
		decay := 1.0
		if age > 0 {
			decay = 1 / (1 + age/14)
		}
		wgt := eventWeight(e.Event) * decay
		k := songKey(e.Title, e.Artist)
		if i < 200 {
			t.RecentKey[k] = struct{}{}
		}
		if songs[k] == nil {
			songs[k] = &tasteSong{Title: e.Title, Artist: e.Artist}
		}
		songs[k].Score += wgt
		if a := strings.TrimSpace(e.Artist); a != "" {
			ak := normalizeName(a)
			if artists[ak] == nil {
				artists[ak] = &tasteSong{Artist: a}
			}
			artists[ak].Score += wgt
		}
	}
	for _, v := range songs {
		if v.Score > 0.5 {
			t.Liked = append(t.Liked, *v)
		} else if v.Score < -0.5 {
			t.Avoid = append(t.Avoid, *v)
		}
	}
	for _, v := range artists {
		if v.Score > 0.5 {
			t.Artists = append(t.Artists, *v)
		}
	}
	sort.Slice(t.Liked, func(i, j int) bool { return t.Liked[i].Score > t.Liked[j].Score })
	sort.Slice(t.Artists, func(i, j int) bool { return t.Artists[i].Score > t.Artists[j].Score })
	sort.Slice(t.Avoid, func(i, j int) bool { return t.Avoid[i].Score < t.Avoid[j].Score })
	t.Liked = t.Liked[:min(len(t.Liked), 30)]
	t.Artists = t.Artists[:min(len(t.Artists), 15)]
	t.Avoid = t.Avoid[:min(len(t.Avoid), 20)]
	return t, nil
}
