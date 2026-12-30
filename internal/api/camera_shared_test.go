package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/uwin/cnc-proxy/internal/camera"
)

func cameraViewer(t *testing.T, srv *httptest.Server, path string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	return ws
}

func readCameraFrame(t *testing.T, ws *websocket.Conn, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != want {
		t.Fatalf("frame = %q (%v), want %q, err %v", data, typ, want, err)
	}
}

func TestBuiltinCameraViewersShareStartAndStop(t *testing.T) {
	commands := make(chan string, 8)
	var opened atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		opened.Add(1)
		_, start, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		commands <- string(start)
		if ws.Write(r.Context(), websocket.MessageBinary, []byte("first")) != nil {
			return
		}
		_, stop, err := ws.Read(r.Context())
		if err == nil {
			commands <- string(stop)
		}
	}))
	defer up.Close()
	m, err := camera.New(camera.Config{BuiltinWSURL: "ws" + strings.TrimPrefix(up.URL, "http")})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := newCameraTestServer(t, m)
	a := cameraViewer(t, srv, "/api/camera/builtin/ws")
	defer a.CloseNow()
	readCameraFrame(t, a, "first")
	b := cameraViewer(t, srv, "/api/camera/builtin/ws")
	defer b.CloseNow()
	readCameraFrame(t, b, "first")
	if got := waitCameraCommand(t, commands); got != "start_stream" {
		t.Fatal(got)
	}
	if got := opened.Load(); got != 1 {
		t.Fatalf("%d upstream connections", got)
	}
	a.Close(websocket.StatusNormalClosure, "")
	select {
	case got := <-commands:
		t.Fatalf("first close triggered %s", got)
	case <-time.After(25 * time.Millisecond):
	}
	b.Close(websocket.StatusNormalClosure, "")
	if got := waitCameraCommand(t, commands); got != "stop_stream" {
		t.Fatal(got)
	}
	c := cameraViewer(t, srv, "/api/camera/builtin/ws")
	defer c.CloseNow()
	readCameraFrame(t, c, "first")
	if got := waitCameraCommand(t, commands); got != "start_stream" {
		t.Fatal(got)
	}
	c.Close(websocket.StatusNormalClosure, "")
	if got := waitCameraCommand(t, commands); got != "stop_stream" {
		t.Fatal(got)
	}
}

func TestExternalCameraSharesStreamWithHTTPAndReleasesLastViewer(t *testing.T) {
	var opened atomic.Int32
	ended := make(chan struct{}, 4)
	more := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		opened.Add(1)
		defer func() { ended <- struct{}{} }()
		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=cam")
		send := func(s string) {
			fmt.Fprintf(w, "--cam\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s\r\n", len(s), s)
			w.(http.Flusher).Flush()
		}
		send("first")
		select {
		case <-more:
			send("second")
		case <-r.Context().Done():
			return
		}
		<-r.Context().Done()
	}))
	defer up.Close()
	m, err := camera.New(camera.Config{ExternalURL: up.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := newCameraTestServer(t, m)
	a := cameraViewer(t, srv, "/api/camera/external/ws")
	defer a.CloseNow()
	readCameraFrame(t, a, "first")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/camera/external", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(resp.Body, params["boundary"])
	part, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	first := make([]byte, 5)
	if _, err := io.ReadFull(part, first); err != nil || !bytes.Equal(first, []byte("first")) {
		t.Fatalf("first = %s, %v", first, err)
	}
	if opened.Load() != 1 {
		t.Fatal("HTTP subscriber started a second stream")
	}
	close(more)
	readCameraFrame(t, a, "second")
	a.Close(websocket.StatusNormalClosure, "")
	part, err = reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	second := make([]byte, 6)
	if _, err := io.ReadFull(part, second); err != nil || string(second) != "second" {
		t.Fatalf("second = %s, %v", second, err)
	}
	resp.Body.Close()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("stream open after both viewers left")
	}
}

func TestExternalCameraRejectsInvalidMultipart(t *testing.T) {
	for _, test := range []struct{ name, ctype, body string }{
		{"missing boundary", "multipart/x-mixed-replace", ""},
		{"oversize", "multipart/x-mixed-replace; boundary=cam", "--cam\r\nContent-Length: 8388609\r\n\r\nx\r\n--cam--\r\n"},
		{"truncated", "multipart/x-mixed-replace; boundary=cam", "--cam\r\nContent-Length: 30\r\n\r\nx\r\n--cam--\r\n"},
		{"unsupported", "multipart/x-mixed-replace; boundary=cam", "--cam\r\nContent-Type: text/html\r\n\r\nx\r\n--cam--\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", test.ctype)
				io.WriteString(w, test.body)
			}))
			defer up.Close()
			m, err := camera.New(camera.Config{ExternalURL: up.URL})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			srv := newCameraTestServer(t, m)
			resp := get(t, srv.URL+"/api/camera/external")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status %d", resp.StatusCode)
			}
		})
	}
}
