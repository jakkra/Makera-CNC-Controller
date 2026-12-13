// Package actioncamtest provides a fake GoPro HERO8 gpControl HTTP server
// that mirrors the behaviour verified on the real camera.
package actioncamtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// Camera is a fake HERO8. Zero value is not usable; call New.
type Camera struct {
	Server *httptest.Server
	// USB serves the same camera, as a second path (see StartUSB).
	USB *httptest.Server

	mu         sync.Mutex
	flatMode   int
	recording  bool
	encoding   int // polls left while "finalizing" after a stop
	battery    int
	spaceKB    int
	tlvOption  int
	tlpSeconds int
	down       bool
	usbDown    bool
	webcam     bool // USB webcam mode: shutter answers 500 until EXIT
	photos     int
	requests   []string
	dateTime   string
	media      []MediaEntry
	streaming  bool
	progress   int // status 13
	// EncodePolls is how many status polls report encoding after a stop.
	EncodePolls int
}

// MediaEntry is one fake SD card file.
type MediaEntry struct {
	Name string
	Size int
	Cre  int64
	Body string
}

// New starts a fake camera in time-lapse photo mode, idle, 44% battery.
func New() *Camera {
	c := &Camera{flatMode: 20, battery: 44, spaceKB: 14_945_896, tlvOption: 1, tlpSeconds: 5, EncodePolls: 1}
	c.Server = httptest.NewServer(c.mux(func() bool { return c.down }))
	return c
}

// StartUSB serves the same camera on a second address, like a HERO8 that is
// also attached over USB, and returns that address.
func (c *Camera) StartUSB() string {
	c.USB = httptest.NewServer(c.mux(func() bool { return c.usbDown }))
	return c.USB.URL
}

func (c *Camera) mux(down func() bool) *http.ServeMux {
	h := func(fn func(http.ResponseWriter, *http.Request)) http.HandlerFunc { return c.handle(down, fn) }
	mux := http.NewServeMux()
	mux.HandleFunc("/gp/gpControl/info", h(c.info))
	mux.HandleFunc("/gp/gpControl/status", h(c.status))
	mux.HandleFunc("/gp/gpControl/command/shutter", h(c.shutter))
	mux.HandleFunc("/gp/gpControl/command/set_mode", h(c.setMode))
	mux.HandleFunc("/gp/gpControl/command/sub_mode", h(c.subMode))
	mux.HandleFunc("/gp/gpControl/command/setup/date_time", h(c.setDateTime))
	mux.HandleFunc("/gp/gpControl/setting/", h(c.setting))
	mux.HandleFunc("/gp/gpWebcam/", h(c.webcamCmd))
	mux.HandleFunc("/gp/gpMediaList", h(c.mediaList))
	mux.HandleFunc("/gp/gpControl/execute", h(c.execute))
	mux.HandleFunc("/gp/gpControl/command/storage/delete", h(c.deleteMedia))
	mux.HandleFunc("/gp/gpControl/command/storage/delete/group", h(c.deleteMedia))
	mux.HandleFunc("/videos/DCIM/", h(c.mediaFile))
	return mux
}

// Close stops the servers.
func (c *Camera) Close() {
	c.Server.Close()
	if c.USB != nil {
		c.USB.Close()
	}
}

// Host is the host:port to configure the client with. The fake serves
// media on the same port, so tests pass the full URL.
func (c *Camera) Host() string { return c.Server.URL }

func (c *Camera) handle(isDown func() bool, fn func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		down := isDown()
		c.requests = append(c.requests, r.URL.Path+"?"+r.URL.RawQuery)
		c.mu.Unlock()
		if down {
			hj, ok := w.(http.Hijacker)
			if ok {
				conn, _, _ := hj.Hijack()
				conn.Close()
				return
			}
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		fn(w, r)
	}
}

// webcamCmd mirrors the HERO8 USB webcam endpoints: PREVIEW enters webcam
// mode, which makes the shutter fail with HTTP 500 until EXIT.
func (c *Camera) webcamCmd(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch strings.TrimPrefix(r.URL.Path, "/gp/gpWebcam/") {
	case "PREVIEW", "START":
		c.webcam = true
		fmt.Fprint(w, `{"status":3,"error":0}`)
	case "EXIT":
		c.webcam = false
		fmt.Fprint(w, `{"status":1,"error":0}`)
	case "STOP", "STATUS":
		fmt.Fprint(w, `{"status":1,"error":0}`)
	default:
		http.NotFound(w, r)
	}
}

func (c *Camera) info(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, `{"info":{"model_number":50,"model_name":"HERO8 Black","firmware_version":"HD8.01.02.51.75","serial_number":"C3331350005181"}}`)
}

func (c *Camera) status(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	busy, enc := 0, 0
	if c.recording {
		busy = 1
	}
	if c.encoding > 0 {
		enc = 1
		c.encoding--
	}
	st := map[string]any{
		"1": 1, "2": 2, "6": 0, "8": busy, "10": enc, "13": c.progress, "33": 0, "34": 5839, "35": 1815,
		"54": c.spaceKB, "64": 11678, "69": 1, "70": c.battery, "82": 1, "89": c.flatMode, "30": "GP50005181",
	}
	settings := map[string]any{"5": c.tlvOption, "30": c.tlpSeconds, "59": 0}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": st, "settings": settings})
}

func (c *Camera) shutter(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.webcam {
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
		return
	}
	switch r.URL.Query().Get("p") {
	case "1":
		if c.flatMode == 17 { // photo: one still, saved at once
			c.photos++
			c.media = append(c.media, MediaEntry{Name: fmt.Sprintf("GOPR%04d.JPG", 100+c.photos), Size: len(PhotoJPEG), Cre: 1796468562, Body: PhotoJPEG})
			break
		}
		c.recording = true
	case "0":
		if c.recording {
			c.encoding = c.EncodePolls
		}
		c.recording = false
	default:
		http.Error(w, "bad p", http.StatusBadRequest)
		return
	}
	fmt.Fprint(w, "{}")
}

// setMode mirrors the real HERO8 Labs firmware: HTTP 200, no mode change.
func (c *Camera) setMode(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, "{}")
}

// subModeFlat is the mode/sub_mode -> flat mode table observed on the camera.
var subModeFlat = map[string]int{"0/0": 12, "0/1": 13, "1/1": 17, "2/0": 19, "2/1": 20}

func (c *Camera) subMode(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	q := r.URL.Query()
	flat, ok := subModeFlat[q.Get("mode")+"/"+q.Get("sub_mode")]
	if c.recording || !ok {
		http.Error(w, "rejected", http.StatusForbidden)
		return
	}
	c.flatMode = flat
	fmt.Fprint(w, "{}")
}

func (c *Camera) setDateTime(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.dateTime = r.URL.RawQuery
	c.mu.Unlock()
	fmt.Fprint(w, "{}")
}

func (c *Camera) setting(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/gp/gpControl/setting/"), "/")
	if len(parts) != 2 {
		http.Error(w, "bad setting", http.StatusBadRequest)
		return
	}
	v, err := strconv.Atoi(parts[1])
	if err != nil {
		http.Error(w, "bad value", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch parts[0] {
	case "5":
		c.tlvOption = v
	case "30":
		c.tlpSeconds = v
	}
	fmt.Fprint(w, "{}")
}

func (c *Camera) mediaList(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var fs []map[string]string
	for _, m := range c.media {
		fs = append(fs, map[string]string{"n": m.Name, "cre": strconv.FormatInt(m.Cre, 10), "mod": strconv.FormatInt(m.Cre, 10), "s": strconv.Itoa(m.Size)})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "1", "media": []any{map[string]any{"d": "100GOPRO", "fs": fs}}})
}

// PhotoJPEG is the body of photos the fake takes.
const PhotoJPEG = "\xff\xd8\xff\xe0full-size photo"

func (c *Camera) mediaFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/videos/DCIM/100GOPRO/")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.recording {
		http.Error(w, "Error 503: Service Unavailable\nFile temporarily unavailable while recording or download paused", http.StatusServiceUnavailable)
		return
	}
	for _, m := range c.media {
		if m.Name == name {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Accept-Ranges", "bytes")
			var a, b int
			if n, _ := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b); n == 2 && a <= b && b < len(m.Body) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", a, b, len(m.Body)))
				w.WriteHeader(http.StatusPartialContent)
				fmt.Fprint(w, m.Body[a:b+1])
				return
			}
			fmt.Fprint(w, m.Body)
			return
		}
	}
	http.NotFound(w, r)
}

// SetDown makes every request fail at the connection level.
func (c *Camera) SetDown(down bool) { c.mu.Lock(); c.down = down; c.mu.Unlock() }

// SetUSBDown makes every request on the USB path fail (cable pulled).
func (c *Camera) SetUSBDown(down bool) { c.mu.Lock(); c.usbDown = down; c.mu.Unlock() }

// SetProgress sets status 13 (video progress).
func (c *Camera) SetProgress(s int) { c.mu.Lock(); c.progress = s; c.mu.Unlock() }

// SetWebcam puts the camera in (or out of) USB webcam mode.
func (c *Camera) SetWebcam(on bool) { c.mu.Lock(); c.webcam = on; c.mu.Unlock() }

// SetBattery sets the reported battery percentage.
func (c *Camera) SetBattery(p int) { c.mu.Lock(); c.battery = p; c.mu.Unlock() }

// SetSpaceKB sets the reported remaining SD space.
func (c *Camera) SetSpaceKB(kb int) { c.mu.Lock(); c.spaceKB = kb; c.mu.Unlock() }

// SetMedia replaces the SD card contents.
func (c *Camera) SetMedia(m []MediaEntry) { c.mu.Lock(); c.media = m; c.mu.Unlock() }

// State reports the current mode and recording flag.
func (c *Camera) State() (flatMode int, recording bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.flatMode, c.recording
}

// Intervals reports the stored time-lapse settings (setting 5 option, setting 30 seconds).
func (c *Camera) Intervals() (tlvOption, tlpSeconds int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tlvOption, c.tlpSeconds
}

// DateTime is the raw query of the last date_time command.
func (c *Camera) DateTime() string { c.mu.Lock(); defer c.mu.Unlock(); return c.dateTime }

// Requests returns the request log (path?query), excluding status polls when
// commandsOnly is set.
func (c *Camera) Requests(commandsOnly bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.requests {
		if commandsOnly && (strings.HasPrefix(r, "/gp/gpControl/status") || strings.HasPrefix(r, "/gp/gpControl/info")) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// deleteMedia mimics storage/delete?p=FOLDER/NAME. It insists on the
// unescaped slash the real camera expects.
func (c *Camera) deleteMedia(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.RawQuery, "p=100GOPRO/")
	if !ok {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.media[:0]
	for _, m := range c.media {
		if m.Name != name {
			kept = append(kept, m)
		}
	}
	c.media = kept
	fmt.Fprint(w, "{}")
}

// execute mimics the legacy preview stream command
// execute?p1=gpStream&c1=restart|stop.
func (c *Camera) execute(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch r.URL.RawQuery {
	case "p1=gpStream&c1=restart":
		c.streaming = true
	case "p1=gpStream&c1=stop":
		c.streaming = false
	default:
		http.Error(w, "unknown command", http.StatusBadRequest)
		return
	}
	fmt.Fprint(w, "{}")
}

// Streaming reports whether the fake was asked for its preview stream.
func (c *Camera) Streaming() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.streaming }

// MediaNames lists the fake SD card file names.
func (c *Camera) MediaNames() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	for _, m := range c.media {
		names = append(names, m.Name)
	}
	return names
}
