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

	mu         sync.Mutex
	flatMode   int
	recording  bool
	encoding   int // polls left while "finalizing" after a stop
	battery    int
	spaceKB    int
	tlvOption  int
	tlpSeconds int
	down       bool
	requests   []string
	dateTime   string
	media      []MediaEntry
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
	mux := http.NewServeMux()
	mux.HandleFunc("/gp/gpControl/info", c.handle(c.info))
	mux.HandleFunc("/gp/gpControl/status", c.handle(c.status))
	mux.HandleFunc("/gp/gpControl/command/shutter", c.handle(c.shutter))
	mux.HandleFunc("/gp/gpControl/command/set_mode", c.handle(c.setMode))
	mux.HandleFunc("/gp/gpControl/command/sub_mode", c.handle(c.subMode))
	mux.HandleFunc("/gp/gpControl/command/setup/date_time", c.handle(c.setDateTime))
	mux.HandleFunc("/gp/gpControl/setting/", c.handle(c.setting))
	mux.HandleFunc("/gp/gpMediaList", c.handle(c.mediaList))
	mux.HandleFunc("/videos/DCIM/", c.handle(c.mediaFile))
	c.Server = httptest.NewServer(mux)
	return c
}

// Close stops the server.
func (c *Camera) Close() { c.Server.Close() }

// Host is the host:port to configure the client with. The fake serves
// media on the same port, so tests pass the full URL.
func (c *Camera) Host() string { return c.Server.URL }

func (c *Camera) handle(fn func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		down := c.down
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
		"1": 1, "2": 2, "6": 0, "8": busy, "10": enc, "13": 0, "33": 0, "34": 5839, "35": 1815,
		"54": c.spaceKB, "64": 11678, "69": 1, "70": c.battery, "82": 1, "89": c.flatMode, "30": "GP50005181",
	}
	settings := map[string]any{"5": c.tlvOption, "30": c.tlpSeconds, "59": 0}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": st, "settings": settings})
}

func (c *Camera) shutter(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch r.URL.Query().Get("p") {
	case "1":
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

func (c *Camera) setMode(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, _ := strconv.Atoi(r.URL.Query().Get("p"))
	// Like the real HERO8, set_mode cannot select time-lapse photo (20).
	if c.recording || (p != 12 && p != 13) {
		http.Error(w, "rejected", http.StatusForbidden)
		return
	}
	c.flatMode = p
	fmt.Fprint(w, "{}")
}

func (c *Camera) subMode(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	q := r.URL.Query()
	if c.recording || q.Get("mode") != "2" || q.Get("sub_mode") != "1" {
		http.Error(w, "rejected", http.StatusForbidden)
		return
	}
	c.flatMode = 20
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

func (c *Camera) mediaFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/videos/DCIM/100GOPRO/")
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.media {
		if m.Name == name {
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, m.Body)
			return
		}
	}
	http.NotFound(w, r)
}

// SetDown makes every request fail at the connection level.
func (c *Camera) SetDown(down bool) { c.mu.Lock(); c.down = down; c.mu.Unlock() }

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
