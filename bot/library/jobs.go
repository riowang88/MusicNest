package library

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/platform"
	"github.com/liuran001/MusicBot-Go/bot/worker"
)

// JobState mirrors db.DownloadJob* states.
type JobState string

const (
	JobQueued    JobState = db.DownloadJobQueued
	JobRunning   JobState = db.DownloadJobRunning
	JobCompleted JobState = db.DownloadJobCompleted
	JobFailed    JobState = db.DownloadJobFailed
	JobCanceled  JobState = db.DownloadJobCanceled
)

// Terminal reports whether a job in this state will not change again.
func (s JobState) Terminal() bool {
	return s == JobCompleted || s == JobFailed || s == JobCanceled
}

// Event is one job update. A job emits queued, running (once on start, then
// repeatedly with byte progress), and exactly one terminal state.
type Event struct {
	JobID    uint     `json:"job_id"`
	State    JobState `json:"state"`
	Platform string   `json:"platform"`
	TrackID  string   `json:"track_id"`
	Quality  string   `json:"quality"`
	Title    string   `json:"title,omitempty"`
	Artist   string   `json:"artist,omitempty"`
	// Written/Total are downloaded bytes; Total is 0 when unknown.
	Written int64 `json:"written"`
	Total   int64 `json:"total"`
	// Set on completion.
	Outcome        Outcome `json:"outcome,omitempty"`
	LibraryTrackID uint    `json:"library_track_id,omitempty"`
	Path           string  `json:"path,omitempty"` // relative to LibraryDir
	// Set on failure.
	Error string    `json:"error,omitempty"`
	At    time.Time `json:"at"`
}

// progressStepPercent is the byte progress (percent of the file) that forces
// a progress event even inside the time gap.
const progressStepPercent = 2

// ErrClosed is returned by Enqueue after Close.
var ErrClosed = errors.New("library: service closed")

// Start resumes jobs left queued or running by a previous process. Call once.
func (s *Service) Start(ctx context.Context) error {
	if n, err := s.store.RequeueRunningDownloadJobs(ctx); err != nil {
		return fmt.Errorf("library: requeue interrupted jobs: %w", err)
	} else if n > 0 && s.logger != nil {
		s.logger.Info("library: requeued interrupted download jobs", "count", n)
	}
	jobs, err := s.store.ListQueuedDownloadJobs(ctx)
	if err != nil {
		return fmt.Errorf("library: list queued jobs: %w", err)
	}
	for i := range jobs {
		s.dispatch(jobs[i].ID)
	}
	return nil
}

// Enqueue records a download job and schedules it. The returned job is the
// freshly inserted row (state queued).
func (s *Service) Enqueue(ctx context.Context, req Request) (*db.DownloadJobModel, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	req.Platform = strings.TrimSpace(req.Platform)
	req.TrackID = strings.TrimSpace(req.TrackID)
	if req.Platform == "" || req.TrackID == "" {
		return nil, errors.New("library: platform and track id are required")
	}
	if name, ok := s.platforms.ResolveAlias(req.Platform); ok && name != "" {
		req.Platform = name
	}
	job := &db.DownloadJobModel{
		Platform: req.Platform,
		TrackID:  req.TrackID,
		Quality:  req.Quality.String(),
		State:    db.DownloadJobQueued,
		Title:    strings.TrimSpace(req.Title),
		Artist:   strings.TrimSpace(req.Artist),
	}
	if err := s.store.CreateDownloadJob(ctx, job); err != nil {
		return nil, fmt.Errorf("library: create job: %w", err)
	}
	s.publish(eventFromJob(job), true)
	s.dispatch(job.ID)
	return job, nil
}

// Job returns a job row by ID, or nil.
func (s *Service) Job(ctx context.Context, id uint) (*db.DownloadJobModel, error) {
	return s.store.GetDownloadJob(ctx, id)
}

// Jobs lists the newest jobs, optionally filtered by state.
func (s *Service) Jobs(ctx context.Context, states []JobState, limit int) ([]db.DownloadJobModel, error) {
	raw := make([]string, 0, len(states))
	for _, st := range states {
		raw = append(raw, string(st))
	}
	return s.store.ListDownloadJobs(ctx, raw, limit)
}

// Cancel stops a queued or running job. It returns false when the job is
// unknown or already finished.
func (s *Service) Cancel(ctx context.Context, id uint) (bool, error) {
	s.jobsMu.Lock()
	cancel, running := s.jobCancels[id]
	s.jobsMu.Unlock()
	if running {
		cancel()
		return true, nil
	}
	job, err := s.store.GetDownloadJob(ctx, id)
	if err != nil || job == nil {
		return false, err
	}
	if JobState(job.State) != JobQueued {
		return false, nil
	}
	// Mark it now; runJob skips jobs that are no longer queued.
	now := time.Now()
	job.State, job.FinishedAt = db.DownloadJobCanceled, &now
	if err := s.store.UpdateDownloadJob(ctx, job); err != nil {
		return false, err
	}
	s.publish(eventFromJob(job), true)
	return true, nil
}

// Subscribe returns a channel of job events and a function to unsubscribe.
// buffer <= 0 uses 64. Progress events are dropped for a subscriber whose
// buffer is full; state changes wait up to one second before being dropped.
// Consumers that need certainty should re-read the job with Job.
func (s *Service) Subscribe(buffer int) (<-chan Event, func()) {
	return s.bus.subscribe(buffer)
}

// Close stops accepting jobs, interrupts running ones (they go back to queued
// and resume on the next Start), and waits for workers until ctx expires.
func (s *Service) Close(ctx context.Context) error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.baseCancel()
	err := s.pool.Shutdown(ctx)
	if err != nil {
		s.pool.StopNow()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		if err == nil {
			err = ctx.Err()
		}
	}
	s.bus.closeAll()
	return err
}

// dispatch hands a job to the pool without blocking the caller: Pool.Submit
// blocks when its queue is full, and a burst of enqueued jobs must not stall
// an HTTP handler.
func (s *Service) dispatch(id uint) {
	if s.closed.Load() {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := s.pool.Submit(func() { s.runJob(id) }); err != nil && !errors.Is(err, worker.ErrPoolClosed) {
			s.errorf("library: submit job failed", "jobID", id, "error", err)
		}
	}()
}

func (s *Service) runJob(id uint) {
	if s.closed.Load() {
		return // stays queued; resumed by the next Start
	}
	ctx, cancel := context.WithCancel(s.baseCtx)
	defer cancel()

	job, err := s.store.GetDownloadJob(ctx, id)
	if err != nil || job == nil {
		if err != nil {
			s.errorf("library: load job failed", "jobID", id, "error", err)
		}
		return
	}
	if JobState(job.State) != JobQueued {
		return
	}
	quality, qerr := platform.ParseQuality(job.Quality)
	if qerr != nil {
		quality = platform.QualityHigh
	}

	s.jobsMu.Lock()
	s.jobCancels[id] = cancel
	s.jobsMu.Unlock()
	defer func() {
		s.jobsMu.Lock()
		delete(s.jobCancels, id)
		s.jobsMu.Unlock()
	}()

	if job.Title == "" {
		// The caller had no metadata: look it up once so a failed job still
		// shows what it was. Download reuses the same singleflight fetcher.
		tctx, tcancel := context.WithTimeout(ctx, 10*time.Second)
		if t, err := s.fetcher.Load().Track(tctx, s.platforms, job.Platform, job.TrackID); err == nil && t != nil {
			md := MetadataFromTrack(t)
			job.Title, job.Artist = md.Title, md.ArtistString()
		}
		tcancel()
	}
	now := time.Now()
	job.State, job.StartedAt, job.Error = db.DownloadJobRunning, &now, ""
	s.saveJob(job)
	s.publish(eventFromJob(job), true)

	var (
		progMu      sync.Mutex
		lastEmit    time.Time
		lastWritten int64
		written     int64
		total       int64
		progressGap = s.progressGap
	)
	// Emit at most every progressGap, but also whenever another
	// progressStepPercent of the file arrived, so a download that finishes
	// within one gap still shows intermediate progress. The first and the
	// final callback always emit.
	progress := func(w, t int64) {
		progMu.Lock()
		written, total = w, t
		due := lastEmit.IsZero() ||
			time.Since(lastEmit) >= progressGap ||
			(t > 0 && w >= t) ||
			(t > 0 && (w-lastWritten)*100 >= t*progressStepPercent)
		if due {
			lastEmit, lastWritten = time.Now(), w
		}
		progMu.Unlock()
		if due {
			ev := eventFromJob(job)
			ev.State, ev.Written, ev.Total = JobRunning, w, t
			s.publish(ev, false)
		}
	}

	res, err := s.Download(ctx, Request{Platform: job.Platform, TrackID: job.TrackID, Quality: quality}, progress)

	progMu.Lock()
	job.BytesWritten, job.BytesTotal = written, total
	progMu.Unlock()
	finished := time.Now()
	job.FinishedAt = &finished
	switch {
	case err == nil:
		job.State = db.DownloadJobCompleted
		job.Outcome = string(res.Outcome)
		if res.Track != nil {
			job.LibraryTrackID = res.Track.ID
			job.Title, job.Artist = res.Track.Title, res.Track.Artist
			if res.Outcome == OutcomeExisting {
				job.BytesWritten, job.BytesTotal = 0, res.Track.SizeBytes
			}
		}
	case s.closed.Load() && ctx.Err() != nil:
		// Interrupted by shutdown, not by the user: resume on next Start.
		job.State = db.DownloadJobQueued
		job.StartedAt, job.FinishedAt = nil, nil
		job.BytesWritten = 0
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		job.State = db.DownloadJobCanceled
		job.Error = "canceled"
	default:
		job.State = db.DownloadJobFailed
		job.Error = err.Error()
	}
	// Persist with a fresh context: ctx may be canceled.
	s.saveJob(job)
	ev := eventFromJob(job)
	if res != nil && res.Track != nil {
		ev.Path = res.Track.RelPath
	}
	s.publish(ev, true)
}

func (s *Service) saveJob(job *db.DownloadJobModel) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.UpdateDownloadJob(ctx, job); err != nil {
		s.errorf("library: save job failed", "jobID", job.ID, "error", err)
	}
}

func eventFromJob(job *db.DownloadJobModel) Event {
	return Event{
		JobID:          job.ID,
		State:          JobState(job.State),
		Platform:       job.Platform,
		TrackID:        job.TrackID,
		Quality:        job.Quality,
		Title:          job.Title,
		Artist:         job.Artist,
		Written:        job.BytesWritten,
		Total:          job.BytesTotal,
		Outcome:        Outcome(job.Outcome),
		LibraryTrackID: job.LibraryTrackID,
		Error:          job.Error,
		At:             time.Now(),
	}
}

func (s *Service) publish(ev Event, important bool) { s.bus.publish(ev, important) }

// eventBus fans events out to subscribers.
type eventBus struct {
	mu     sync.RWMutex
	nextID int
	subs   map[int]chan Event
	closed bool
}

func (b *eventBus) subscribe(buffer int) (<-chan Event, func()) {
	if buffer <= 0 {
		buffer = 64
	}
	ch := make(chan Event, buffer)
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	if b.subs == nil {
		b.subs = make(map[int]chan Event)
	}
	id := b.nextID
	b.nextID++
	b.subs[id] = ch
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if c, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(c)
			}
			b.mu.Unlock()
		})
	}
}

func (b *eventBus) publish(ev Event, important bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subs {
		if !important {
			select {
			case ch <- ev:
			default:
			}
			continue
		}
		select {
		case ch <- ev:
		default:
			timer := time.NewTimer(time.Second)
			select {
			case ch <- ev:
			case <-timer.C:
			}
			timer.Stop()
		}
	}
}

func (b *eventBus) closeAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for id, ch := range b.subs {
		delete(b.subs, id)
		close(ch)
	}
}
