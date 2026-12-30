package actioncam

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
	"github.com/uwin/cnc-proxy/internal/machine"
)

// fakeRecorder records automation commands and mirrors them in a snapshot.
type fakeRecorder struct {
	mu    sync.Mutex
	calls []string
	cam   CameraStatus
}

func (f *fakeRecorder) StartCapture(_ context.Context, req CaptureRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start:"+string(req.Mode))
	f.cam.Mode = req.Mode
	switch req.Mode {
	case ModeTimelapseVideo:
		f.cam.TimelapseVideoInterval = req.IntervalSeconds
	case ModeTimelapsePhoto:
		f.cam.TimelapsePhotoInterval = req.IntervalSeconds
	}
	f.cam.Recording = true
	return nil
}

func (f *fakeRecorder) StopCapture(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop")
	f.cam.Recording = false
	return nil
}

func (f *fakeRecorder) Snapshot() Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	cam := f.cam
	return Snapshot{Configured: true, Enabled: true, Link: LinkOnline, Camera: &cam}
}

func (f *fakeRecorder) Calls() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func (f *fakeRecorder) set(fn func(*CameraStatus)) {
	f.mu.Lock()
	fn(&f.cam)
	f.mu.Unlock()
}

type autoHarness struct {
	t        *testing.T
	rec      *fakeRecorder
	auto     *Automation
	statuses chan machine.Status
	cancel   context.CancelFunc
	done     chan struct{}
}

func testAutomation(t *testing.T, rec Recorder, policy *PolicyConfig, clipUnit time.Duration) *Automation {
	t.Helper()
	store := NewPolicyStore(filepath.Join(t.TempDir(), "policy.json"))
	if policy != nil {
		if err := store.Save(*policy); err != nil {
			t.Fatal(err)
		}
	}
	return NewAutomation(rec, store, AutomationOptions{ClipUnit: clipUnit, MinClipGap: time.Millisecond, RetryDelay: 10 * time.Millisecond})
}

func startAutomation(t *testing.T, rec Recorder, policy *PolicyConfig) *autoHarness {
	t.Helper()
	a := testAutomation(t, rec, policy, time.Millisecond)
	h := &autoHarness{t: t, auto: a, statuses: make(chan machine.Status, 64), done: make(chan struct{})}
	if fr, ok := rec.(*fakeRecorder); ok {
		h.rec = fr
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { a.Run(ctx, h.statuses); close(h.done) }()
	t.Cleanup(func() { cancel(); <-h.done })
	return h
}

func job(state machine.State, percent float64, tool int) machine.Status {
	return machine.Status{State: state, Progress: []float64{120, percent, 300}, Tool: &machine.ToolStatus{Active: tool}}
}

func (h *autoHarness) send(st machine.Status) { h.statuses <- st }

func (h *autoHarness) waitCalls(want string) {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for h.rec.Calls() != want {
		if time.Now().After(deadline) {
			h.t.Fatalf("calls = %q, want %q", h.rec.Calls(), want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (h *autoHarness) waitPhase(phase string) {
	h.t.Helper()
	waitFor(h.t, func() bool { return h.auto.Status().Phase == phase })
}

func TestJobActiveRequiresPlayerProgress(t *testing.T) {
	if JobActive(machine.Status{State: machine.Run}) {
		t.Fatal("MDI/jog Run without P: counted as a job")
	}
	if !JobActive(job(machine.Run, 10, 1)) || !JobActive(job(machine.Tool, 10, 1)) {
		t.Fatal("job with progress not active")
	}
	if JobActive(machine.Status{State: machine.Idle, Progress: []float64{5, 1, 1}}) {
		t.Fatal("Idle counted as job")
	}
}

// Exercise each observation through the worker's reconciliation step without
// racing the next observation against a queued kick.
func driveAutomation(t *testing.T, a *Automation, st machine.Status) {
	t.Helper()
	a.Observe(st)
	if err := a.step(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAutomationContinuousVideoIgnoresSavedClips(t *testing.T) {
	rec := &fakeRecorder{}
	p := DefaultPolicy()
	p.Mode = ModeVideo
	a := testAutomation(t, rec, &p, time.Millisecond)
	for _, st := range []machine.Status{job(machine.Run, 1, 1), job(machine.Tool, 15, 1), job(machine.Run, 16, 2), job(machine.Run, 99, 2)} {
		driveAutomation(t, a, st)
		if got := a.Status(); got.Phase != "video" || got.Clips != 0 || got.Policy != p || strings.Contains(got.LastEvent, "clip") {
			t.Fatalf("continuous video status = %+v", got)
		}
	}
	driveAutomation(t, a, machine.Status{State: machine.Idle})
	if got := rec.Calls(); got != "start:video,stop" {
		t.Fatalf("video recording split: %q", got)
	}
}

func TestAutomationFirstReportHeldAndPolicyChanged(t *testing.T) {
	for _, state := range []machine.State{machine.Pause, machine.Hold} {
		t.Run(string(state), func(t *testing.T) {
			rec := &fakeRecorder{}
			a := testAutomation(t, rec, nil, time.Millisecond)
			driveAutomation(t, a, job(state, 23, 1))
			if got := a.Status(); !got.JobActive || got.Phase != "held" || rec.Calls() != "" {
				t.Fatalf("status = %+v calls = %q", got, rec.Calls())
			}
			p := a.Policy()
			for _, stop := range []bool{false, true} {
				p.StopOnHold = stop
				if err := a.SetPolicy(p); err != nil {
					t.Fatal(err)
				}
				if err := a.step(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			driveAutomation(t, a, job(machine.Run, 24, 1))
			if got := rec.Calls(); got != "start:timelapse_video,stop,start:timelapse_video" {
				t.Fatalf("hold policy change or resume ignored: %q", got)
			}
		})
	}
}

func TestAutomationProgressGapDuringJob(t *testing.T) {
	rec := &fakeRecorder{}
	p := DefaultPolicy()
	p.ClipSeconds = 0
	a := testAutomation(t, rec, &p, time.Millisecond)
	for _, state := range []machine.State{machine.Tool, machine.Wait, machine.Hold, machine.Pause} {
		driveAutomation(t, a, machine.Status{State: state})
		if a.Status().JobActive {
			t.Fatalf("%s without progress started a job", state)
		}
	}
	driveAutomation(t, a, job(machine.Run, 5, 1))
	for _, state := range []machine.State{machine.Tool, machine.Wait, machine.Hold, machine.Pause} {
		driveAutomation(t, a, machine.Status{State: state})
		if !a.Status().JobActive {
			t.Fatalf("%s without progress ended the job", state)
		}
	}
	if a.Status().Phase != "held" || rec.Calls() != "start:timelapse_video,stop" {
		t.Fatalf("status = %+v calls = %q", a.Status(), rec.Calls())
	}
	driveAutomation(t, a, job(machine.Run, 6, 2))
	a.OperatorOverride()
	driveAutomation(t, a, machine.Status{State: machine.Pause})
	rec.set(func(c *CameraStatus) { c.Recording = false })
	if !a.ResumeJob() {
		t.Fatal("manual control lost during the pause")
	}
	if err := a.step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.Status().Phase != "held" || rec.Snapshot().Camera.Recording {
		t.Fatalf("manual handoff restarted recording while held: %+v", a.Status())
	}
}

func TestAutomationFullJob(t *testing.T) {
	h := startAutomation(t, &fakeRecorder{}, nil)
	h.send(machine.Status{State: machine.Idle})
	h.send(job(machine.Run, 1, 1))
	// Start clip, then the job's time-lapse.
	h.waitCalls("start:video,stop,start:timelapse_video")
	h.waitPhase("timelapse")

	// Tool change: state Tool with a different target.
	target := 2
	h.send(machine.Status{State: machine.Tool, Progress: []float64{200, 40, 600}, Tool: &machine.ToolStatus{Active: 1, Target: &target}})
	h.waitCalls("start:video,stop,start:timelapse_video,start:video,stop,start:timelapse_video")
	// Finishing the same tool change (number flips) must not add a clip.
	h.send(job(machine.Run, 41, 2))
	time.Sleep(20 * time.Millisecond)

	// Hold pauses, resume restarts.
	h.send(job(machine.Hold, 50, 2))
	h.waitCalls("start:video,stop,start:timelapse_video,start:video,stop,start:timelapse_video,stop")
	h.waitPhase("held")
	h.send(job(machine.Run, 51, 2))
	h.waitCalls("start:video,stop,start:timelapse_video,start:video,stop,start:timelapse_video,stop,start:timelapse_video")

	// Near end clip happens once.
	base := h.rec.Calls()
	h.send(job(machine.Run, 97, 2))
	h.send(job(machine.Run, 98, 2))
	h.waitCalls(base + ",start:video,stop,start:timelapse_video")

	// Job end stops.
	h.send(machine.Status{State: machine.Idle})
	h.waitCalls(base + ",start:video,stop,start:timelapse_video,stop")
	h.waitPhase("idle")
	if st := h.auto.Status(); st.JobActive || st.Clips != 3 {
		t.Fatalf("status = %+v", st)
	}
}

func TestAutomationToolNumberChangeWithoutToolState(t *testing.T) {
	p := DefaultPolicy()
	p.ClipAtStart = false
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	h.send(job(machine.Run, 30, 3))
	h.waitCalls("start:timelapse_video,start:video,stop,start:timelapse_video")
}

func TestAutomationAlarmStops(t *testing.T) {
	p := DefaultPolicy()
	p.ClipSeconds = 0
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	h.send(machine.Status{State: machine.Alarm})
	h.waitCalls("start:timelapse_video,stop")
	if ev := h.auto.Status().LastEvent; !strings.Contains(ev, "alarm") {
		t.Fatalf("last event = %q", ev)
	}
}

func TestAutomationSkipsClipsOnLowBattery(t *testing.T) {
	rec := &fakeRecorder{}
	rec.set(func(c *CameraStatus) { c.BatteryPercent = 20; c.RemainingSpaceMB = 10000 })
	h := startAutomation(t, rec, nil)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	waitFor(t, func() bool { return strings.Contains(h.auto.Status().LastEvent, "clips skipped") })
}

func TestAutomationStopsWhenSDNearlyFull(t *testing.T) {
	rec := &fakeRecorder{}
	p := DefaultPolicy()
	p.ClipSeconds = 0
	h := startAutomation(t, rec, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	rec.set(func(c *CameraStatus) { c.RemainingSpaceMB = 100 })
	h.send(job(machine.Run, 2, 1))
	h.waitCalls("start:timelapse_video,stop")
}

func TestAutomationCaptureFreeSpaceLimitAlsoBlocksClips(t *testing.T) {
	rec := &fakeRecorder{cam: CameraStatus{RemainingSpaceMB: 100}}
	p := DefaultPolicy()
	p.MinClipFreeMB = 0
	a := testAutomation(t, rec, &p, time.Millisecond)
	driveAutomation(t, a, job(machine.Run, 1, 1))
	if got := rec.Calls(); got != "" {
		t.Fatalf("clip bypassed the free space limit: %q", got)
	}
}

func TestAutomationDisabledDoesNothing(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled = false
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.send(job(machine.Run, 98, 2))
	h.send(machine.Status{State: machine.Idle})
	time.Sleep(30 * time.Millisecond)
	if c := h.rec.Calls(); c != "" {
		t.Fatalf("calls = %q", c)
	}
}

func TestAutomationDisableMidJobStopsOwnCapture(t *testing.T) {
	p := DefaultPolicy()
	p.ClipSeconds = 0
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	p.Enabled = false
	if err := h.auto.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	h.waitCalls("start:timelapse_video,stop")
}

func TestAutomationJobEndDuringClipCancelsIt(t *testing.T) {
	p := DefaultPolicy()
	p.ClipSeconds = 120 // 120 ms with the test clip unit
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:video")
	h.send(machine.Status{State: machine.Idle})
	h.waitCalls("start:video,stop")
	time.Sleep(30 * time.Millisecond)
	if c := h.rec.Calls(); c != "start:video,stop" {
		t.Fatalf("time-lapse restarted after job end: %q", c)
	}
}

func TestAutomationKeepCaptureAfterJob(t *testing.T) {
	for _, mode := range []Mode{ModeTimelapseVideo, ModeVideo} {
		t.Run(string(mode), func(t *testing.T) {
			rec := &fakeRecorder{}
			p := DefaultPolicy()
			p.KeepCaptureAfterJob = true
			p.Mode, p.ClipSeconds = mode, 0
			a := testAutomation(t, rec, &p, time.Millisecond)
			driveAutomation(t, a, job(machine.Run, 12, 1))
			driveAutomation(t, a, machine.Status{State: machine.Idle})
			driveAutomation(t, a, machine.Status{State: machine.Idle})
			if got := a.Status(); got.Phase != "idle" || got.JobActive || strings.Contains(got.LastEvent, "stopped") || !rec.Snapshot().Camera.Recording {
				t.Fatalf("status = %+v calls = %q", got, rec.Calls())
			}
		})
	}
}

type endingJobRecorder struct {
	fakeRecorder
	auto *Automation
}

func (r *endingJobRecorder) StartCapture(ctx context.Context, req CaptureRequest) error {
	err := r.fakeRecorder.StartCapture(ctx, req)
	r.auto.Observe(machine.Status{State: machine.Idle})
	return err
}

func TestAutomationKeepWhenJobEndsDuringStart(t *testing.T) {
	for _, mode := range []Mode{ModeTimelapseVideo, ModeVideo} {
		t.Run(string(mode), func(t *testing.T) {
			rec := &endingJobRecorder{}
			p := DefaultPolicy()
			p.Mode, p.KeepCaptureAfterJob = mode, true
			a := testAutomation(t, rec, &p, time.Millisecond)
			rec.auto = a
			driveAutomation(t, a, job(machine.Run, 1, 1))
			driveAutomation(t, a, machine.Status{State: machine.Idle})
			if got := a.Status(); got.Phase != "idle" || got.LastEvent != "job ended" || rec.Calls() != "start:video" {
				t.Fatalf("status = %+v calls = %q", got, rec.Calls())
			}
		})
	}
}

func TestAutomationRunningClipHandoff(t *testing.T) {
	for _, handoff := range []string{"keep after job", "manual", "continuous video"} {
		t.Run(handoff, func(t *testing.T) {
			rec := &fakeRecorder{}
			p := DefaultPolicy()
			p.KeepCaptureAfterJob = true
			a := testAutomation(t, rec, &p, time.Second)
			a.Observe(job(machine.Run, 1, 1))
			done := make(chan error, 1)
			go func() { done <- a.step(t.Context()) }()
			waitFor(t, func() bool { return a.Status().Phase == "clip" })
			var phase string
			switch handoff {
			case "keep after job":
				a.Observe(machine.Status{State: machine.Idle})
				phase = "idle"
			case "manual":
				a.OperatorOverride()
				phase = "manual"
			case "continuous video":
				p.Mode = ModeVideo
				if err := a.SetPolicy(p); err != nil {
					t.Fatal(err)
				}
				phase = "video"
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("clip timer was not cancelled")
			}
			if got := a.Status(); got.Phase != phase || strings.Contains(got.LastEvent, "stopped") || rec.Calls() != "start:video" {
				t.Fatalf("status = %+v calls = %q", got, rec.Calls())
			}
		})
	}
}

func TestPolicyStoreRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	s := NewPolicyStore(filepath.Join(dir, "p.json"))
	p, err := s.Load()
	if err != nil || p != DefaultPolicy() {
		t.Fatalf("defaults = %+v err=%v", p, err)
	}
	p.Mode = ModeTimelapsePhoto
	p.IntervalSeconds = 10
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil || got != p {
		t.Fatalf("round trip = %+v err=%v", got, err)
	}
	bad := p
	bad.IntervalSeconds = 7
	if err := s.Save(bad); err == nil {
		t.Fatal("saved invalid interval")
	}
	bad = p
	bad.ClipSeconds = 2
	if err := s.Save(bad); err == nil {
		t.Fatal("saved 2 s clip")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

// Integration: automation driving the real Manager against the fake camera.
func TestAutomationWithManagerAndFakeCamera(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	p := DefaultPolicy()
	p.ClipSeconds = 5
	h := startAutomation(t, m, &p)
	h.send(job(machine.Run, 1, 1))
	waitFor(t, func() bool {
		flat, rec := cam.State()
		return flat == 13 && rec && h.auto.Status().Phase == "timelapse"
	})
	reqs := strings.Join(cam.Requests(true), "\n")
	if !strings.Contains(reqs, "sub_mode?mode=0&sub_mode=0") || strings.Count(reqs, "shutter?p=1") != 2 {
		t.Fatalf("expected clip then time-lapse:\n%s", reqs)
	}
	h.send(machine.Status{State: machine.Idle})
	waitFor(t, func() bool { _, rec := cam.State(); return !rec })
}

func TestAutomationOperatorOverrideStandsAsideUntilNextJob(t *testing.T) {
	p := DefaultPolicy()
	p.ClipAtStart = false
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	h.auto.OperatorOverride()
	h.waitPhase("manual")
	// Tool change, hold and job end are all ignored while manual.
	h.send(job(machine.Run, 30, 2))
	h.send(job(machine.Hold, 31, 2))
	h.send(job(machine.Run, 98, 2))
	h.send(machine.Status{State: machine.Idle})
	time.Sleep(30 * time.Millisecond)
	// Only the job end acts: it stops the capture still running.
	h.waitCalls("start:timelapse_video,stop")
	// Next job: policy is back.
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video,stop,start:timelapse_video")
}

func TestAutomationIgnoresUnknownMachineState(t *testing.T) {
	p := DefaultPolicy()
	p.ClipAtStart = false
	h := startAutomation(t, &fakeRecorder{}, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	h.send(machine.Status{State: machine.Unknown})
	h.send(job(machine.Run, 5, 1))
	time.Sleep(30 * time.Millisecond)
	if c := h.rec.Calls(); c != "start:timelapse_video" {
		t.Fatalf("link blip disturbed the recording: %q", c)
	}
	if !h.auto.Status().JobActive {
		t.Fatal("job no longer active after link blip")
	}
}

func TestAutomationPolicyChangeMidJobAppliesNow(t *testing.T) {
	p := DefaultPolicy()
	p.ClipAtStart = false
	rec := &fakeRecorder{}
	h := startAutomation(t, rec, &p)
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	// A new interval restarts the capture with it.
	p.IntervalSeconds = 2
	if err := h.auto.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	h.waitCalls("start:timelapse_video,start:timelapse_video")
	// A new mode as well.
	p.Mode = ModeTimelapsePhoto
	if err := h.auto.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	h.waitCalls("start:timelapse_video,start:timelapse_video,start:timelapse_photo")
}

func TestAutomationResumeJobAfterManualStop(t *testing.T) {
	p := DefaultPolicy()
	p.ClipAtStart = false
	rec := &fakeRecorder{}
	h := startAutomation(t, rec, &p)
	if h.auto.ResumeJob() {
		t.Fatal("resumed without a job")
	}
	h.send(job(machine.Run, 1, 1))
	h.waitCalls("start:timelapse_video")
	h.auto.OperatorOverride()
	rec.set(func(c *CameraStatus) { c.Recording = false }) // operator pressed Stop
	h.waitPhase("manual")
	// Saving settings while manual does not take the camera back.
	if err := h.auto.SetPolicy(p); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if c := h.rec.Calls(); c != "start:timelapse_video" {
		t.Fatalf("policy save took over from the operator: %q", c)
	}
	if !h.auto.ResumeJob() {
		t.Fatal("ResumeJob refused")
	}
	h.waitCalls("start:timelapse_video,start:timelapse_video")
	h.waitPhase("timelapse")
}

func TestJobEndStopsACaptureStartedByHand(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled = false
	rec := &fakeRecorder{}
	h := startAutomation(t, rec, &p)
	h.send(job(machine.Run, 1, 1))
	rec.set(func(c *CameraStatus) { c.Recording = true }) // operator pressed record
	h.send(job(machine.Run, 50, 1))
	time.Sleep(20 * time.Millisecond)
	if c := rec.Calls(); c != "" {
		t.Fatalf("acted mid-job: %q", c)
	}
	h.send(machine.Status{State: machine.Idle})
	h.waitCalls("stop")
}

func TestJobEndKeepsCaptureWhenAsked(t *testing.T) {
	p := DefaultPolicy()
	p.Enabled = false
	p.KeepCaptureAfterJob = true
	rec := &fakeRecorder{}
	h := startAutomation(t, rec, &p)
	h.send(job(machine.Run, 1, 1))
	rec.set(func(c *CameraStatus) { c.Recording = true })
	h.send(machine.Status{State: machine.Idle})
	time.Sleep(30 * time.Millisecond)
	if c := rec.Calls(); c != "" {
		t.Fatalf("calls = %q", c)
	}
}
