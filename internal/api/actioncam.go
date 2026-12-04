package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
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
	case errors.Is(err, actioncam.ErrBusy):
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

// getActionCamMediaFile streams one SD card file as a download. Folder and
// name are validated against the camera's own DCIM naming by the client.
func (s *Server) getActionCamMediaFile(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil {
		s.writeActionCamErr(w, "media", actioncam.ErrNotConfigured)
		return
	}
	folder, name := r.PathValue("folder"), r.PathValue("name")
	body, size, err := s.actionCam.OpenMedia(r.Context(), folder, name)
	if err != nil {
		if errors.Is(err, actioncam.ErrInvalidMediaPath) {
			writeErr(w, http.StatusBadRequest, "invalid media path")
			return
		}
		s.writeActionCamErr(w, "media download", err)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
}
