package actioncam

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
)

// Captured from the real HERO8 (Labs HD8.01.02.51.75), trimmed.
const realStatus = `{"status":{"1":1,"2":2,"6":0,"8":0,"10":0,"13":0,"33":0,"34":5839,"35":1815,"54":14945896,"64":11678,"69":1,"70":44,"82":1,"89":20,"30":"GP50005181"},"settings":{"5":1,"30":5,"59":0}}`

func TestParseStatusRealSample(t *testing.T) {
	st, err := parseStatus([]byte(realStatus))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != ModeTimelapsePhoto || st.FlatMode != 20 {
		t.Fatalf("mode = %q/%d", st.Mode, st.FlatMode)
	}
	if st.Recording || st.Encoding || !st.Ready {
		t.Fatalf("busy flags = %+v", st)
	}
	if st.BatteryPercent != 44 || st.RemainingSpaceMB != 14945 || st.RemainingVideoSec != 1815 {
		t.Fatalf("battery/space = %+v", st)
	}
	if st.TimelapseVideoInterval != 1 || st.TimelapsePhotoInterval != 5 {
		t.Fatalf("intervals = %v/%v", st.TimelapseVideoInterval, st.TimelapsePhotoInterval)
	}
}

func TestParseStatusRejectsGarbage(t *testing.T) {
	for _, body := range []string{"", "{}", `{"status":{}}`, `{"status":{"70":1}}`, "<html>"} {
		if _, err := parseStatus([]byte(body)); err == nil {
			t.Errorf("parseStatus(%q) succeeded", body)
		}
	}
}

func newTestManager(t *testing.T, cam *actioncamtest.Camera, cfg Config) *Manager {
	t.Helper()
	cfg.Host = cam.Host()
	cfg.SettleStep = 5 * time.Millisecond
	cfg.ReachTimeout = 50 * time.Millisecond
	if cfg.SettleTimeout == 0 {
		cfg.SettleTimeout = 2 * time.Second
	}
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestStartCaptureSelectsModeAndInterval(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	ctx := context.Background()

	if err := m.StartCapture(ctx, CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 2}); err != nil {
		t.Fatal(err)
	}
	if flat, rec := cam.State(); flat != 13 || !rec {
		t.Fatalf("after TLV start: flat=%d rec=%v", flat, rec)
	}
	if tlv, _ := cam.Intervals(); tlv != 2 {
		t.Fatalf("TLV interval option = %d, want 2 (2 s)", tlv)
	}
	// Switching to time-lapse photo must stop first and use sub_mode.
	if err := m.StartCapture(ctx, CaptureRequest{Mode: ModeTimelapsePhoto, IntervalSeconds: 10}); err != nil {
		t.Fatal(err)
	}
	if flat, rec := cam.State(); flat != 20 || !rec {
		t.Fatalf("after TLP start: flat=%d rec=%v", flat, rec)
	}
	if _, tlp := cam.Intervals(); tlp != 10 {
		t.Fatalf("TLP interval = %d, want 10", tlp)
	}
	reqs := strings.Join(cam.Requests(true), "\n")
	for _, want := range []string{"sub_mode?mode=0&sub_mode=1", "setting/5/2", "shutter?p=0", "sub_mode?mode=2&sub_mode=1", "setting/30/10"} {
		if !strings.Contains(reqs, want) {
			t.Errorf("missing request %q in\n%s", want, reqs)
		}
	}
	if strings.Contains(reqs, "set_mode") {
		t.Errorf("used set_mode (a no-op on HERO8 Labs firmware):\n%s", reqs)
	}
	if err := m.StopCapture(ctx); err != nil {
		t.Fatal(err)
	}
	if _, rec := cam.State(); rec {
		t.Fatal("still recording after stop")
	}
	snap := m.Snapshot()
	if snap.Link != LinkOnline || snap.Camera == nil || snap.Camera.Busy() || snap.Info == nil || snap.Info.Model != "HERO8 Black" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestStartCaptureSkipsUnchangedSettings(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	// Fake starts in TLP with a 5 s interval: no mode or setting writes.
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeTimelapsePhoto, IntervalSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	for _, r := range cam.Requests(true) {
		if strings.Contains(r, "sub_mode") || strings.Contains(r, "setting/") {
			t.Fatalf("unexpected write %q", r)
		}
	}
}

func TestStartCaptureRejectsBadInput(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: "slomo"}); err == nil {
		t.Fatal("accepted unknown mode")
	}
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 3}); err == nil {
		t.Fatal("accepted 3 s interval")
	}
	if len(cam.Requests(true)) != 0 {
		t.Fatalf("camera was commanded: %v", cam.Requests(true))
	}
}

func TestStopWaitsForEncoding(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.EncodePolls = 3
	m := newTestManager(t, cam, Config{})
	ctx := context.Background()
	if err := m.StartCapture(ctx, CaptureRequest{Mode: ModeVideo}); err != nil {
		t.Fatal(err)
	}
	if err := m.StopCapture(ctx); err != nil {
		t.Fatal(err)
	}
	if snap := m.Snapshot(); snap.Camera.Busy() {
		t.Fatalf("stop returned while camera still busy: %+v", snap.Camera)
	}
}

type fakeLink struct {
	mu      sync.Mutex
	calls   []string
	onWake  func()
	onJoin  func()
	wakeErr error
}

func (f *fakeLink) Wake(context.Context) error {
	f.mu.Lock()
	f.calls = append(f.calls, "wake")
	fn, err := f.onWake, f.wakeErr
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
	return err
}

func (f *fakeLink) Join(context.Context) error {
	f.mu.Lock()
	f.calls = append(f.calls, "join")
	fn := f.onJoin
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (f *fakeLink) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func TestConnectEscalatesToBLEWake(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetDown(true)
	link := &fakeLink{onWake: func() { cam.SetDown(false) }}
	now := time.Date(2026, 12, 4, 13, 5, 9, 0, time.Local)
	m := newTestManager(t, cam, Config{Waker: link, Joiner: link, Now: func() time.Time { return now }})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(link.Calls(), ","); got != "join,wake,join" {
		t.Fatalf("link calls = %s", got)
	}
	if got := cam.DateTime(); got != "p=%1a%0c%04%0d%05%09" {
		t.Fatalf("date_time query = %q", got)
	}
	snap := m.Snapshot()
	if !snap.Enabled || snap.Link != LinkOnline || snap.LastError != "" || !snap.BLEConfigured || !snap.WiFiConfigured {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestConnectReportsWakeFailure(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetDown(true)
	link := &fakeLink{wakeErr: errors.New("ble: camera not found")}
	m := newTestManager(t, cam, Config{Waker: link, Joiner: link})
	err := m.Connect(context.Background())
	if err == nil || !strings.Contains(err.Error(), "camera not found") {
		t.Fatalf("err = %v", err)
	}
	if snap := m.Snapshot(); snap.Link != LinkOffline || !strings.Contains(snap.LastError, "camera not found") {
		t.Fatalf("snapshot = %+v", snap)
	}
	m.Disconnect()
	if snap := m.Snapshot(); snap.Enabled || snap.Link != LinkIdle {
		t.Fatalf("after disconnect = %+v", snap)
	}
}

func TestKeepAliveReconnects(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	link := &fakeLink{onJoin: func() { cam.SetDown(false) }}
	m := newTestManager(t, cam, Config{Joiner: link, PollInterval: 10 * time.Millisecond})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	cam.SetDown(true)
	waitFor(t, func() bool { return len(link.Calls()) > 0 })
	waitFor(t, func() bool { return m.Snapshot().Link == LinkOnline })
}

func TestReadBLEAddressReadsOnlyAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.txt")
	if err := os.WriteFile(path, []byte("d4:32:60:21:19:d8\nGP50005181\nsecret-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, err := ReadBLEAddress(path)
	if err != nil || addr != "D4:32:60:21:19:D8" {
		t.Fatalf("addr=%q err=%v", addr, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.txt")
	_ = os.WriteFile(bad, []byte("secret-password\n"), 0o600)
	_, err = ReadBLEAddress(bad)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("bad file err = %v", err)
	}
}

func TestMediaListAndOpen(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetMedia([]actioncamtest.MediaEntry{
		{Name: "GH010006.MP4", Size: 4, Cre: 1577881078, Body: "mp4!"},
		{Name: "../evil", Size: 1, Cre: 1},
	})
	m := newTestManager(t, cam, Config{})
	if _, err := m.MediaList(context.Background()); err == nil {
		t.Fatal("media list allowed while not connected")
	}
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	files, err := m.MediaList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name != "GH010006.MP4" || files[0].SizeBytes != 4 || files[0].CreatedAt.Year() != 2020 {
		t.Fatalf("files = %+v", files)
	}
	body, _, err := m.OpenMedia(context.Background(), "100GOPRO", "GH010006.MP4")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	buf := make([]byte, 16)
	n, _ := body.Read(buf)
	if string(buf[:n]) != "mp4!" {
		t.Fatalf("body = %q", buf[:n])
	}
	if _, _, err := m.OpenMedia(context.Background(), "100GOPRO", "../x"); err == nil {
		t.Fatal("accepted path traversal")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRecordingElapsedWhenCameraReportsNoCounter(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	var mu sync.Mutex
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.Local)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	m := newTestManager(t, cam, Config{Now: clock})
	ctx := context.Background()
	if err := m.StartCapture(ctx, CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(95 * time.Second)
	mu.Unlock()
	snap, err := m.Refresh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Camera.RecordingSeconds != 95 {
		t.Fatalf("recording seconds = %d, want 95", snap.Camera.RecordingSeconds)
	}
	if err := m.StopCapture(ctx); err != nil {
		t.Fatal(err)
	}
	if snap := m.Snapshot(); snap.Camera.RecordingSeconds != 0 {
		t.Fatalf("after stop = %d", snap.Camera.RecordingSeconds)
	}
}

// A second Start for what the camera already records must not stop and
// restart it: repeated presses used to cut the recording into pieces.
func TestStartCaptureKeepsMatchingRecording(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	ctx := context.Background()
	req := CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 2}
	if err := m.StartCapture(ctx, req); err != nil {
		t.Fatal(err)
	}
	before := len(cam.Requests(true))
	if err := m.StartCapture(ctx, req); err != nil {
		t.Fatal(err)
	}
	for _, r := range cam.Requests(true)[before:] {
		if strings.Contains(r, "shutter") || strings.Contains(r, "sub_mode") || strings.Contains(r, "setting/") {
			t.Fatalf("repeated start touched the camera: %q", r)
		}
	}
	if _, rec := cam.State(); !rec {
		t.Fatal("not recording")
	}
	// A different interval is a new request: it restarts with the new one.
	if err := m.StartCapture(ctx, CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 5}); err != nil {
		t.Fatal(err)
	}
	if tlv, _ := cam.Intervals(); tlv == 2 {
		t.Fatal("interval not changed")
	}
	if m.Starting() {
		t.Fatal("Starting() still true after the calls returned")
	}
}

func TestStartCaptureEndsLivePreviewFirst(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	ctx := context.Background()
	if _, err := m.StartLiveStream(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.StartCapture(ctx, CaptureRequest{Mode: ModeVideo}); err != nil {
		t.Fatal(err)
	}
	if cam.Streaming() {
		t.Fatal("live preview still on after start")
	}
}

// In time-lapse video the HERO8 reports the finished video length in status
// 13; the snapshot must carry real elapsed time instead.
func TestTimelapseVideoRecordingSecondsAreRealTime(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	now := time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC)
	m := newTestManager(t, cam, Config{Now: func() time.Time { return now }})
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	cam.SetProgress(24) // 24 s of video = 12 min at 1 frame/s
	now = now.Add(12 * time.Minute)
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Camera.RecordingSeconds; got != 720 {
		t.Fatalf("recording seconds = %d, want 720", got)
	}
}

func TestKeepAliveLeavesTheLinkAloneWhileMediaStreams(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "GH010006.MP4", Size: 4, Cre: 1577881078, Body: "mp4!"}})
	link := &fakeLink{onJoin: func() { cam.SetDown(false) }}
	m := newTestManager(t, cam, Config{Joiner: link})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	body, _, err := m.OpenMedia(context.Background(), "100GOPRO", "GH010006.MP4")
	if err != nil {
		t.Fatal(err)
	}
	cam.SetDown(true) // status stops answering while the camera serves the file
	for i := 0; i < 5; i++ {
		if err := m.keepAliveLocked(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls := link.Calls(); len(calls) != 0 {
		t.Fatalf("rejoined during a download: %v", calls)
	}
	body.Close()
	body.Close() // a second close must not count the stream twice
	if n := m.streams.Load(); n != 0 {
		t.Fatalf("streams = %d", n)
	}
}

func TestKeepAliveRejoinsOnlyAfterRepeatedMisses(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	link := &fakeLink{onJoin: func() { cam.SetDown(false) }}
	m := newTestManager(t, cam, Config{Joiner: link})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	cam.SetDown(true)
	for i := 1; i < keepAliveMisses; i++ {
		if err := m.keepAliveLocked(context.Background()); err != nil {
			t.Fatal(err)
		}
		if calls := link.Calls(); len(calls) != 0 {
			t.Fatalf("rejoined after %d missed polls: %v", i, calls)
		}
	}
	if err := m.keepAliveLocked(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(link.Calls(), ","); got != "join" {
		t.Fatalf("link calls = %s", got)
	}
}

func TestRunResumesALinkThatAlreadyAnswers(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	link := &fakeLink{}
	m := newTestManager(t, cam, Config{Joiner: link, Waker: link, PollInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool { s := m.Snapshot(); return s.Enabled && s.Link == LinkOnline })
	if calls := link.Calls(); len(calls) != 0 {
		t.Fatalf("joined or woke the camera: %v", calls)
	}
}

func TestRunLeavesAnUnreachableCameraIdle(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	cam.SetDown(true)
	link := &fakeLink{}
	m := newTestManager(t, cam, Config{Joiner: link, Waker: link, PollInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	if s := m.Snapshot(); s.Enabled || s.Link != LinkIdle || len(link.Calls()) != 0 {
		t.Fatalf("snapshot = %+v calls = %v", s, link.Calls())
	}
}
