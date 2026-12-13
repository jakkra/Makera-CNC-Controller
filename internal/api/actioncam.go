package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/uwin/cnc-proxy/internal/actioncam"
)

// actionCamState is the single read model for the action camera panel. It is
// served from cache and never performs camera I/O.
type actionCamState struct {
	Configured bool                       `json:"configured"`
	Camera     actioncam.Snapshot         `json:"camera"`
	Automation actioncam.AutomationStatus `json:"automation"`
}

func (s *Server) actionCamState() actionCamState {
	if s.actionCam == nil {
		return actionCamState{Camera: actioncam.DisabledSnapshot(), Automation: s.actionCamAuto.Status()}
	}
	return actionCamState{Configured: true, Camera: s.actionCam.Snapshot(), Automation: s.actionCamAuto.Status()}
}

func (s *Server) getActionCam(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) writeActionCamErr(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, actioncam.ErrNotConfigured):
		writeErr(w, http.StatusServiceUnavailable, "action camera is not configured")
	case errors.Is(err, actioncam.ErrBusy), errors.Is(err, actioncam.ErrRecording), errors.Is(err, actioncam.ErrMediaBusy):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeErr(w, http.StatusGatewayTimeout, op+": camera did not respond in time")
	default:
		writeErr(w, http.StatusBadGateway, op+": "+err.Error())
	}
}

// Connect may need a Wi-Fi join and a BLE wake, which together can take
// close to a minute.
const actionCamConnectTimeout = 100 * time.Second

func (s *Server) postActionCamConnect(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "connect", actioncam.ErrNotConfigured)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actionCamConnectTimeout)
	defer cancel()
	if err := s.actionCam.Connect(ctx); err != nil {
		s.writeActionCamErr(w, "connect", err)
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) postActionCamDisconnect(w http.ResponseWriter, _ *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "disconnect", actioncam.ErrNotConfigured)
		return
	}
	s.actionCam.Disconnect()
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) postActionCamRefresh(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "refresh", actioncam.ErrNotConfigured)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if _, err := s.actionCam.Refresh(ctx); err != nil {
		s.writeActionCamErr(w, "refresh", err)
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

// postActionCamStart is a manual capture. During a job it hands the camera
// to the operator so the automation does not undo the operator's choice.
func (s *Server) postActionCamStart(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "start", actioncam.ErrNotConfigured)
		return
	}
	var req actioncam.CaptureRequest
	if !s.decodeJSON(w, r, &req) {
		return
	}
	if _, err := actioncam.ParseMode(string(req.Mode)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Mode != actioncam.ModeVideo && req.IntervalSeconds != 0 && !actioncam.ValidInterval(req.IntervalSeconds) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("unsupported time-lapse interval %gs", req.IntervalSeconds))
		return
	}
	// A second press while the camera is still waking or switching mode
	// would only queue another start behind the first.
	if s.actionCam.Starting() {
		writeErr(w, http.StatusConflict, "the GoPro is already starting; wait for it")
		return
	}
	s.actionCamAuto.OperatorOverride()
	ctx, cancel := context.WithTimeout(r.Context(), actionCamConnectTimeout)
	defer cancel()
	if err := s.actionCam.StartCapture(ctx, req); err != nil {
		s.writeActionCamErr(w, "start", err)
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) postActionCamStop(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "stop", actioncam.ErrNotConfigured)
		return
	}
	s.actionCamAuto.OperatorOverride()
	ctx, cancel := context.WithTimeout(r.Context(), actionCamConnectTimeout)
	defer cancel()
	if err := s.actionCam.StopCapture(ctx); err != nil {
		s.writeActionCamErr(w, "stop", err)
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) putActionCamPolicy(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil || s.actionCamAuto == nil {
		s.writeActionCamErr(w, "policy", actioncam.ErrNotConfigured)
		return
	}
	var p actioncam.PolicyConfig
	if !s.decodeJSON(w, r, &p) {
		return
	}
	if err := p.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.actionCamAuto.SetPolicy(p); err != nil {
		writeErr(w, http.StatusInternalServerError, "save policy: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) getActionCamMedia(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "media", actioncam.ErrNotConfigured)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	files, err := s.actionCam.MediaList(ctx)
	if err != nil {
		s.writeActionCamErr(w, "media list", err)
		return
	}
	if files == nil {
		files = []actioncam.MediaFile{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

// getActionCamMediaFile streams one SD card file. By default it is a
// download; ?inline=1 serves MP4/JPG with their media type for playing in
// the page, passing Range through so the player can seek. Folder and name
// are validated against the camera's own DCIM naming by the client.
func (s *Server) getActionCamMediaFile(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "media", actioncam.ErrNotConfigured)
		return
	}
	folder, name := r.PathValue("folder"), r.PathValue("name")
	inline := r.URL.Query().Get("inline") == "1"
	rng := r.Header.Get("Range")
	if !validByteRange(rng) {
		rng = ""
	}
	ms, err := s.actionCam.OpenMediaRange(r.Context(), folder, name, rng)
	if err != nil {
		if errors.Is(err, actioncam.ErrInvalidMediaPath) {
			writeErr(w, http.StatusBadRequest, "invalid media path")
			return
		}
		s.writeActionCamErr(w, "media download", err)
		return
	}
	defer ms.Body.Close()
	ctype, disposition := "application/octet-stream", "attachment"
	if inline {
		disposition = "inline"
		switch strings.ToUpper(filepath.Ext(name)) {
		case ".MP4":
			ctype = "video/mp4"
		case ".JPG":
			ctype = "image/jpeg"
		}
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if ms.AcceptRanges != "" {
		w.Header().Set("Accept-Ranges", ms.AcceptRanges)
	}
	if ms.Length > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(ms.Length, 10))
	}
	status := http.StatusOK
	if ms.Status == http.StatusPartialContent && ms.ContentRange != "" {
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", ms.ContentRange)
	}
	w.WriteHeader(status)
	_, _ = io.Copy(w, ms.Body)
}

// validByteRange admits a single "bytes=a-b" / "bytes=a-" / "bytes=-n" range.
func validByteRange(v string) bool {
	spec, ok := strings.CutPrefix(v, "bytes=")
	if !ok || spec == "" || len(spec) > 40 {
		return false
	}
	first, last, ok := strings.Cut(spec, "-")
	if !ok || (first == "" && last == "") {
		return false
	}
	for _, part := range []string{first, last} {
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// postActionCamResume hands the camera back to job recording after a
// manual start or stop during the running job.
func (s *Server) postActionCamResume(w http.ResponseWriter, _ *http.Request) {
	if s.actionCam == nil || s.actionCamAuto == nil {
		s.writeActionCamErr(w, "resume", actioncam.ErrNotConfigured)
		return
	}
	if !s.actionCamAuto.ResumeJob() {
		writeErr(w, http.StatusConflict, "no job is running under manual camera control")
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

// postActionCamPreview takes a preview photo (camera idle only) and returns
// the panel state; the photo itself is served by getActionCamPreview.
func (s *Server) postActionCamPreview(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "preview", actioncam.ErrNotConfigured)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actionCamConnectTimeout)
	defer cancel()
	if err := s.actionCam.TakePreview(ctx); err != nil {
		s.writeActionCamErr(w, "preview", err)
		return
	}
	writeJSON(w, http.StatusOK, s.actionCamState())
}

func (s *Server) getActionCamPreview(w http.ResponseWriter, _ *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "preview", actioncam.ErrNotConfigured)
		return
	}
	p, err := s.actionCam.Preview()
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(p.JPEG)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(p.JPEG)
}

// liveBoundary separates the JPEG parts of the live view response.
const liveBoundary = "sensei-gopro-frame"

// getActionCamLive serves the GoPro preview as multipart MJPEG, the same
// form as the external camera, while the camera is not recording. Errors
// before the first frame get a JSON status; once frames flow the response
// just ends.
func (s *Server) getActionCamLive(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil || s.actionCamLive == nil {
		s.writeActionCamErr(w, "live view", actioncam.ErrNotConfigured)
		return
	}
	flusher, _ := w.(http.Flusher)
	started := false
	err := s.actionCamLive.Watch(r.Context(), func(frame []byte) error {
		if !started {
			started = true
			w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+liveBoundary)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
		}
		if _, err := fmt.Fprintf(w, "--%s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", liveBoundary, len(frame)); err != nil {
			return err
		}
		if _, err := w.Write(frame); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "\r\n"); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})
	if started || r.Context().Err() != nil {
		return
	}
	switch {
	case errors.Is(err, actioncam.ErrLiveRecording):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, actioncam.ErrLiveNoVideo):
		writeErr(w, http.StatusBadGateway, err.Error())
	default:
		s.writeActionCamErr(w, "live view", err)
	}
}

// postActionCamMediaDelete deletes the SD card files listed in the body,
// only on the user's explicit request from the Recordings list.
func (s *Server) postActionCamMediaDelete(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "delete", actioncam.ErrNotConfigured)
		return
	}
	var body struct {
		Files []actioncam.MediaRef `json:"files"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	if len(body.Files) == 0 || len(body.Files) > 1000 {
		writeErr(w, http.StatusBadRequest, "pick between 1 and 1000 files")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	n, err := s.actionCam.DeleteMedia(ctx, body.Files)
	if err != nil {
		if errors.Is(err, actioncam.ErrInvalidMediaPath) {
			writeErr(w, http.StatusBadRequest, "invalid media path")
			return
		}
		if n > 0 {
			writeErr(w, http.StatusBadGateway, fmt.Sprintf("deleted %d of %d files, then: %v", n, len(body.Files), err))
			return
		}
		s.writeActionCamErr(w, "delete", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"deleted": n})
}
