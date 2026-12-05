package actioncam

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
)

func TestPreviewTakesPhotoAndRestoresMode(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	now := time.Date(2026, 12, 5, 19, 0, 0, 0, time.Local)
	m := newTestManager(t, cam, Config{Now: func() time.Time { return now }})
	if _, err := m.Preview(); !errors.Is(err, ErrNoPreview) {
		t.Fatalf("before any preview: %v", err)
	}
	if err := m.TakePreview(context.Background()); err != nil {
		t.Fatal(err)
	}
	p, err := m.Preview()
	if err != nil {
		t.Fatal(err)
	}
	if string(p.JPEG) != actioncamtest.PhotoJPEG || p.Name != "GOPR0101.JPG" || !p.At.Equal(now) {
		t.Fatalf("preview = %q %s %s", p.JPEG, p.Name, p.At)
	}
	if flat, rec := cam.State(); flat != 20 || rec {
		t.Fatalf("camera left in flat mode %d recording=%t, want time-lapse photo (20) idle", flat, rec)
	}
	if snap := m.Snapshot(); snap.PreviewAt == nil || !snap.PreviewAt.Equal(now) || snap.LastError != "" {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestShrinkJPEG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2600, 1950))
	for i := range src.Pix {
		src.Pix[i] = 0x80
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	small, err := shrinkJPEG(buf.Bytes(), 1280)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(small))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 866 || b.Dy() != 650 {
		t.Fatalf("shrunk to %v, want 866x650", b)
	}
	if r, _, _, _ := img.At(433, 325).RGBA(); r>>8 < 0x78 || r>>8 > 0x88 {
		t.Fatalf("pixel value %#x, want about 0x80", r>>8)
	}
	tiny, _ := shrinkJPEG(small, 1280)
	if !bytes.Equal(tiny, small) {
		t.Fatal("a small image was re-encoded")
	}
}

func TestPreviewRefusedWhileRecording(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	if err := m.TakePreview(context.Background()); !errors.Is(err, ErrRecording) {
		t.Fatalf("err = %v", err)
	}
	if _, rec := cam.State(); !rec {
		t.Fatal("preview attempt stopped the capture")
	}
	for _, r := range cam.Requests(true) {
		if strings.Contains(r, "sub_mode?mode=1&sub_mode=1") {
			t.Fatalf("mode switched during capture: %v", cam.Requests(true))
		}
	}
}

func TestModeSwitchUsesModeTimeout(t *testing.T) {
	m, err := New(Config{Host: "127.0.0.1:1", SettleTimeout: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if m.cfg.ModeTimeout != 30*time.Second {
		t.Fatalf("ModeTimeout = %s, want 30s", m.cfg.ModeTimeout)
	}
}
