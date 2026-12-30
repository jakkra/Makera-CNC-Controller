package actioncam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/uwin/cnc-proxy/internal/machine"
)

// PolicyConfig is the operator-editable job recording policy.
type PolicyConfig struct {
	// Enabled lets job state drive the camera.
	Enabled bool `json:"enabled"`
	// Mode and IntervalSeconds select the capture that runs for the whole job.
	Mode            Mode    `json:"mode"`
	IntervalSeconds float64 `json:"interval_seconds"`
	// ClipSeconds is the length of real-time video clips; 0 disables clips.
	ClipSeconds      int  `json:"clip_seconds"`
	ClipAtStart      bool `json:"clip_at_start"`
	ClipAtToolChange bool `json:"clip_at_tool_change"`
	ClipNearEnd      bool `json:"clip_near_end"`
	// NearEndPercent is the job progress at which the end clip is taken.
	NearEndPercent int `json:"near_end_percent"`
	// StopOnHold stops capture while the job is held/paused and resumes it
	// when the job runs again.
	StopOnHold bool `json:"stop_on_hold"`
	// Clips are skipped below these limits so the time-lapse lasts longer.
	MinClipBatteryPercent int `json:"min_clip_battery_percent"`
	MinClipFreeMB         int `json:"min_clip_free_mb"`
	// Capture is stopped below this free space so the SD card never fills
	// mid-file (the camera then may not close the file cleanly).
	MinCaptureFreeMB int `json:"min_capture_free_mb"`
	// KeepCaptureAfterJob leaves a running capture alone when the job ends.
	// By default the end of a job stops any capture the camera is running,
	// also one the operator started by hand and also with Enabled off, so a
	// recording never runs on over an empty machine.
	KeepCaptureAfterJob bool `json:"keep_capture_after_job"`
}

// DefaultPolicy is time-lapse video at 1 s with short clips at job start,
// tool changes and near the end. 1080p video is ~21 GB/h on the HERO8, so a
// 15 s clip costs ~90 MB; a 1 s time-lapse produces 1 min of video per 30
// min of job.
func DefaultPolicy() PolicyConfig {
	return PolicyConfig{
		Enabled:               true,
		Mode:                  ModeTimelapseVideo,
		IntervalSeconds:       1,
		ClipSeconds:           15,
		ClipAtStart:           true,
		ClipAtToolChange:      true,
		ClipNearEnd:           true,
		NearEndPercent:        97,
		StopOnHold:            true,
		MinClipBatteryPercent: 25,
		MinClipFreeMB:         2000,
		MinCaptureFreeMB:      300,
	}
}

// The UI preserves clip preferences when switching to continuous video.
func (p PolicyConfig) clipsEnabled() bool {
	return p.Mode != ModeVideo && p.ClipSeconds > 0
}

// Validate checks a policy before it is stored.
func (p PolicyConfig) Validate() error {
	if _, err := ParseMode(string(p.Mode)); err != nil {
		return err
	}
	if p.Mode != ModeVideo && !ValidInterval(p.IntervalSeconds) {
		return fmt.Errorf("unsupported time-lapse interval %gs", p.IntervalSeconds)
	}
	if p.ClipSeconds != 0 && (p.ClipSeconds < 5 || p.ClipSeconds > 120) {
		return errors.New("clip length must be 0 (off) or 5–120 seconds")
	}
	if p.NearEndPercent < 50 || p.NearEndPercent > 99 {
		return errors.New("near-end clip progress must be 50–99%")
	}
	if p.MinClipBatteryPercent < 0 || p.MinClipBatteryPercent > 100 {
		return errors.New("minimum clip battery must be 0–100%")
	}
	if p.MinClipFreeMB < 0 || p.MinCaptureFreeMB < 0 {
		return errors.New("free space limits must not be negative")
	}
	return nil
}

// PolicyStore persists the policy as JSON with atomic replace.
type PolicyStore struct {
	path string
	mu   sync.Mutex
}

func NewPolicyStore(path string) *PolicyStore { return &PolicyStore{path: path} }

// Load returns the stored policy, or the defaults when none is stored.
func (s *PolicyStore) Load() (PolicyConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultPolicy(), nil
	}
	if err != nil {
		return DefaultPolicy(), err
	}
	p := DefaultPolicy()
	if err := json.Unmarshal(data, &p); err != nil {
		return DefaultPolicy(), fmt.Errorf("action camera policy: %w", err)
	}
	if err := p.Validate(); err != nil {
		return DefaultPolicy(), fmt.Errorf("action camera policy: %w", err)
	}
	return p, nil
}

// Save validates and atomically replaces the stored policy.
func (s *PolicyStore) Save(p PolicyConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".actioncam-policy-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// Recorder is the camera surface the automation drives (a *Manager).
type Recorder interface {
	StartCapture(ctx context.Context, req CaptureRequest) error
	StopCapture(ctx context.Context) error
	Snapshot() Snapshot
}

// AutomationStatus is reported to the UI.
type AutomationStatus struct {
	Policy    PolicyConfig `json:"policy"`
	JobActive bool         `json:"job_active"`
	// Phase is what the automation is doing: idle, timelapse, video, clip, held, manual.
	Phase     string     `json:"phase"`
	LastEvent string     `json:"last_event,omitempty"`
	EventAt   *time.Time `json:"event_at,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Clips     int        `json:"clips"`
}

// Automation turns observed machine status into camera actions. Status
// observation never blocks on the camera: a single worker goroutine owns
// every camera command and reconciles towards the desired state.
type Automation struct {
	rec   Recorder
	store *PolicyStore
	now   func() time.Time
	// clipUnit scales ClipSeconds (tests use milliseconds).
	clipUnit time.Duration
	// MinClipGap suppresses back-to-back clips (e.g. consecutive tool changes).
	minClipGap time.Duration
	retryDelay time.Duration

	mu     sync.Mutex
	policy PolicyConfig
	// observed job state
	jobActive     bool
	held          bool
	toolChanging  bool
	changeClipped bool
	lastTool      int
	haveTool      bool
	nearEndDone   bool
	// desired state
	wantCapture bool
	pendingClip string
	lastClipAt  time.Time
	clipCancel  context.CancelFunc
	// we started the current capture; never stop the operator's own capture
	owns bool
	// manual: the operator issued a camera command during this job; the
	// policy stands aside until the next job starts.
	manual bool
	// stopAfterJob asks the worker to stop whatever capture is running
	// because a job just ended; stopTries bounds its retries.
	stopAfterJob bool
	stopTries    int
	status       AutomationStatus

	signal chan struct{}
}

// OperatorOverride hands the camera to the operator for the rest of the
// current job: pending clips are dropped, a running clip is cancelled and
// the policy no longer starts or stops capture until the next job.
func (a *Automation) OperatorOverride() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.jobActive || !a.policy.Enabled {
		return
	}
	a.manual = true
	a.owns = false
	a.updateCaptureLocked()
	a.status.Phase = "manual"
	a.eventLocked("operator took manual control for this job")
}

// AutomationOptions tunes timing for tests.
type AutomationOptions struct {
	Now        func() time.Time
	ClipUnit   time.Duration
	MinClipGap time.Duration
	RetryDelay time.Duration
}

// NewAutomation loads the stored policy (defaults on error, reported in
// status) and returns an idle automation. Call Run to start it.
func NewAutomation(rec Recorder, store *PolicyStore, opts AutomationOptions) *Automation {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ClipUnit <= 0 {
		opts.ClipUnit = time.Second
	}
	if opts.MinClipGap <= 0 {
		opts.MinClipGap = 90 * time.Second
	}
	if opts.RetryDelay <= 0 {
		opts.RetryDelay = 20 * time.Second
	}
	a := &Automation{rec: rec, store: store, now: opts.Now, clipUnit: opts.ClipUnit, minClipGap: opts.MinClipGap, retryDelay: opts.RetryDelay, signal: make(chan struct{}, 1)}
	p, err := store.Load()
	a.policy = p
	a.status.Phase = "idle"
	if err != nil {
		a.status.LastError = err.Error()
	}
	return a
}

// ResumeJob hands the camera back to job recording after the operator took
// manual control during the current job. It reports whether it did.
func (a *Automation) ResumeJob() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	if !a.jobActive || !a.manual || !a.policy.Enabled {
		a.mu.Unlock()
		return false
	}
	a.manual = false
	a.updateCaptureLocked()
	a.status.Phase = "idle"
	a.eventLocked("operator handed the camera back to job recording")
	a.mu.Unlock()
	a.kick()
	return true
}

// Status returns the automation state.
func (a *Automation) Status() AutomationStatus {
	if a == nil {
		return AutomationStatus{Policy: DefaultPolicy(), Phase: "idle"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.status
	s.Policy = a.policy
	s.JobActive = a.jobActive
	if s.EventAt != nil {
		v := *s.EventAt
		s.EventAt = &v
	}
	return s
}

// Policy returns the active policy.
func (a *Automation) Policy() PolicyConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.policy
}

// SetPolicy stores and activates a new policy. Disabling during a job stops
// the capture the automation started.
func (a *Automation) SetPolicy(p PolicyConfig) error {
	if err := a.store.Save(p); err != nil {
		return err
	}
	a.mu.Lock()
	a.policy = p
	a.updateCaptureLocked()
	a.mu.Unlock()
	a.kick()
	return nil
}

func (a *Automation) updateCaptureLocked() {
	a.wantCapture = a.jobActive && a.policy.Enabled && !a.manual && !(a.held && a.policy.StopOnHold)
	if !a.wantCapture || !a.policy.clipsEnabled() {
		a.pendingClip = ""
		a.cancelClipLocked()
	}
}

func (a *Automation) kick() {
	select {
	case a.signal <- struct{}{}:
	default:
	}
}

func (a *Automation) cancelClipLocked() {
	if a.clipCancel != nil {
		a.clipCancel()
	}
}

func (a *Automation) eventLocked(text string) {
	now := a.now()
	a.status.LastEvent = text
	a.status.EventAt = &now
}

// JobActive reports whether st shows a file job in progress: the firmware
// only reports P:<lines,percent,elapsed> while its player runs a file, so
// MDI moves and jogging (state Run without P) never count as a job.
func JobActive(st machine.Status) bool {
	switch st.State {
	case machine.Run, machine.Hold, machine.Pause, machine.Wait, machine.Tool:
	default:
		return false
	}
	return len(st.Progress) >= 3 && st.Progress[0] > 0
}

func isToolChange(st machine.Status) bool {
	if st.State == machine.Tool {
		return true
	}
	return st.Tool != nil && st.Tool.Target != nil && *st.Tool.Target != st.Tool.Active
}

// Observe folds one machine status into the desired camera state.
func (a *Automation) Observe(st machine.Status) {
	a.mu.Lock()
	defer a.kick()
	defer a.mu.Unlock()
	if st.State == machine.Unknown {
		// A lost or reconnecting machine link says nothing about the job;
		// ending it here would split the recording and add a start clip.
		return
	}
	// Require player progress to start a job. A tool change or pause can
	// temporarily omit it without ending a job we already observed.
	held := st.State == machine.Hold || st.State == machine.Pause
	active := JobActive(st) || (a.jobActive && (held || st.State == machine.Tool || st.State == machine.Wait))
	p := a.policy
	clipsOn := p.clipsEnabled()

	switch {
	case st.State == machine.Alarm && a.jobActive:
		a.endJobLocked("alarm")
		return
	case active && !a.jobActive:
		a.jobActive = true
		a.held = held
		a.nearEndDone = false
		a.changeClipped = false
		a.manual = false
		a.stopAfterJob = false
		a.toolChanging = isToolChange(st)
		a.haveTool = st.Tool != nil
		if st.Tool != nil {
			a.lastTool = st.Tool.Active
		}
		a.status.Clips = 0
		a.updateCaptureLocked()
		if !p.Enabled {
			return
		}
		a.eventLocked("job started")
		if a.wantCapture && clipsOn && p.ClipAtStart {
			a.pendingClip = "job start"
		}
		return
	case !active && a.jobActive:
		a.endJobLocked("job ended")
		return
	case !active:
		return
	}

	// Job in progress.
	if held != a.held {
		a.held = held
		a.updateCaptureLocked()
		if !a.manual && p.Enabled && p.StopOnHold {
			if held {
				a.eventLocked("job held")
			} else {
				a.eventLocked("job resumed")
			}
		}
	}

	changing := isToolChange(st)
	toolChanged := false
	if st.Tool != nil {
		if a.haveTool && st.Tool.Active != a.lastTool {
			toolChanged = true
		}
		a.lastTool = st.Tool.Active
		a.haveTool = true
	}
	// One clip per tool change: at the start of a reported change (state
	// Tool / differing target), or at the tool number flip when the change
	// was never reported as such.
	trigger := false
	if changing && !a.toolChanging {
		trigger = true
		a.changeClipped = true
	}
	if toolChanged {
		if a.changeClipped {
			a.changeClipped = false
		} else {
			trigger = true
		}
	}
	a.toolChanging = changing
	if a.wantCapture && clipsOn && p.ClipAtToolChange && trigger && !a.held {
		a.requestClipLocked("tool change")
	}

	if p.Enabled && !a.manual && clipsOn && p.ClipNearEnd && !a.nearEndDone && len(st.Progress) >= 2 && st.Progress[1] >= float64(p.NearEndPercent) {
		a.nearEndDone = true
		if !a.held {
			a.requestClipLocked("near end")
		}
	}
}

func (a *Automation) requestClipLocked(reason string) {
	if a.pendingClip != "" {
		return
	}
	if !a.lastClipAt.IsZero() && a.now().Sub(a.lastClipAt) < a.minClipGap {
		return
	}
	a.pendingClip = reason
}

func (a *Automation) endJobLocked(event string) {
	a.jobActive = false
	a.held = false
	a.updateCaptureLocked()
	if a.policy.Enabled || a.owns {
		a.eventLocked(event)
	}
	a.stopAfterJob = !a.policy.KeepCaptureAfterJob
	a.stopTries = 0
	if !a.stopAfterJob {
		// Transfer ownership, including a running clip. Cancelling its timer
		// must not stop the shutter or switch back to time-lapse.
		a.owns = false
		a.status.Phase = "idle"
	}
}

// stopAfterJobCapture stops a capture still running after a job ended,
// whoever started it. It acts only on a fresh camera status (link online),
// never wakes or joins the camera for it, and gives up after three tries.
func (a *Automation) stopAfterJobCapture(ctx context.Context) error {
	a.mu.Lock()
	if !a.stopAfterJob || a.wantCapture {
		a.mu.Unlock()
		return nil
	}
	a.stopAfterJob = false
	a.stopTries++
	tries := a.stopTries
	a.mu.Unlock()
	snap := a.rec.Snapshot()
	if snap.Link != LinkOnline || snap.Camera == nil || !snap.Camera.Recording {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err := a.rec.StopCapture(cctx)
	cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		if tries < 3 {
			a.stopAfterJob = true
		}
		return fmt.Errorf("stop capture after job: %w", err)
	}
	a.owns = false
	a.status.LastError = ""
	a.eventLocked("job ended: stopped the running capture")
	return nil
}

// Run consumes machine statuses and drives the camera until ctx ends.
func (a *Automation) Run(ctx context.Context, statuses <-chan machine.Status) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.worker(ctx)
	}()
	defer func() { <-done }()
	for {
		select {
		case <-ctx.Done():
			return
		case st, ok := <-statuses:
			if !ok {
				return
			}
			a.Observe(st)
		}
	}
}

// worker is the only goroutine that issues automation camera commands.
func (a *Automation) worker(ctx context.Context) {
	retry := time.NewTimer(time.Hour)
	retry.Stop()
	defer retry.Stop()
	// After a failure, status-driven kicks wait for the retry timer so an
	// unreachable camera is not hammered on every machine status report.
	backingOff := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.signal:
			if backingOff {
				continue
			}
		case <-retry.C:
			backingOff = false
		}
		if err := a.step(ctx); err != nil && ctx.Err() == nil {
			a.mu.Lock()
			a.status.LastError = err.Error()
			a.mu.Unlock()
			backingOff = true
			retry.Reset(a.retryDelay)
		}
	}
}

// step performs at most one pending clip, then reconciles capture.
func (a *Automation) step(ctx context.Context) error {
	for {
		a.mu.Lock()
		clip := a.pendingClip
		a.pendingClip = ""
		a.mu.Unlock()
		if clip != "" {
			if err := a.runClip(ctx, clip); err != nil {
				return err
			}
			continue
		}
		if err := a.reconcile(ctx); err != nil {
			return err
		}
		return a.stopAfterJobCapture(ctx)
	}
}

func (a *Automation) reconcile(ctx context.Context) error {
	cam := a.rec.Snapshot().Camera
	a.mu.Lock()
	want, owns, p := a.wantCapture, a.owns, a.policy
	a.mu.Unlock()
	if want {
		if reason := captureBlocked(cam, p); reason != "" {
			want = false
			a.mu.Lock()
			if a.status.LastEvent != reason {
				a.eventLocked(reason)
			}
			a.mu.Unlock()
		}
	}
	switch {
	case want:
		phase := "timelapse"
		if p.Mode == ModeVideo {
			phase = "video"
		}
		if owns && cam != nil && cam.Recording && capturing(cam, p) {
			a.mu.Lock()
			if a.wantCapture {
				a.status.Phase = phase
			}
			a.mu.Unlock()
			return nil
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := a.rec.StartCapture(cctx, CaptureRequest{Mode: p.Mode, IntervalSeconds: p.IntervalSeconds})
		cancel()
		if err != nil {
			return fmt.Errorf("start %s: %w", p.Mode, err)
		}
		a.mu.Lock()
		a.startedLocked(phase)
		a.mu.Unlock()
		return nil
	case owns:
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := a.rec.StopCapture(cctx)
		cancel()
		if err != nil {
			return fmt.Errorf("stop capture: %w", err)
		}
		a.mu.Lock()
		a.owns = false
		a.status.LastError = ""
		a.mu.Unlock()
		a.setIdlePhase()
	default:
		a.setIdlePhase()
	}
	return nil
}

func (a *Automation) setIdlePhase() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.jobActive && a.manual {
		a.status.Phase = "manual"
	} else if a.jobActive && a.held && a.policy.Enabled && a.policy.StopOnHold {
		a.status.Phase = "held"
	} else {
		a.status.Phase = "idle"
	}
}

// A start can finish after a hold, job end or manual takeover. Only keep
// ownership if automation still controls the job or owes a stop.
func (a *Automation) startedLocked(phase string) {
	a.owns = !a.manual && (a.jobActive || a.stopAfterJob)
	a.status.LastError = ""
	if a.wantCapture {
		a.status.Phase = phase
	}
}

// capturing reports whether the camera already records what p asks for,
// interval included, so a policy saved mid-job takes effect at once.
func capturing(cam *CameraStatus, p PolicyConfig) bool {
	if p.IntervalSeconds == 0 {
		return cam.Mode == p.Mode
	}
	switch p.Mode {
	case ModeTimelapseVideo:
		return cam.Mode == p.Mode && cam.TimelapseVideoInterval == p.IntervalSeconds
	case ModeTimelapsePhoto:
		return cam.Mode == p.Mode && cam.TimelapsePhotoInterval == p.IntervalSeconds
	}
	return cam.Mode == p.Mode
}

// captureBlocked stops all capture when the SD card is nearly full.
func captureBlocked(cam *CameraStatus, p PolicyConfig) string {
	if cam != nil && cam.RemainingSpaceMB > 0 && cam.RemainingSpaceMB < p.MinCaptureFreeMB {
		return fmt.Sprintf("SD card below %d MB: capture stopped", p.MinCaptureFreeMB)
	}
	return ""
}

func clipBlocked(cam *CameraStatus, p PolicyConfig) string {
	if cam == nil {
		return ""
	}
	if cam.BatteryPercent > 0 && cam.BatteryPercent < p.MinClipBatteryPercent {
		return fmt.Sprintf("battery %d%%: clips skipped", cam.BatteryPercent)
	}
	if cam.RemainingSpaceMB > 0 && cam.RemainingSpaceMB < p.MinClipFreeMB {
		return fmt.Sprintf("SD card %d MB free: clips skipped", cam.RemainingSpaceMB)
	}
	return ""
}

// runClip records a real-time clip; the following reconcile switches back
// to the job's time-lapse mode. A hold or job end cancels the clip early.
func (a *Automation) runClip(ctx context.Context, reason string) error {
	cam := a.rec.Snapshot().Camera
	a.mu.Lock()
	p := a.policy
	if !a.wantCapture || !p.clipsEnabled() || captureBlocked(cam, p) != "" {
		a.mu.Unlock()
		return nil
	}
	if blocked := clipBlocked(cam, p); blocked != "" {
		a.eventLocked(blocked)
		a.mu.Unlock()
		return nil
	}
	clipCtx, cancel := context.WithCancel(ctx)
	a.clipCancel = cancel
	a.lastClipAt = a.now()
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.clipCancel = nil
		a.mu.Unlock()
	}()

	sctx, scancel := context.WithTimeout(ctx, 2*time.Minute)
	err := a.rec.StartCapture(sctx, CaptureRequest{Mode: ModeVideo})
	scancel()
	if err != nil {
		return fmt.Errorf("clip (%s): %w", reason, err)
	}
	a.mu.Lock()
	a.startedLocked("clip")
	if clipCtx.Err() == nil {
		a.status.Clips++
		a.eventLocked("clip: " + reason)
	}
	a.mu.Unlock()
	sleepCtx(clipCtx, time.Duration(p.ClipSeconds)*a.clipUnit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	a.mu.Lock()
	// A manual takeover or keep-after-job releases ownership. Switching to
	// continuous video can simply keep the current file open.
	stop := a.owns && !(a.wantCapture && a.policy.Mode == ModeVideo)
	a.mu.Unlock()
	if !stop {
		return nil
	}
	// Stop explicitly so the clip ends as its own file even when the next
	// step is a stop anyway.
	stctx, stcancel := context.WithTimeout(ctx, 2*time.Minute)
	err = a.rec.StopCapture(stctx)
	stcancel()
	if err != nil {
		return fmt.Errorf("clip (%s) stop: %w", reason, err)
	}
	a.mu.Lock()
	a.owns = false
	a.mu.Unlock()
	return nil
}
