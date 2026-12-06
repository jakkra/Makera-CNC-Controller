package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/uwin/cnc-proxy/internal/jog"
)

func TestUploadReleasesArmedMovement(t *testing.T) {
	srv, _, _ := serverWithJog(t, false)
	c := dialWS(t, srv.URL)
	defer c.Close(websocket.StatusNormalClosure, "")
	readWSEvent(t, c, "hello")
	writeWS(t, c, map[string]any{"type": "arm", "seq": 1})
	readWSEvent(t, c, "ack")
	readWSStateWhere(t, c, func(ev jog.Event) bool { return ev.Armed != nil && *ev.Armed })

	req, _ := http.NewRequest("POST", srv.URL+"/api/files?path=part.nc", strings.NewReader("G0 X0\n"))
	resp := do(t, req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload status = %d", resp.StatusCode)
	}
	readWSStateWhere(t, c, func(ev jog.Event) bool { return ev.Armed != nil && !*ev.Armed })
}
