package library

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/liuran001/MusicBot-Go/bot/db"
	"github.com/liuran001/MusicBot-Go/bot/platform"
)

// collect reads events for jobID until a terminal state or timeout.
func collect(t *testing.T, ch <-chan Event, jobID uint) []Event {
	t.Helper()
	var out []Event
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return out
			}
			if ev.JobID != jobID {
				continue
			}
			out = append(out, ev)
			if ev.State.Terminal() {
				return out
			}
		case <-timeout:
			t.Fatalf("timeout waiting for job %d; got %+v", jobID, out)
		}
	}
}

// collectTerminal waits for the terminal event of every listed job, in any
// order.
func collectTerminal(t *testing.T, ch <-chan Event, ids ...uint) map[uint]Event {
	t.Helper()
	want := make(map[uint]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	out := make(map[uint]Event, len(ids))
	timeout := time.After(5 * time.Second)
	for len(out) < len(ids) {
		select {
		case ev := <-ch:
			if want[ev.JobID] && ev.State.Terminal() {
				out[ev.JobID] = ev
			}
		case <-timeout:
			t.Fatalf("timeout; terminal so far: %+v", out)
		}
	}
	return out
}

func states(evs []Event) []JobState {
	out := make([]JobState, 0, len(evs))
	for _, e := range evs {
		if len(out) > 0 && out[len(out)-1] == e.State {
			continue
		}
		out = append(out, e.State)
	}
	return out
}

func equalStates(a, b []JobState) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestJobLifecycleCompleted(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")}}
	env := newTestEnv(t, src)
	env.prep.total = 1000
	ch, unsub := env.svc.Subscribe(0)
	defer unsub()

	job, err := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh})
	if err != nil {
		t.Fatal(err)
	}
	evs := collect(t, ch, job.ID)
	if got := states(evs); !equalStates(got, []JobState{JobQueued, JobRunning, JobCompleted}) {
		t.Fatalf("states = %v", got)
	}
	var sawProgress bool
	for _, e := range evs {
		if e.State == JobRunning && e.Written == 1000 && e.Total == 1000 {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Fatalf("no byte progress event: %+v", evs)
	}
	last := evs[len(evs)-1]
	if last.Outcome != OutcomeDownloaded || last.LibraryTrackID == 0 || last.Path == "" || last.Title != "Song: One?" {
		t.Fatalf("terminal event = %+v", last)
	}
	row, _ := env.svc.Job(context.Background(), job.ID)
	if row.State != db.DownloadJobCompleted || row.StartedAt == nil || row.FinishedAt == nil || row.BytesWritten != 1000 {
		t.Fatalf("job row = %+v", row)
	}

	// A second job for the same track completes as "existing".
	job2, _ := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityStandard})
	evs2 := collect(t, ch, job2.ID)
	if last := evs2[len(evs2)-1]; last.State != JobCompleted || last.Outcome != OutcomeExisting {
		t.Fatalf("second job = %+v", last)
	}
}

func TestJobLifecycleFailed(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")}}
	env := newTestEnv(t, src)
	env.prep.err = errors.New("boom")
	ch, unsub := env.svc.Subscribe(0)
	defer unsub()
	job, _ := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh})
	evs := collect(t, ch, job.ID)
	last := evs[len(evs)-1]
	if last.State != JobFailed || last.Error != "boom" {
		t.Fatalf("terminal = %+v", last)
	}
	// Unknown track also fails cleanly.
	job2, _ := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "404", Quality: platform.QualityHigh})
	if last := collect(t, ch, job2.ID); last[len(last)-1].State != JobFailed {
		t.Fatalf("unknown track: %+v", last)
	}
}

func TestJobCancelRunningAndQueued(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{
		"1": sampleTrack("netease", "1"), "2": sampleTrack("netease", "2"), "3": sampleTrack("netease", "3"),
	}}
	env := newTestEnv(t, src)
	block := make(chan struct{})
	env.prep.block = block
	ch, unsub := env.svc.Subscribe(0)
	defer unsub()
	ctx := context.Background()

	// Concurrency is 2: jobs 1 and 2 run (blocked), job 3 waits queued.
	j1, _ := env.svc.Enqueue(ctx, Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh})
	j2, _ := env.svc.Enqueue(ctx, Request{Platform: "netease", TrackID: "2", Quality: platform.QualityHigh})
	waitState(t, env, j1.ID, db.DownloadJobRunning)
	waitState(t, env, j2.ID, db.DownloadJobRunning)
	j3, _ := env.svc.Enqueue(ctx, Request{Platform: "netease", TrackID: "3", Quality: platform.QualityHigh})

	ok, err := env.svc.Cancel(ctx, j3.ID)
	if err != nil || !ok {
		t.Fatalf("cancel queued: %v %v", ok, err)
	}
	ok, err = env.svc.Cancel(ctx, j1.ID)
	if err != nil || !ok {
		t.Fatalf("cancel running: %v %v", ok, err)
	}
	if last := collect(t, ch, j1.ID); last[len(last)-1].State != JobCanceled {
		t.Fatalf("j1 = %+v", last)
	}
	close(block)
	if last := collect(t, ch, j2.ID); last[len(last)-1].State != JobCompleted {
		t.Fatalf("j2 = %+v", last)
	}
	// j3 was canceled before it ran and must stay canceled.
	time.Sleep(100 * time.Millisecond)
	row, _ := env.svc.Job(ctx, j3.ID)
	if row.State != db.DownloadJobCanceled {
		t.Fatalf("j3 state = %s", row.State)
	}
	if ok, _ := env.svc.Cancel(ctx, j2.ID); ok {
		t.Fatal("canceling a finished job reported success")
	}
}

func TestStartResumesInterruptedJobs(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1"), "2": sampleTrack("netease", "2")}}
	env := newTestEnv(t, src)
	ctx := context.Background()
	// Simulate rows left by a crashed process.
	running := &db.DownloadJobModel{Platform: "netease", TrackID: "1", Quality: "high", State: db.DownloadJobRunning}
	queued := &db.DownloadJobModel{Platform: "netease", TrackID: "2", Quality: "high", State: db.DownloadJobQueued}
	if err := env.store.CreateDownloadJob(ctx, running); err != nil {
		t.Fatal(err)
	}
	if err := env.store.CreateDownloadJob(ctx, queued); err != nil {
		t.Fatal(err)
	}
	ch, unsub := env.svc.Subscribe(0)
	defer unsub()
	if err := env.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	final := collectTerminal(t, ch, running.ID, queued.ID)
	for id, ev := range final {
		if ev.State != JobCompleted {
			t.Fatalf("job %d = %+v", id, ev)
		}
	}
}

func TestCloseRequeuesRunningJobs(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")}}
	env := newTestEnv(t, src)
	env.prep.block = make(chan struct{})
	ctx := context.Background()
	job, _ := env.svc.Enqueue(ctx, Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh})
	waitState(t, env, job.ID, db.DownloadJobRunning)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := env.svc.Close(cctx); err != nil {
		t.Fatal(err)
	}
	row, _ := env.store.GetDownloadJob(ctx, job.ID)
	if row.State != db.DownloadJobQueued {
		t.Fatalf("state after Close = %s, want queued", row.State)
	}
	if _, err := env.svc.Enqueue(ctx, Request{Platform: "netease", TrackID: "1"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Enqueue after Close: %v", err)
	}
}

func waitState(t *testing.T, env *testEnv, id uint, state string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, _ := env.store.GetDownloadJob(context.Background(), id)
		if row != nil && row.State == state {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %d never reached %s", id, state)
}

func TestProgressEmittedByByteStepWithinTimeGap(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")}}
	env := newTestEnv(t, src)
	// A download that finishes well inside one time gap: only the byte step
	// (2%) can produce intermediate events.
	env.svc.progressGap = time.Hour
	env.prep.total = 10_000
	env.prep.steps = 200 // 0.5% per callback
	ch, unsub := env.svc.Subscribe(1024)
	defer unsub()

	job, err := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh})
	if err != nil {
		t.Fatal(err)
	}
	var progress []Event
	for _, e := range collect(t, ch, job.ID) {
		if e.State == JobRunning && e.Total > 0 {
			progress = append(progress, e)
		}
	}
	// First callback, then every 2% (4 callbacks): ~50 events, final included.
	if len(progress) < 45 || len(progress) > 55 {
		t.Fatalf("progress events = %d, want ~50", len(progress))
	}
	if last := progress[len(progress)-1]; last.Written != 10_000 {
		t.Fatalf("final progress = %+v", last)
	}
	for i := 1; i < len(progress); i++ {
		if progress[i].Written <= progress[i-1].Written {
			t.Fatalf("progress not increasing at %d: %d <= %d", i, progress[i].Written, progress[i-1].Written)
		}
	}
}

func TestEnqueueStoresTitleAndFailedJobKeepsIt(t *testing.T) {
	src := &fakePlatform{name: "netease", tracks: map[string]*platform.Track{"1": sampleTrack("netease", "1")}}
	env := newTestEnv(t, src)
	env.prep.err = errors.New("platform: content unavailable")
	ch, unsub := env.svc.Subscribe(0)
	defer unsub()

	job, err := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh, Title: " 十年 ", Artist: "陈奕迅"})
	if err != nil {
		t.Fatal(err)
	}
	if job.Title != "十年" || job.Artist != "陈奕迅" {
		t.Fatalf("enqueued row = %+v", job)
	}
	collect(t, ch, job.ID)
	row, _ := env.svc.Job(context.Background(), job.ID)
	if row.State != db.DownloadJobFailed || row.Title != "十年" || row.Artist != "陈奕迅" {
		t.Fatalf("failed row lost title: %+v", row)
	}

	// Without caller metadata the worker looks the track up before failing.
	job2, _ := env.svc.Enqueue(context.Background(), Request{Platform: "netease", TrackID: "1", Quality: platform.QualityHigh})
	collect(t, ch, job2.ID)
	row2, _ := env.svc.Job(context.Background(), job2.ID)
	if row2.State != db.DownloadJobFailed || row2.Title != "Song: One?" || row2.Artist != "Alice, Bob" {
		t.Fatalf("failed row without caller metadata = %+v", row2)
	}
}
