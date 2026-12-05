package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/actioncam"
	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/service"
	"github.com/uwin/cnc-proxy/internal/session"
	"github.com/uwin/cnc-proxy/internal/store"
)

func newActionCamTestServer(t *testing.T, opts Options) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	arb := session.New(session.Config{Dial: func() (*client.Conn, error) { return nil, io.EOF }})
	svc, err := service.New(st, arb)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewWithOptions(svc, opts).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func newActionCam(t *testing.T) (*actioncamtest.Camera, *actioncam.Manager, *actioncam.Automation) {
	t.Helper()
	cam := actioncamtest.New()
	t.Cleanup(cam.Close)
	m, err := actioncam.New(actioncam.Config{Host: cam.Host(), SettleStep: 5 * time.Millisecond, SettleTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	auto := actioncam.NewAutomation(m, actioncam.NewPolicyStore(filepath.Join(t.TempDir(), "policy.json")), actioncam.AutomationOptions{})
	return cam, m, auto
}

func actionCamCall(t *testing.T, method, url, body string) (int, actionCamState, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var st actionCamState
	_ = json.Unmarshal(raw, &st)
	return resp.StatusCode, st, string(raw)
}

func TestActionCamNotConfigured(t *testing.T) {
	srv := newActionCamTestServer(t, Options{})
	code, st, _ := actionCamCall(t, http.MethodGet, srv.URL+"/api/actioncam", "")
	if code != http.StatusOK || st.Configured || st.Camera.Link != actioncam.LinkIdle {
		t.Fatalf("code=%d state=%+v", code, st)
	}
	for _, path := range []string{"connect", "start", "stop", "refresh", "disconnect"} {
		code, _, body := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/"+path, `{"mode":"video"}`)
		if code != http.StatusServiceUnavailable {
			t.Errorf("%s: code=%d body=%s", path, code, body)
		}
	}
}

func TestActionCamConnectStartStop(t *testing.T) {
	cam, m, auto := newActionCam(t)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})

	code, st, body := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/connect", "")
	if code != http.StatusOK || !st.Camera.Enabled || st.Camera.Link != actioncam.LinkOnline || st.Camera.Camera == nil {
		t.Fatalf("connect code=%d body=%s", code, body)
	}
	if st.Camera.Camera.BatteryPercent != 44 || st.Camera.Info.Model != "HERO8 Black" {
		t.Fatalf("camera = %+v", st.Camera)
	}

	code, st, body = actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", `{"mode":"timelapse_video","interval_seconds":5}`)
	if code != http.StatusOK || !st.Camera.Camera.Recording || st.Camera.Camera.Mode != actioncam.ModeTimelapseVideo {
		t.Fatalf("start code=%d body=%s", code, body)
	}
	if flat, rec := cam.State(); flat != 13 || !rec {
		t.Fatalf("fake camera flat=%d rec=%v", flat, rec)
	}
	if tlv, _ := cam.Intervals(); tlv != 3 {
		t.Fatalf("TLV option = %d, want 3 (5 s)", tlv)
	}

	code, st, body = actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/stop", "")
	if code != http.StatusOK || st.Camera.Camera.Recording {
		t.Fatalf("stop code=%d body=%s", code, body)
	}

	code, st, _ = actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/disconnect", "")
	if code != http.StatusOK || st.Camera.Enabled || st.Camera.Link != actioncam.LinkIdle {
		t.Fatalf("disconnect code=%d st=%+v", code, st)
	}
}

func TestActionCamStartValidatesBeforeTouchingCamera(t *testing.T) {
	cam, m, auto := newActionCam(t)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	for _, body := range []string{`{"mode":"slomo"}`, `{"mode":"timelapse_photo","interval_seconds":7}`, `not json`} {
		code, _, raw := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: code=%d body=%s", body, code, raw)
		}
	}
	if reqs := cam.Requests(false); len(reqs) != 0 {
		t.Fatalf("camera contacted: %v", reqs)
	}
}

func TestActionCamUnreachableIsBadGateway(t *testing.T) {
	cam, m, auto := newActionCam(t)
	cam.SetDown(true)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	code, _, body := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/connect", "")
	if code != http.StatusBadGateway || !strings.Contains(body, "connect:") {
		t.Fatalf("code=%d body=%s", code, body)
	}
	_, st, _ := actionCamCall(t, http.MethodGet, srv.URL+"/api/actioncam", "")
	if st.Camera.Link != actioncam.LinkOffline || st.Camera.LastError == "" {
		t.Fatalf("state = %+v", st.Camera)
	}
}

func TestActionCamPolicyUpdate(t *testing.T) {
	_, m, auto := newActionCam(t)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	_, st, _ := actionCamCall(t, http.MethodGet, srv.URL+"/api/actioncam", "")
	if st.Automation.Policy != actioncam.DefaultPolicy() {
		t.Fatalf("default policy = %+v", st.Automation.Policy)
	}
	p := actioncam.DefaultPolicy()
	p.Mode = actioncam.ModeTimelapsePhoto
	p.IntervalSeconds = 10
	p.ClipSeconds = 0
	raw, _ := json.Marshal(p)
	code, st, body := actionCamCall(t, http.MethodPut, srv.URL+"/api/actioncam/policy", string(raw))
	if code != http.StatusOK || st.Automation.Policy != p {
		t.Fatalf("code=%d body=%s", code, body)
	}
	p.IntervalSeconds = 3
	raw, _ = json.Marshal(p)
	code, _, body = actionCamCall(t, http.MethodPut, srv.URL+"/api/actioncam/policy", string(raw))
	if code != http.StatusBadRequest {
		t.Fatalf("invalid policy accepted: code=%d body=%s", code, body)
	}
	if auto.Policy().IntervalSeconds != 10 {
		t.Fatalf("invalid policy applied: %+v", auto.Policy())
	}
}

func TestActionCamMediaListAndDownload(t *testing.T) {
	cam, m, auto := newActionCam(t)
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "GH010006.MP4", Size: 4, Cre: 1577881078, Body: "mp4!"}})
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	if code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/connect", ""); code != http.StatusOK {
		t.Fatal("connect failed")
	}
	resp := get(t, srv.URL+"/api/actioncam/media")
	var list struct {
		Files []actioncam.MediaFile `json:"files"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Files) != 1 || list.Files[0].Name != "GH010006.MP4" {
		t.Fatalf("files = %+v", list.Files)
	}
	resp = get(t, srv.URL+"/api/actioncam/media/100GOPRO/GH010006.MP4")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, []byte("mp4!")) || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download code=%d body=%q cd=%q", resp.StatusCode, body, resp.Header.Get("Content-Disposition"))
	}
	resp = get(t, srv.URL+"/api/actioncam/media/100GOPRO/a%3Bb")
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad name code=%d", resp.StatusCode)
	}
}

func TestActionCamReadOnlyRejectsControl(t *testing.T) {
	cam, m, auto := newActionCam(t)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto, ReadOnly: true})
	code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", `{"mode":"video"}`)
	if code != http.StatusForbidden {
		t.Fatalf("code=%d", code)
	}
	if code, _, _ := actionCamCall(t, http.MethodGet, srv.URL+"/api/actioncam", ""); code != http.StatusOK {
		t.Fatalf("read-only GET code=%d", code)
	}
	if len(cam.Requests(false)) != 0 {
		t.Fatal("camera contacted in read-only mode")
	}
}

func TestActionCamPreview(t *testing.T) {
	cam, m, auto := newActionCam(t)
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	resp := get(t, srv.URL+"/api/actioncam/preview")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("preview before any photo: %d", resp.StatusCode)
	}
	code, st, raw := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/preview", "")
	if code != http.StatusOK || st.Camera.PreviewAt == nil {
		t.Fatalf("take preview: %d %s", code, raw)
	}
	resp = get(t, srv.URL+"/api/actioncam/preview")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/jpeg" || string(body) != actioncamtest.PhotoJPEG {
		t.Fatalf("preview: %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", `{"mode":"video"}`); code != http.StatusOK {
		t.Fatal("start failed")
	}
	if code, _, raw := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/preview", ""); code != http.StatusConflict || !strings.Contains(raw, "recording") {
		t.Fatalf("preview while recording: %d %s", code, raw)
	}
	if _, rec := cam.State(); !rec {
		t.Fatal("capture stopped")
	}
}

func TestActionCamMediaInlineRangeAndBusy(t *testing.T) {
	cam, m, auto := newActionCam(t)
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "GH010007.MP4", Size: 10, Cre: 1577881078, Body: "0123456789"}})
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	if code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/connect", ""); code != http.StatusOK {
		t.Fatal("connect failed")
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/actioncam/media/100GOPRO/GH010007.MP4?inline=1", nil)
	req.Header.Set("Range", "bytes=2-5")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(body) != "2345" || resp.Header.Get("Content-Range") != "bytes 2-5/10" ||
		resp.Header.Get("Content-Type") != "video/mp4" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") {
		t.Fatalf("range: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", `{"mode":"video"}`); code != http.StatusOK {
		t.Fatal("start failed")
	}
	resp = get(t, srv.URL+"/api/actioncam/media/100GOPRO/GH010007.MP4?inline=1")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "while it is recording") {
		t.Fatalf("while recording: %d %s", resp.StatusCode, body)
	}
	if code, _, raw := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/resume", ""); code != http.StatusConflict {
		t.Fatalf("resume without a job: %d %s", code, raw)
	}
}

func TestValidByteRange(t *testing.T) {
	for v, want := range map[string]bool{"bytes=0-99": true, "bytes=100-": true, "bytes=-500": true, "": false, "bytes=-": false,
		"bytes=0-1,5-6": false, "items=0-1": false, "bytes=a-b": false} {
		if got := validByteRange(v); got != want {
			t.Errorf("validByteRange(%q) = %t", v, got)
		}
	}
}

func TestActionCamMediaDelete(t *testing.T) {
	cam, m, auto := newActionCam(t)
	cam.SetMedia([]actioncamtest.MediaEntry{{Name: "GOPR0001.JPG"}, {Name: "GH010002.MP4"}})
	srv := newActionCamTestServer(t, Options{ActionCam: m, ActionCamAutomation: auto})
	post := func(body string) (int, string) {
		resp, err := http.Post(srv.URL+"/api/actioncam/media/delete", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	if code, raw := post(`{"files":[]}`); code != http.StatusBadRequest {
		t.Fatalf("empty: %d %s", code, raw)
	}
	if code, raw := post(`{"files":[{"folder":"100GOPRO","name":"../etc"}]}`); code != http.StatusBadRequest {
		t.Fatalf("bad name: %d %s", code, raw)
	}
	if code, raw := post(`{"files":[{"folder":"100GOPRO","name":"GOPR0001.JPG"}]}`); code != http.StatusOK || !strings.Contains(raw, `"deleted":1`) {
		t.Fatalf("delete: %d %s", code, raw)
	}
	if got := cam.MediaNames(); len(got) != 1 || got[0] != "GH010002.MP4" {
		t.Fatalf("left: %v", got)
	}
	if code, _, _ := actionCamCall(t, http.MethodPost, srv.URL+"/api/actioncam/start", `{"mode":"video"}`); code != http.StatusOK {
		t.Fatal("start failed")
	}
	if code, raw := post(`{"files":[{"folder":"100GOPRO","name":"GH010002.MP4"}]}`); code != http.StatusConflict {
		t.Fatalf("while recording: %d %s", code, raw)
	}
}
