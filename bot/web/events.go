package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/library"
)

const (
	sseReplaySize      = 256
	sseClientBuffer    = 256
	defaultSSEKeepAive = 25 * time.Second
)

type sseEvent struct {
	ID    uint64
	Event string
	Data  []byte
}

// eventHub turns library job events into SSE events, keeps the last
// sseReplaySize of them for Last-Event-ID resumption, and fans them out to
// connected clients. One goroutine reads the library subscription; handlers
// publish library/playlist events directly.
type eventHub struct {
	s         *Server
	keepAlive time.Duration

	mu     sync.Mutex
	nextID uint64
	ring   []sseEvent
	subs   map[int]chan sseEvent
	subSeq int

	// owned by the reader goroutine
	started      map[uint]bool
	lastProgress map[uint]int64

	startOnce sync.Once
}

func newEventHub(s *Server) *eventHub {
	return &eventHub{
		s:            s,
		keepAlive:    defaultSSEKeepAive,
		subs:         make(map[int]chan sseEvent),
		started:      make(map[uint]bool),
		lastProgress: make(map[uint]int64),
	}
}

func (h *eventHub) start() {
	h.startOnce.Do(func() {
		ch, unsubscribe := h.s.opts.Library.Subscribe(512)
		go func() {
			defer unsubscribe()
			for {
				select {
				case <-h.s.closing:
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					h.handleLibraryEvent(ev)
				}
			}
		}()
	})
}

func (h *eventHub) handleLibraryEvent(ev library.Event) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var typ string
	switch ev.State {
	case library.JobQueued:
		typ = "job.queued"
	case library.JobRunning:
		if h.started[ev.JobID] {
			// The library already throttles progress (time gap or byte
			// step); a second time-based throttle here dropped every
			// intermediate event of downloads shorter than the gap.
			if ev.Written > 0 && ev.Written == h.lastProgress[ev.JobID] {
				return // duplicate (e.g. the downloader's final callback twice)
			}
			h.lastProgress[ev.JobID] = ev.Written
			typ = "job.progress"
		} else {
			h.started[ev.JobID] = true
			typ = "job.started"
		}
	case library.JobCompleted:
		typ = "job.done"
	case library.JobFailed:
		typ = "job.failed"
	case library.JobCanceled:
		typ = "job.canceled"
	default:
		return
	}
	if ev.State.Terminal() {
		delete(h.started, ev.JobID)
		delete(h.lastProgress, ev.JobID)
	}

	var dto downloadJobDTO
	job, err := h.s.opts.Data.GetDownloadJob(ctx, ev.JobID)
	if err == nil && job != nil {
		dto = h.s.jobDTO(ctx, job)
	} else {
		dto = downloadJobDTO{
			ID: formatJobID(ev.JobID), Platform: ev.Platform, TrackID: ev.TrackID,
			Quality: ev.Quality, Title: ev.Title, Artist: ev.Artist,
		}
	}
	// The event carries newer progress and state than a row read back while
	// the job is still running.
	dto.Status = jobStatus(string(ev.State), string(ev.Outcome))
	if typ == "job.progress" || typ == "job.started" {
		dto.Progress = jobProgressDTO{Written: ev.Written, Total: ev.Total}
	}
	if ev.Path != "" {
		dto.Path = ev.Path
	}
	if !ev.At.IsZero() {
		dto.UpdatedAt = ev.At.UTC()
	}
	h.s.fillJobMeta(&dto)
	h.publish("job", typ, map[string]any{"job": dto})

	if ev.State == library.JobCompleted && ev.LibraryTrackID > 0 &&
		(ev.Outcome == library.OutcomeDownloaded || ev.Outcome == library.OutcomeUpgraded) {
		if row, err := h.s.opts.Data.GetLibraryTrackByID(ctx, ev.LibraryTrackID); err == nil && row != nil {
			ltyp := "library.added"
			if ev.Outcome == library.OutcomeUpgraded {
				ltyp = "library.updated"
			}
			h.publish("library", ltyp, map[string]any{"track": toLibraryTrackDTO(row)})
		}
		// Playlists holding this track now have one more downloaded item.
		if ids, err := h.s.opts.Data.PlaylistIDsContaining(ctx, ev.Platform, ev.TrackID); err == nil {
			for _, id := range ids {
				h.s.publishPlaylist(ctx, id)
			}
		}
	}
}

// publish records an event and sends it to every client. A client whose
// buffer is full misses the event (it can resync over REST); the hub never
// blocks on a slow client.
func (h *eventHub) publish(event, typ string, fields map[string]any) {
	body := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		body[k] = v
	}
	body["type"] = typ
	data, err := json.Marshal(body)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextID++
	e := sseEvent{ID: h.nextID, Event: event, Data: data}
	h.ring = append(h.ring, e)
	if len(h.ring) > sseReplaySize {
		h.ring = append(h.ring[:0:0], h.ring[len(h.ring)-sseReplaySize:]...)
	}
	for _, ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// subscribe registers a client and returns the events after lastID still in
// the replay buffer. lastID 0, or one this process never issued, replays
// nothing.
func (h *eventHub) subscribe(lastID uint64) ([]sseEvent, <-chan sseEvent, func()) {
	ch := make(chan sseEvent, sseClientBuffer)
	h.mu.Lock()
	var replay []sseEvent
	if lastID > 0 && lastID <= h.nextID {
		for _, e := range h.ring {
			if e.ID > lastID {
				replay = append(replay, e)
			}
		}
	}
	id := h.subSeq
	h.subSeq++
	h.subs[id] = ch
	h.mu.Unlock()
	var once sync.Once
	return replay, ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, id)
			h.mu.Unlock()
		})
	}
}

func (h *eventHub) clientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	var lastID uint64
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	if raw != "" {
		lastID, _ = strconv.ParseUint(raw, 10, 64)
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	// nginx (and NAS reverse proxies built on it) buffer responses by
	// default, which would hold events back until the buffer fills.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	replay, ch, unsubscribe := s.events.subscribe(lastID)
	defer unsubscribe()

	write := func(e sseEvent) error {
		_, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.ID, e.Event, e.Data)
		return err
	}
	if _, err := fmt.Fprint(w, "retry: 3000\n: connected\n\n"); err != nil {
		return
	}
	for _, e := range replay {
		if write(e) != nil {
			return
		}
	}
	if rc.Flush() != nil {
		return
	}

	ticker := time.NewTicker(s.events.keepAlive)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.closing:
			return
		case e, ok := <-ch:
			if !ok {
				return
			}
			if write(e) != nil || rc.Flush() != nil {
				return
			}
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}
