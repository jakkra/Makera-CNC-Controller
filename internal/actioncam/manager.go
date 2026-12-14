package actioncam

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// ErrNotConfigured is returned when no action camera is configured.
var ErrNotConfigured = errors.New("action camera is not configured")

// ErrBusy is returned when another camera command is already running.
var ErrBusy = errors.New("action camera is busy with another command")

// Link states reported in Snapshot.Link.
const (
	LinkIdle       = "idle"       // Sensei is not keeping the camera link up
	LinkConnecting = "connecting" // joining Wi-Fi / waking over BLE
	LinkOnline     = "online"     // last status poll succeeded
	LinkOffline    = "offline"    // keeping the link up, last attempt failed
)

// Transports reported in Snapshot.Transport while online.
const (
	TransportUSB  = "usb"
	TransportWiFi = "wifi"
)

// Config wires a Manager. Host is fixed at process start.
type Config struct {
	Host       string
	HTTPClient *http.Client
	Waker      Waker  // nil: no BLE wake
	Joiner     Joiner // nil: assume the host is already on the camera AP
	// USBDiscover lists gpControl addresses of cameras attached over USB
	// (see DiscoverUSBHosts). A camera answering there is used before the
	// Wi-Fi path. nil disables USB.
	USBDiscover func() []string
	// PollInterval is the keep-alive status poll period (default 5s).
	PollInterval time.Duration
	// SettleStep is the poll period while waiting for a mode or shutter
	// change to take effect (default 300ms).
	SettleStep time.Duration
	// SettleTimeout bounds each wait for the camera to reach a state
	// (default 15s; finalizing a long video can take several seconds).
	SettleTimeout time.Duration
	// ModeTimeout bounds the wait for a mode switch (default 2x
	// SettleTimeout). Over USB at low battery a HERO8 has taken longer than
	// 15s to report the new mode as ready (seen 2026-12-05).
	ModeTimeout time.Duration
	// ReachTimeout bounds the wait for HTTP after a Wi-Fi join (default 8s).
	ReachTimeout time.Duration
	Now          func() time.Time
}

// Snapshot is the cached camera state served to the UI without camera I/O.
type Snapshot struct {
	Configured      bool          `json:"configured"`
	Enabled         bool          `json:"enabled"`
	Link            string        `json:"link"`
	Transport       string        `json:"transport,omitempty"` // usb or wifi while online
	Action          string        `json:"action,omitempty"`
	Info            *Info         `json:"info,omitempty"`
	Camera          *CameraStatus `json:"camera,omitempty"`
	LastPollAt      *time.Time    `json:"last_poll_at,omitempty"`
	LastError       string        `json:"last_error,omitempty"`
	BLEConfigured   bool          `json:"ble_configured"`
	WiFiConfigured  bool          `json:"wifi_configured"`
	USBConfigured   bool          `json:"usb_configured"`
	IntervalChoices []float64     `json:"interval_choices"`
	// PreviewAt is when the preview photo served by Preview was taken.
	PreviewAt *time.Time `json:"preview_at,omitempty"`
}

// DisabledSnapshot is reported when no camera is configured.
func DisabledSnapshot() Snapshot {
	return Snapshot{Link: LinkIdle, IntervalChoices: IntervalChoices()}
}

// CaptureRequest selects what StartCapture records.
type CaptureRequest struct {
	Mode            Mode    `json:"mode"`
	IntervalSeconds float64 `json:"interval_seconds,omitempty"`
}

// Manager owns the camera link and serializes every camera command.
type Manager struct {
	cfg  Config
	wifi *Client

	cmdMu sync.Mutex // one camera command (or poll) at a time

	mu        sync.Mutex
	client    *Client // active path: wifi or a USB client
	transport string  // transport of client
	usb       map[string]*Client
	snap      Snapshot
	online    bool
	failures  int
	// recStart is when a poll first saw the current capture; time-lapse
	// modes report no progress counter (status 13 stays 0).
	recStart time.Time
	preview  Preview
	subs     map[int]chan Snapshot
	nextSub  int
	// starting counts StartCapture calls waiting or running, so a second
	// manual Start is refused instead of queuing behind the first.
	starting atomic.Int32
	// streams counts open SD card media streams. The camera answers status
	// slowly while it serves one, so keep-alive leaves the link alone.
	streams atomic.Int32
	// misses counts consecutive failed keep-alive polls on a live Wi-Fi
	// link; only keepAliveMisses in a row trigger a reconnect. Guarded by
	// cmdMu.
	misses int
}

// keepAliveMisses is how many keep-alive polls in a row may fail before the
// link is rebuilt. Rebuilding means "nmcli connection up", which drops the
// association and with it every transfer in flight, so one slow answer must
// not trigger it (seen 2026-12-14: about 50 rejoins an hour while media
// downloaded).
const keepAliveMisses = 3

// Starting reports whether a StartCapture is waiting or running.
func (m *Manager) Starting() bool {
	return m != nil && m.starting.Load() > 0
}

// New validates cfg and returns a Manager. Call Run to start keep-alive.
func New(cfg Config) (*Manager, error) {
	client, err := NewClient(cfg.Host, cfg.HTTPClient)
	if err != nil {
		return nil, err
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second
	}
	if cfg.SettleStep <= 0 {
		cfg.SettleStep = 300 * time.Millisecond
	}
	if cfg.SettleTimeout <= 0 {
		cfg.SettleTimeout = 15 * time.Second
	}
	if cfg.ModeTimeout <= 0 {
		cfg.ModeTimeout = 2 * cfg.SettleTimeout
	}
	if cfg.ReachTimeout <= 0 {
		cfg.ReachTimeout = 8 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	m := &Manager{cfg: cfg, wifi: client, client: client, transport: TransportWiFi, usb: map[string]*Client{}}
	m.snap = Snapshot{
		Configured:      true,
		Link:            LinkIdle,
		BLEConfigured:   cfg.Waker != nil,
		WiFiConfigured:  cfg.Joiner != nil,
		USBConfigured:   cfg.USBDiscover != nil,
		IntervalChoices: IntervalChoices(),
	}
	return m, nil
}

// Snapshot returns the cached state. It never performs camera I/O.
func (m *Manager) Snapshot() Snapshot {
	if m == nil {
		return DisabledSnapshot()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapLocked()
}

func (m *Manager) snapLocked() Snapshot {
	s := m.snap
	if s.Info != nil {
		v := *s.Info
		s.Info = &v
	}
	if s.Camera != nil {
		v := *s.Camera
		s.Camera = &v
	}
	if s.LastPollAt != nil {
		v := *s.LastPollAt
		s.LastPollAt = &v
	}
	if s.PreviewAt != nil {
		v := *s.PreviewAt
		s.PreviewAt = &v
	}
	s.IntervalChoices = IntervalChoices()
	return s
}

// Subscribe delivers snapshots after every change. Slow readers miss
// intermediate snapshots, never the latest one.
func (m *Manager) Subscribe() (<-chan Snapshot, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.subs == nil {
		m.subs = map[int]chan Snapshot{}
	}
	id := m.nextSub
	m.nextSub++
	ch := make(chan Snapshot, 1)
	m.subs[id] = ch
	return ch, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if c, ok := m.subs[id]; ok {
			delete(m.subs, id)
			close(c)
		}
	}
}

func (m *Manager) update(fn func(*Snapshot)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(&m.snap)
	snap := m.snapLocked()
	for _, ch := range m.subs {
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- snap:
		default:
		}
	}
}

// Run keeps the link up while enabled, polling status every PollInterval
// and reconnecting with backoff after failures.
func (m *Manager) Run(ctx context.Context) {
	m.resumeIfReachable(ctx)
	timer := time.NewTimer(m.cfg.PollInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		delay := m.cfg.PollInterval
		if m.Snapshot().Enabled && m.cmdMu.TryLock() {
			err := m.keepAliveLocked(ctx)
			m.cmdMu.Unlock()
			if err != nil {
				m.mu.Lock()
				m.failures++
				n := m.failures
				m.mu.Unlock()
				// 5s, 10s, 20s ... capped at 60s between reconnect attempts.
				delay = m.cfg.PollInterval << min(n-1, 4)
				if delay > time.Minute {
					delay = time.Minute
				}
			} else {
				m.mu.Lock()
				m.failures = 0
				m.mu.Unlock()
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
	}
}

// resumeIfReachable turns keep-alive back on after a Sensei restart when the
// camera already answers (over USB or the Wi-Fi the host is on), without
// joining its AP or waking it. A restart mid-job otherwise leaves the link
// idle, and the job-end stop would not see a capture that is running.
func (m *Manager) resumeIfReachable(ctx context.Context) {
	if m.Snapshot().Enabled || !m.cmdMu.TryLock() {
		return
	}
	defer m.cmdMu.Unlock()
	if c := m.findUSBLocked(ctx); c != nil {
		m.update(func(s *Snapshot) { s.Enabled = true })
		m.markOnlineLocked(ctx, c, TransportUSB)
		return
	}
	if _, err := m.pollWithLocked(ctx, m.wifi, 3*time.Second); err != nil {
		m.update(func(s *Snapshot) { s.Link = LinkIdle })
		return
	}
	m.update(func(s *Snapshot) { s.Enabled = true })
	m.mu.Lock()
	m.transport = TransportWiFi
	m.mu.Unlock()
	m.markOnlineLocked(ctx, m.wifi, TransportWiFi)
}

// Connect enables keep-alive and brings the link up now (Wi-Fi join, BLE
// wake when the camera AP is not reachable).
func (m *Manager) Connect(ctx context.Context) error {
	if m == nil {
		return ErrNotConfigured
	}
	m.update(func(s *Snapshot) { s.Enabled = true })
	if !m.cmdMu.TryLock() {
		return ErrBusy
	}
	defer m.cmdMu.Unlock()
	return m.ensureOnlineLocked(ctx)
}

// Disconnect stops keep-alive polling. The camera keeps its current state;
// Sensei just stops talking to it.
func (m *Manager) Disconnect() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.online = false
	m.mu.Unlock()
	m.update(func(s *Snapshot) { s.Enabled = false; s.Link = LinkIdle; s.Transport = ""; s.Action = "" })
}

func (m *Manager) setAction(action string) {
	m.update(func(s *Snapshot) { s.Action = action })
}

func (m *Manager) recordError(err error) {
	m.update(func(s *Snapshot) {
		if err == nil {
			s.LastError = ""
		} else {
			s.LastError = err.Error()
		}
	})
}

// cli returns the client of the active path.
func (m *Manager) cli() *Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.client
}

// pollLocked reads status once over the active path and caches it.
func (m *Manager) pollLocked(ctx context.Context) (CameraStatus, error) {
	return m.pollWithLocked(ctx, m.cli(), 4*time.Second)
}

// pollWithLocked reads status over c; only a successful read is cached.
func (m *Manager) pollWithLocked(ctx context.Context, c *Client, timeout time.Duration) (CameraStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	st, err := c.Status(ctx)
	if err != nil {
		return CameraStatus{}, err
	}
	now := m.cfg.Now()
	m.mu.Lock()
	if st.Recording {
		// Status 13 is real time only in video mode. In time-lapse video a
		// HERO8 reports the length of the finished video so far (seen
		// 2026-12-13: 26 s over 12 min at one frame a second), and in
		// time-lapse photo it stays 0. Count real time from when capture was
		// first seen; a time-lapse video already running when Sensei starts
		// is dated back from its video length.
		if m.recStart.IsZero() {
			m.recStart = now
			if st.Mode == ModeTimelapseVideo && st.RecordingSeconds > 0 && st.TimelapseVideoInterval > 0 {
				elapsed := float64(st.RecordingSeconds) * timelapseFPS * st.TimelapseVideoInterval
				m.recStart = now.Add(-time.Duration(elapsed * float64(time.Second)))
			}
		}
		if st.Mode != ModeVideo || st.RecordingSeconds == 0 {
			st.RecordingSeconds = int(now.Sub(m.recStart) / time.Second)
		}
	} else {
		m.recStart = time.Time{}
	}
	m.mu.Unlock()
	m.update(func(s *Snapshot) {
		v := st
		s.Camera = &v
		s.LastPollAt = &now
		s.Link = LinkOnline
	})
	return st, nil
}

// keepAliveLocked is one keep-alive tick. It leaves the link alone while
// media streams, and tolerates a few slow polls on a live Wi-Fi link before
// escalating to ensureOnlineLocked, which rejoins the AP.
func (m *Manager) keepAliveLocked(ctx context.Context) error {
	if m.streams.Load() > 0 {
		return nil
	}
	m.mu.Lock()
	wifiUp := m.online && m.transport == TransportWiFi
	m.mu.Unlock()
	if wifiUp {
		if c := m.findUSBLocked(ctx); c != nil {
			m.misses = 0
			m.markOnlineLocked(ctx, c, TransportUSB)
			return nil
		}
		if _, err := m.pollLocked(ctx); err == nil {
			m.misses = 0
			return nil
		}
		m.misses++
		if m.misses < keepAliveMisses {
			return nil
		}
	}
	m.misses = 0
	return m.ensureOnlineLocked(ctx)
}

// ensureOnlineLocked verifies the camera answers: over USB when a camera is
// attached there, otherwise over Wi-Fi, escalating through Wi-Fi join and
// BLE wake. A USB camera is picked up (and dropped) on the next call.
func (m *Manager) ensureOnlineLocked(ctx context.Context) error {
	if c := m.findUSBLocked(ctx); c != nil {
		m.markOnlineLocked(ctx, c, TransportUSB)
		return nil
	}
	m.mu.Lock()
	if m.transport != TransportWiFi {
		m.client, m.transport, m.online = m.wifi, TransportWiFi, false
	}
	m.mu.Unlock()
	if _, err := m.pollLocked(ctx); err == nil {
		m.markOnlineLocked(ctx, m.wifi, TransportWiFi)
		return nil
	}
	m.mu.Lock()
	m.online = false
	m.mu.Unlock()
	m.update(func(s *Snapshot) { s.Link = LinkConnecting; s.Transport = ""; s.Action = "connecting" })
	defer m.setAction("")

	err := m.reconnectLocked(ctx)
	if err != nil {
		m.update(func(s *Snapshot) { s.Link = LinkOffline })
		m.recordError(err)
		return err
	}
	m.markOnlineLocked(ctx, m.wifi, TransportWiFi)
	return nil
}

// findUSBLocked returns a client for a USB-attached camera that answers a
// status read (which also caches that status), or nil.
func (m *Manager) findUSBLocked(ctx context.Context) *Client {
	if m.cfg.USBDiscover == nil {
		return nil
	}
	for _, host := range m.cfg.USBDiscover() {
		m.mu.Lock()
		c := m.usb[host]
		m.mu.Unlock()
		if c == nil {
			var err error
			if c, err = NewClient(host, m.cfg.HTTPClient); err != nil {
				continue
			}
			m.mu.Lock()
			m.usb[host] = c
			m.mu.Unlock()
		}
		if _, err := m.pollWithLocked(ctx, c, 2*time.Second); err == nil {
			return c
		}
	}
	return nil
}

// markOnlineLocked makes c the active path. A new link or a change of path
// refreshes identity and clock.
func (m *Manager) markOnlineLocked(ctx context.Context, c *Client, transport string) {
	m.mu.Lock()
	fresh := !m.online || m.client != c
	m.client, m.transport, m.online = c, transport, true
	m.mu.Unlock()
	m.update(func(s *Snapshot) { s.Transport = transport })
	if fresh {
		m.onFreshLinkLocked(ctx)
	}
	m.recordError(nil)
}

func (m *Manager) reconnectLocked(ctx context.Context) error {
	var joinErr error
	if m.cfg.Joiner != nil {
		jctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		joinErr = m.cfg.Joiner.Join(jctx)
		cancel()
		if joinErr == nil {
			if _, err := m.waitReachableLocked(ctx, m.cfg.ReachTimeout); err == nil {
				return nil
			}
		}
	}
	if m.cfg.Waker == nil {
		if joinErr != nil {
			return joinErr
		}
		return errors.New("camera did not answer on its Wi-Fi address")
	}
	m.setAction("waking")
	wctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	err := m.cfg.Waker.Wake(wctx)
	cancel()
	if err != nil {
		return err
	}
	m.setAction("connecting")
	if m.cfg.Joiner != nil {
		// The AP needs a few seconds to start beaconing after BLE enables it.
		deadline := time.Now().Add(40 * time.Second)
		for {
			jctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			joinErr = m.cfg.Joiner.Join(jctx)
			cancel()
			if joinErr == nil || time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			if !sleepCtx(ctx, 3*time.Second) {
				return ctx.Err()
			}
		}
		if joinErr != nil {
			return joinErr
		}
	}
	_, err = m.waitReachableLocked(ctx, 15*time.Second)
	return err
}

func (m *Manager) waitReachableLocked(ctx context.Context, timeout time.Duration) (CameraStatus, error) {
	deadline := time.Now().Add(timeout)
	for {
		st, err := m.pollLocked(ctx)
		if err == nil {
			return st, nil
		}
		if time.Now().After(deadline) {
			return CameraStatus{}, fmt.Errorf("camera did not answer on its Wi-Fi address: %w", err)
		}
		if !sleepCtx(ctx, time.Second) {
			return CameraStatus{}, ctx.Err()
		}
	}
}

// onFreshLinkLocked refreshes identity and sets the camera clock after a
// (re)connect, so SD file times line up with job history. Best effort.
func (m *Manager) onFreshLinkLocked(ctx context.Context) {
	ictx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c := m.cli()
	if info, err := c.Info(ictx); err == nil {
		m.update(func(s *Snapshot) { s.Info = &info })
	}
	if st := m.Snapshot().Camera; st != nil && st.Busy() {
		return // never touch the clock (or webcam mode) mid-capture
	}
	if m.Snapshot().Transport == TransportUSB {
		_ = c.WebcamExit(ictx)
	}
	_ = c.SetDateTime(ictx, m.cfg.Now())
}

// Refresh polls the camera now (for an explicit UI refresh).
func (m *Manager) Refresh(ctx context.Context) (Snapshot, error) {
	if m == nil {
		return DisabledSnapshot(), ErrNotConfigured
	}
	if !m.cmdMu.TryLock() {
		return m.Snapshot(), ErrBusy
	}
	defer m.cmdMu.Unlock()
	_, err := m.pollLocked(ctx)
	if err != nil {
		m.recordError(err)
	}
	return m.Snapshot(), err
}

// StartCapture brings the link up, stops any running capture, selects the
// mode and interval, starts the shutter and verifies the camera is capturing.
func (m *Manager) StartCapture(ctx context.Context, req CaptureRequest) error {
	if m == nil {
		return ErrNotConfigured
	}
	if _, err := ParseMode(string(req.Mode)); err != nil {
		return err
	}
	if req.Mode != ModeVideo && req.IntervalSeconds != 0 && !ValidInterval(req.IntervalSeconds) {
		return fmt.Errorf("unsupported time-lapse interval %gs", req.IntervalSeconds)
	}
	m.update(func(s *Snapshot) { s.Enabled = true })
	m.starting.Add(1)
	defer m.starting.Add(-1)
	began := time.Now()
	m.cmdMu.Lock()
	defer m.cmdMu.Unlock()
	err := m.startLocked(ctx, req)
	m.recordError(err)
	took := time.Since(began).Round(100 * time.Millisecond)
	if err != nil {
		log.Printf("actioncam: start %s failed after %s: %v", req.Mode, took, err)
	} else {
		log.Printf("actioncam: start %s ok after %s (%s)", req.Mode, took, m.Snapshot().Transport)
	}
	return err
}

// alreadyCapturing reports whether st records exactly what req asks for, so
// a repeated Start leaves the running file alone instead of restarting it.
func alreadyCapturing(st CameraStatus, req CaptureRequest) bool {
	if !st.Recording || st.Mode != req.Mode {
		return false
	}
	switch req.Mode {
	case ModeTimelapseVideo:
		return req.IntervalSeconds == 0 || st.TimelapseVideoInterval == req.IntervalSeconds
	case ModeTimelapsePhoto:
		return req.IntervalSeconds == 0 || st.TimelapsePhotoInterval == req.IntervalSeconds
	default:
		return true
	}
}

// timelapseFPS is the frame rate a HERO8 builds time-lapse video at.
const timelapseFPS = 30

// shutterAttempts bounds shutter retries. A HERO8 answers 500 while it is
// still leaving USB webcam or live preview mode, or settling after a mode
// switch at low battery.
const shutterAttempts = 4

func (m *Manager) startLocked(ctx context.Context, req CaptureRequest) error {
	if err := m.ensureOnlineLocked(ctx); err != nil {
		return err
	}
	defer m.setAction("")
	st, err := m.pollLocked(ctx)
	if err != nil {
		return err
	}
	if alreadyCapturing(st, req) {
		return nil
	}
	if st.Busy() {
		m.setAction("stopping")
		if st, err = m.stopIfBusyLocked(ctx); err != nil {
			return err
		}
	}
	// A live preview (Wi-Fi stream or USB webcam) makes the camera slow to
	// switch mode and refuse the shutter. Recording ends the live view
	// anyway, so end it first. Best effort.
	m.setAction("starting")
	_ = m.cli().LiveStream(ctx, false)
	if m.Snapshot().Transport == TransportUSB {
		_ = m.cli().WebcamExit(ctx)
	}
	if st.Mode != req.Mode {
		m.setAction("mode")
		if err := m.cli().SelectMode(ctx, req.Mode); err != nil {
			return err
		}
		if st, err = m.waitModeLocked(ctx, req.Mode); err != nil {
			return err
		}
	}
	if req.Mode != ModeVideo && req.IntervalSeconds != 0 {
		current := st.TimelapseVideoInterval
		if req.Mode == ModeTimelapsePhoto {
			current = st.TimelapsePhotoInterval
		}
		if current != req.IntervalSeconds {
			m.setAction("interval")
			if err := m.cli().SetInterval(ctx, req.Mode, req.IntervalSeconds); err != nil {
				return err
			}
		}
	}
	m.setAction("shutter")
	for attempt := 1; ; attempt++ {
		err := m.cli().Shutter(ctx, true)
		if err == nil {
			break
		}
		if attempt >= shutterAttempts {
			return fmt.Errorf("camera refused the shutter %d times: %w", attempt, err)
		}
		log.Printf("actioncam: shutter attempt %d refused: %v", attempt, err)
		// Over USB a webcam preview opened since the link came up blocks
		// the shutter until the camera leaves webcam mode.
		if m.Snapshot().Transport == TransportUSB {
			_ = m.cli().WebcamExit(ctx)
		}
		if !sleepCtx(ctx, time.Duration(3*attempt)*m.cfg.SettleStep) {
			return ctx.Err()
		}
	}
	m.setAction("confirm")
	_, err = m.waitLocked(ctx, "capture start", func(s CameraStatus) bool { return s.Recording })
	return err
}

// StopCapture stops capture and waits until the file is finalized.
func (m *Manager) StopCapture(ctx context.Context) error {
	if m == nil {
		return ErrNotConfigured
	}
	m.cmdMu.Lock()
	defer m.cmdMu.Unlock()
	if err := m.ensureOnlineLocked(ctx); err != nil {
		m.recordError(err)
		return err
	}
	m.setAction("stopping")
	defer m.setAction("")
	began := time.Now()
	_, err := m.stopIfBusyLocked(ctx)
	m.recordError(err)
	took := time.Since(began).Round(100 * time.Millisecond)
	if err != nil {
		log.Printf("actioncam: stop failed after %s: %v", took, err)
	} else {
		log.Printf("actioncam: stop ok after %s", took)
	}
	return err
}

func (m *Manager) stopIfBusyLocked(ctx context.Context) (CameraStatus, error) {
	st, err := m.pollLocked(ctx)
	if err != nil {
		return st, err
	}
	if st.Recording {
		if err := m.cli().Shutter(ctx, false); err != nil {
			return st, err
		}
	}
	if st.Busy() {
		return m.waitLocked(ctx, "capture stop", func(s CameraStatus) bool { return !s.Busy() && s.Ready })
	}
	return st, nil
}

func (m *Manager) waitModeLocked(ctx context.Context, mode Mode) (CameraStatus, error) {
	return m.waitForLocked(ctx, "mode change", m.cfg.ModeTimeout, func(s CameraStatus) bool { return s.Mode == mode && s.Ready })
}

func (m *Manager) waitLocked(ctx context.Context, what string, done func(CameraStatus) bool) (CameraStatus, error) {
	return m.waitForLocked(ctx, what, m.cfg.SettleTimeout, done)
}

func (m *Manager) waitForLocked(ctx context.Context, what string, timeout time.Duration, done func(CameraStatus) bool) (CameraStatus, error) {
	deadline := time.Now().Add(timeout)
	var last CameraStatus
	for {
		st, err := m.pollLocked(ctx)
		if err == nil {
			last = st
			if done(st) {
				return st, nil
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return last, fmt.Errorf("camera %s: %w", what, err)
			}
			return last, fmt.Errorf("camera %s did not complete within %s", what, timeout)
		}
		if !sleepCtx(ctx, m.cfg.SettleStep) {
			return last, ctx.Err()
		}
	}
}

// MediaList lists SD card files.
func (m *Manager) MediaList(ctx context.Context) ([]MediaFile, error) {
	if m == nil {
		return nil, ErrNotConfigured
	}
	if !m.Snapshot().Enabled {
		return nil, errors.New("action camera is not connected")
	}
	return m.cli().MediaList(ctx)
}

// MediaRef names one SD card file.
type MediaRef struct {
	Folder string `json:"folder"`
	Name   string `json:"name"`
}

// DeleteMedia deletes the SD card files the user picked, in order, and
// reports how many went before any error. It refuses while the camera
// captures, since one of them could be the file being written. Sensei calls
// this only on an explicit request; automation never deletes.
func (m *Manager) DeleteMedia(ctx context.Context, files []MediaRef) (int, error) {
	if m == nil {
		return 0, ErrNotConfigured
	}
	for _, f := range files {
		if !safeMediaName(f.Folder) || !safeMediaName(f.Name) {
			return 0, ErrInvalidMediaPath
		}
	}
	m.cmdMu.Lock()
	defer m.cmdMu.Unlock()
	n, err := m.deleteLocked(ctx, files)
	m.recordError(err)
	return n, err
}

func (m *Manager) deleteLocked(ctx context.Context, files []MediaRef) (int, error) {
	if err := m.ensureOnlineLocked(ctx); err != nil {
		return 0, err
	}
	m.setAction("delete")
	defer m.setAction("")
	st, err := m.pollLocked(ctx)
	if err != nil {
		return 0, err
	}
	if st.Busy() {
		return 0, ErrRecording
	}
	c := m.cli()
	for i, f := range files {
		if err := c.DeleteMedia(ctx, f.Folder, f.Name); err != nil {
			return i, fmt.Errorf("delete %s: %w", f.Name, err)
		}
	}
	return len(files), nil
}

// OpenMediaRange streams one SD card file or a byte range of it. Like
// OpenMedia it does not take the command lock.
func (m *Manager) OpenMediaRange(ctx context.Context, folder, name, rangeHeader string) (*MediaStream, error) {
	if m == nil {
		return nil, ErrNotConfigured
	}
	ms, err := m.cli().OpenMediaRange(ctx, folder, name, rangeHeader)
	if err != nil {
		return nil, err
	}
	ms.Body = m.trackStream(ms.Body)
	return ms, nil
}

// OpenMedia streams one SD card file. It does not take the command lock:
// the camera serves media on a separate port and downloads can be long.
func (m *Manager) OpenMedia(ctx context.Context, folder, name string) (io.ReadCloser, int64, error) {
	if m == nil {
		return nil, 0, ErrNotConfigured
	}
	body, n, err := m.cli().OpenMedia(ctx, folder, name)
	if err != nil {
		return nil, 0, err
	}
	return m.trackStream(body), n, nil
}

// trackStream counts body as an open media stream until it is closed.
func (m *Manager) trackStream(body io.ReadCloser) io.ReadCloser {
	m.streams.Add(1)
	return &trackedStream{ReadCloser: body, done: func() { m.streams.Add(-1) }}
}

type trackedStream struct {
	io.ReadCloser
	once sync.Once
	done func()
}

func (t *trackedStream) Close() error {
	err := t.ReadCloser.Close()
	t.once.Do(t.done)
	return err
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
