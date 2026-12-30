package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/uwin/cnc-proxy/internal/actioncam"
)

func TestActionCamLiveServesMJPEGAndPausesWhileRecording(t *testing.T) {
	_, m, auto := newActionCam(t)
	var starts atomic.Int32
	decoder := func(ctx context.Context, port int) (io.ReadCloser, error) {
		starts.Add(1)
		r, w := io.Pipe()
		go func() {
			for i := 0; ; i++ {
				jpeg := fmt.Sprintf("\xff\xd8frame-%d\xff\xd9", i)
				if _, err := fmt.Fprintf(w, "--ffmpeg\r\nContent-type: image/jpeg\r\nContent-length: %d\r\n\r\n%s\r\n", len(jpeg), jpeg); err != nil {
					return
				}
				select {
				case <-ctx.Done():
					w.CloseWithError(ctx.Err())
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}()
		return r, nil
	}
	live := actioncam.NewLive(m, actioncam.LiveConfig{Decoder: decoder, Port: 9, Linger: 20 * time.Millisecond})
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto, ActionCamLive: live})

	resp, err := http.Get(srv.URL + "/api/cameras")
	if err != nil {
		t.Fatal(err)
	}
	var cams struct {
		External struct{ Configured bool } `json:"external"`
		GoPro    struct {
			Configured bool   `json:"configured"`
			StreamURL  string `json:"stream_url"`
			FramesURL  string `json:"frames_url"`
			Recording  bool   `json:"recording"`
		} `json:"gopro"`
	}
	err = json.NewDecoder(resp.Body).Decode(&cams)
	resp.Body.Close()
	if err != nil || !cams.GoPro.Configured || cams.GoPro.StreamURL != "/api/actioncam/live" || cams.GoPro.FramesURL != "/api/actioncam/live/ws" || cams.GoPro.Recording {
		t.Fatalf("cameras: %+v %v", cams, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/actioncam/live", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mediaType, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/x-mixed-replace" {
		t.Fatalf("content type %q: %v", resp.Header.Get("Content-Type"), err)
	}
	part, err := multipart.NewReader(resp.Body, params["boundary"]).NextPart()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(part)
	if part.Header.Get("Content-Type") != "image/jpeg" || len(body) < 4 || string(body[:2]) != "\xff\xd8" {
		t.Fatalf("part %v %q", part.Header, body)
	}
	// The dashboard and an HTTP viewer must share the same decoder.
	ws := cameraViewer(t, srv, cams.GoPro.FramesURL)
	typ, frame, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || len(frame) < 4 || string(frame[:2]) != "\xff\xd8" || starts.Load() != 1 {
		t.Fatalf("dashboard frame %q (%v), decoder starts %d, err %v", frame, typ, starts.Load(), err)
	}
	ws.CloseNow()
	cancel()
	resp.Body.Close()

	if code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", `{"mode":"video"}`); code != http.StatusOK {
		t.Fatal("start failed")
	}
	resp, err = http.Get(srv.URL + "/api/actioncam/live")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("live while recording: %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/api/cameras")
	if err != nil {
		t.Fatal(err)
	}
	err = json.NewDecoder(resp.Body).Decode(&cams)
	resp.Body.Close()
	if err != nil || !cams.GoPro.Recording {
		t.Fatalf("cameras while recording: %+v %v", cams, err)
	}
}

func TestCamerasOmitGoProWithoutLiveView(t *testing.T) {
	_, m, auto := newActionCam(t)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	resp, err := http.Get(srv.URL + "/api/cameras")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var cams struct {
		GoPro struct {
			Configured bool `json:"configured"`
		} `json:"gopro"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cams); err != nil || cams.GoPro.Configured {
		t.Fatalf("gopro offered without live view: %+v %v", cams, err)
	}
	resp, err = http.Get(srv.URL + "/api/actioncam/live")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("live without decoder: %d", resp.StatusCode)
	}
}
