package actioncam

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
)

// mpjpegFrame frames one JPEG the way ffmpeg's mpjpeg muxer does.
func mpjpegFrame(jpeg []byte) []byte {
	return append([]byte(fmt.Sprintf("--ffmpeg\r\nContent-type: image/jpeg\r\nContent-length: %d\r\n\r\n", len(jpeg))), append(jpeg, '\r', '\n')...)
}

// pipeDecoder is a LiveDecoder whose output the test writes.
type pipeDecoder struct {
	starts chan *io.PipeWriter
}

func newPipeDecoder() *pipeDecoder { return &pipeDecoder{starts: make(chan *io.PipeWriter, 4)} }

func (p *pipeDecoder) decode(ctx context.Context, port int) (io.ReadCloser, error) {
	r, w := io.Pipe()
	p.starts <- w
	return r, nil
}

func (p *pipeDecoder) next(t *testing.T) *io.PipeWriter {
	t.Helper()
	select {
	case w := <-p.starts:
		return w
	case <-time.After(5 * time.Second):
		t.Fatal("decoder never started")
		return nil
	}
}

func testLive(m *Manager, dec *pipeDecoder) *Live {
	return NewLive(m, LiveConfig{Decoder: dec.decode, Port: 9, KeepAlive: 50 * time.Millisecond, Linger: 50 * time.Millisecond, FirstFrame: 2 * time.Second, NoFrame: 2 * time.Second})
}

func waitLive(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReadMPJPEGSplitsFfmpegFrames(t *testing.T) {
	var stream bytes.Buffer
	stream.Write(mpjpegFrame([]byte("\xff\xd8one\xff\xd9")))
	stream.Write(mpjpegFrame([]byte("\xff\xd8two\r\n\r\n--ffmpeg\xff\xd9")))
	var got []string
	err := readMPJPEG(&stream, func(f []byte) { got = append(got, string(f)) })
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
	if len(got) != 2 || got[0] != "\xff\xd8one\xff\xd9" || got[1] != "\xff\xd8two\r\n\r\n--ffmpeg\xff\xd9" {
		t.Fatalf("frames = %q", got)
	}
}

func TestLiveSharesOneStreamAndStopsItWhenNobodyWatches(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	dec := newPipeDecoder()
	live := testLive(m, dec)

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan string, 8)
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			done <- live.Watch(ctx, func(f []byte) error { got <- string(f); return nil })
		}()
	}
	w := dec.next(t)
	waitLive(t, "two viewers", func() bool { live.mu.Lock(); defer live.mu.Unlock(); return len(live.subs) == 2 })
	if _, err := w.Write(mpjpegFrame([]byte("frame-1"))); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case f := <-got:
			if f != "frame-1" {
				t.Fatalf("frame %q", f)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("viewer got no frame")
		}
	}
	select {
	case <-dec.starts:
		t.Fatal("second viewer started a second decoder")
	default:
	}
	if !cam.Streaming() {
		t.Fatal("camera was not asked to stream")
	}
	cancel()
	for i := 0; i < 2; i++ {
		<-done
	}
	waitLive(t, "stream stop", func() bool { return !cam.Streaming() })
	var cmds []string
	for _, r := range cam.Requests(true) {
		if strings.HasPrefix(r, "/gp/gpControl/execute") {
			cmds = append(cmds, r)
		}
	}
	want := []string{"/gp/gpControl/execute?p1=gpStream&c1=restart", "/gp/gpControl/execute?p1=gpStream&c1=stop"}
	if fmt.Sprint(cmds) != fmt.Sprint(want) {
		t.Fatalf("stream commands = %v, want %v", cmds, want)
	}
}

func TestLiveRefusedWhileRecording(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeVideo}); err != nil {
		t.Fatal(err)
	}
	live := testLive(m, newPipeDecoder())
	err := live.Watch(context.Background(), func([]byte) error { return nil })
	if !errors.Is(err, ErrLiveRecording) {
		t.Fatalf("err = %v", err)
	}
	if cam.Streaming() {
		t.Fatal("stream started while recording")
	}
}

func TestLiveEndsWhenRecordingStarts(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	dec := newPipeDecoder()
	live := testLive(m, dec)
	done := make(chan error, 1)
	frames := make(chan struct{}, 1)
	go func() {
		done <- live.Watch(context.Background(), func([]byte) error {
			select {
			case frames <- struct{}{}:
			default:
			}
			return nil
		})
	}()
	w := dec.next(t)
	go func() {
		for {
			if _, err := w.Write(mpjpegFrame([]byte("f"))); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	<-frames
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeVideo}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrLiveRecording) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("live view kept running while recording")
	}
	time.Sleep(100 * time.Millisecond)
	// Start ends the preview before the shutter; nothing may stop it after.
	recording := false
	for _, r := range cam.Requests(true) {
		if strings.Contains(r, "shutter?p=1") {
			recording = true
		}
		if recording && r == "/gp/gpControl/execute?p1=gpStream&c1=stop" {
			t.Fatal("stop command sent to a recording camera")
		}
	}
}

func TestLiveReportsNoVideo(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	dec := newPipeDecoder()
	live := NewLive(m, LiveConfig{Decoder: dec.decode, Port: 9, KeepAlive: 50 * time.Millisecond, FirstFrame: 100 * time.Millisecond})
	err := live.Watch(context.Background(), func([]byte) error { return nil })
	if !errors.Is(err, ErrLiveNoVideo) {
		t.Fatalf("err = %v", err)
	}
	waitLive(t, "stream stop", func() bool { return !cam.Streaming() })
}
