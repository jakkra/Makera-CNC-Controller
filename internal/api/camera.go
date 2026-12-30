package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/uwin/cnc-proxy/internal/camera"
)

// goproCameraSource offers the GoPro live view as a camera source. Like the
// other sources it reports configuration, not liveness; Recording tells the
// view that the live picture is paused while the GoPro captures.
type goproCameraSource struct {
	Configured bool   `json:"configured"`
	StreamURL  string `json:"stream_url,omitempty"`
	FramesURL  string `json:"frames_url,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Link       string `json:"link,omitempty"`
	Recording  bool   `json:"recording"`
	LastError  string `json:"last_error,omitempty"`
}

type camerasResponse struct {
	camera.Status
	GoPro goproCameraSource `json:"gopro"`
}

// getCameras reports configuration and optional explicit streamer health.
// A configured source is never assumed to be live.
func (s *Server) getCameras(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	resp := camerasResponse{Status: camera.DisabledStatus()}
	if s.camera != nil {
		resp.Status = s.camera.StatusWithHealth(r.Context())
	}
	if s.actionCam != nil && s.actionCamLive != nil {
		snap := s.actionCam.Snapshot()
		resp.GoPro = goproCameraSource{Configured: true, StreamURL: "/api/actioncam/live", FramesURL: "/api/actioncam/live/ws", Mode: "mjpeg", Link: snap.Link, LastError: snap.LastError}
		if snap.Camera != nil {
			resp.GoPro.Recording = snap.Camera.Busy()
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// The dashboard needs individual frames to detect decoder errors and freezes.
// Native MJPEG remains available to other clients on the original HTTP routes.
func (s *Server) builtinCameraWS(w http.ResponseWriter, r *http.Request) {
	if !s.camera.Status().Builtin.Configured {
		writeErr(w, http.StatusServiceUnavailable, "built-in camera is not configured")
		return
	}
	cameraSocket(w, r, s.camera.WatchBuiltin)
}

func (s *Server) externalCameraWS(w http.ResponseWriter, r *http.Request) {
	if !s.camera.Status().External.Configured {
		writeErr(w, http.StatusServiceUnavailable, "external camera is not configured")
		return
	}
	cameraSocket(w, r, s.camera.WatchExternal)
}

func (s *Server) actionCameraWS(w http.ResponseWriter, r *http.Request) {
	if s.actionCam == nil || s.actionCamLive == nil {
		writeErr(w, http.StatusServiceUnavailable, "GoPro live view is not configured")
		return
	}
	cameraSocket(w, r, func(ctx context.Context, emit func(camera.Frame) error) error {
		return s.actionCamLive.Watch(ctx, func(data []byte) error {
			return emit(camera.Frame{Data: data, ContentType: "image/jpeg"})
		})
	})
}

func cameraSocket(w http.ResponseWriter, r *http.Request, watch func(context.Context, func(camera.Frame) error) error) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	// No messages from the browser are forwarded to a camera.
	ctx := ws.CloseRead(r.Context())
	_ = watch(ctx, func(frame camera.Frame) error {
		typ := websocket.MessageBinary
		if frame.Text {
			typ = websocket.MessageText
		}
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return ws.Write(writeCtx, typ, frame.Data)
	})
}

// Keep the existing MJPEG boundary for HTTP clients of both feeds.
const liveBoundary = "sensei-gopro-frame"

func writeCameraPart(w http.ResponseWriter, contentType string, data []byte) error {
	if _, err := fmt.Fprintf(w, "--%s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n", liveBoundary, contentType, len(data)); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "\r\n"); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

func (s *Server) externalCamera(w http.ResponseWriter, r *http.Request) {
	if !s.camera.Status().External.Configured {
		writeErr(w, http.StatusServiceUnavailable, "external camera is not configured")
		return
	}
	started := false
	rc := http.NewResponseController(w)
	_ = s.camera.WatchExternal(r.Context(), func(frame camera.Frame) error {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if !started {
			started = true
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if frame.Snapshot {
				w.Header().Set("Content-Type", frame.ContentType)
				w.Header().Set("Content-Length", strconv.Itoa(len(frame.Data)))
				_, _ = w.Write(frame.Data)
				return io.EOF
			}
			w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+liveBoundary)
		}
		return writeCameraPart(w, frame.ContentType, frame.Data)
	})
	if !started && r.Context().Err() == nil {
		writeErr(w, http.StatusBadGateway, "external camera returned no usable image")
	}
}

func (s *Server) externalCameraFocus(w http.ResponseWriter, r *http.Request) {
	if s.camera == nil {
		writeErr(w, http.StatusServiceUnavailable, "external camera focus is not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	focus, err := s.camera.Focus(ctx)
	if errors.Is(err, camera.ErrFocusUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "external camera focus is not configured")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, focus)
}

func (s *Server) setExternalCameraFocus(w http.ResponseWriter, r *http.Request) {
	if s.camera == nil {
		writeErr(w, http.StatusServiceUnavailable, "external camera focus is not configured")
		return
	}
	var body struct {
		Autofocus *bool `json:"autofocus"`
		Absolute  *int  `json:"absolute"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	if body.Autofocus == nil || body.Absolute == nil {
		writeErr(w, http.StatusBadRequest, "autofocus and absolute are required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	focus, err := s.camera.SetFocus(ctx, *body.Autofocus, *body.Absolute)
	if errors.Is(err, camera.ErrFocusUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "external camera focus is not configured")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, focus)
}

func (s *Server) externalCameraImage(w http.ResponseWriter, r *http.Request) {
	if s.camera == nil {
		writeErr(w, http.StatusServiceUnavailable, "external camera controls are not configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	image, err := s.camera.Image(ctx)
	if errors.Is(err, camera.ErrFocusUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "external camera controls are not configured")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, image)
}

func (s *Server) setExternalCameraImage(w http.ResponseWriter, r *http.Request) {
	if s.camera == nil {
		writeErr(w, http.StatusServiceUnavailable, "external camera controls are not configured")
		return
	}
	var body camera.ImageSettings
	if !s.decodeJSON(w, r, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	image, err := s.camera.SetImage(ctx, body)
	if errors.Is(err, camera.ErrFocusUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, "external camera controls are not configured")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, image)
}
