// Package actioncam controls a GoPro HERO8 Black used as a job recorder.
//
// The camera sits inside the machine enclosure on battery, so every link is
// wireless: Bluetooth LE only wakes the camera's Wi-Fi access point, the host
// joins that access point through NetworkManager, and everything else uses
// the camera's legacy gpControl HTTP API on 10.5.5.9. Nothing here talks to
// the CNC machine; the automation policy only consumes observed status.
package actioncam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Mode is the camera capture mode exposed by Sensei.
type Mode string

const (
	ModeVideo          Mode = "video"
	ModeTimelapseVideo Mode = "timelapse_video"
	ModeTimelapsePhoto Mode = "timelapse_photo"
	// ModePhoto is a single still. It is used for preview photos and is not
	// a capture mode (ParseMode rejects it).
	ModePhoto Mode = "photo"
)

// HERO8 flat modes reported by status 89.
const (
	flatModeVideo          = 12
	flatModeTimelapseVideo = 13
	flatModeTimelapsePhoto = 20
	flatModePhoto          = 17
)

// Status and setting ids from the HERO8 gpControl schema.
const (
	statusBatteryBars      = "2"
	statusHot              = "6"
	statusBusy             = "8"
	statusEncoding         = "10"
	statusVideoProgress    = "13"
	statusSDStatus         = "33"
	statusRemainingPhotos  = "34"
	statusRemainingVideo   = "35"
	statusRemainingSpaceKB = "54"
	statusRemainingTLV     = "64"
	statusAPState          = "69"
	statusBatteryPercent   = "70"
	statusSystemReady      = "82"
	statusFlatMode         = "89"
	// statusOrientation is how the camera hangs: 0 upright, 1 upside down,
	// 2 and 3 on its sides.
	statusOrientation = "86"

	settingTimelapseVideoInterval = "5"
	settingTimelapsePhotoInterval = "30"
)

// Intervals both time-lapse modes accept, in seconds.
var intervalChoices = []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300, 1800, 3600}

// Time-lapse video (setting 5) uses an option index rather than seconds.
var timelapseVideoIntervalOption = map[float64]int{
	0.5: 0, 1: 1, 2: 2, 5: 3, 10: 4, 30: 5, 60: 6, 120: 7, 300: 8, 1800: 9, 3600: 10,
}

// IntervalChoices returns the supported time-lapse intervals in seconds.
func IntervalChoices() []float64 { return append([]float64(nil), intervalChoices...) }

// ValidInterval reports whether seconds is one of the camera's fixed choices.
func ValidInterval(seconds float64) bool {
	_, ok := timelapseVideoIntervalOption[seconds]
	return ok
}

// ParseMode validates a mode name.
func ParseMode(raw string) (Mode, error) {
	switch m := Mode(strings.TrimSpace(raw)); m {
	case ModeVideo, ModeTimelapseVideo, ModeTimelapsePhoto:
		return m, nil
	default:
		return "", fmt.Errorf("unsupported capture mode %q", raw)
	}
}

func (m Mode) flatMode() int {
	switch m {
	case ModeVideo:
		return flatModeVideo
	case ModeTimelapseVideo:
		return flatModeTimelapseVideo
	case ModeTimelapsePhoto:
		return flatModeTimelapsePhoto
	case ModePhoto:
		return flatModePhoto
	}
	return -1
}

func modeFromFlat(flat int) Mode {
	switch flat {
	case flatModeVideo:
		return ModeVideo
	case flatModeTimelapseVideo:
		return ModeTimelapseVideo
	case flatModeTimelapsePhoto:
		return ModeTimelapsePhoto
	case flatModePhoto:
		return ModePhoto
	}
	return ""
}

// Info is the camera identity from /gp/gpControl/info.
type Info struct {
	Model    string `json:"model"`
	Firmware string `json:"firmware"`
	Serial   string `json:"-"`
}

// CameraStatus is the parsed subset of /gp/gpControl/status Sensei uses.
type CameraStatus struct {
	FlatMode               int     `json:"flat_mode"`
	Mode                   Mode    `json:"mode,omitempty"`
	Recording              bool    `json:"recording"`
	Encoding               bool    `json:"encoding"`
	Ready                  bool    `json:"ready"`
	RecordingSeconds       int     `json:"recording_seconds"`
	BatteryPercent         int     `json:"battery_percent"`
	BatteryBars            int     `json:"battery_bars"`
	Hot                    bool    `json:"hot"`
	SDStatus               int     `json:"sd_status"`
	RemainingSpaceMB       int     `json:"remaining_space_mb"`
	RemainingVideoSec      int     `json:"remaining_video_seconds"`
	RemainingTimelapseSec  int     `json:"remaining_timelapse_seconds"`
	RemainingPhotos        int     `json:"remaining_photos"`
	TimelapseVideoInterval float64 `json:"timelapse_video_interval_seconds"`
	TimelapsePhotoInterval float64 `json:"timelapse_photo_interval_seconds"`
	// UpsideDown is set while the camera hangs upside down. Recordings carry
	// a rotation flag for this; the live preview does not.
	UpsideDown bool `json:"upside_down,omitempty"`
}

// Busy reports whether the camera is capturing or still finalizing a file.
func (s CameraStatus) Busy() bool { return s.Recording || s.Encoding }

// Client speaks the HERO8 legacy gpControl HTTP API. It is safe for
// concurrent use, but the camera itself is not: callers serialize commands.
type Client struct {
	base      *url.URL
	mediaBase *url.URL
	http      *http.Client
}

// NewClient builds a client for host (normally 10.5.5.9). A nil httpClient
// selects one with short timeouts and no proxy or redirects.
func NewClient(host string, httpClient *http.Client) (*Client, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, errors.New("camera host is empty")
	}
	if !strings.Contains(host, "://") {
		host = "http://" + host
	}
	base, err := url.Parse(host)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return nil, fmt.Errorf("invalid camera host %q", host)
	}
	base.Path, base.RawQuery, base.Fragment = "", "", ""
	media := *base
	if base.Port() == "" {
		media.Host = net.JoinHostPort(base.Hostname(), "8080")
	}
	if httpClient == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.DialContext = (&net.Dialer{Timeout: 3 * time.Second}).DialContext
		transport.ResponseHeaderTimeout = 8 * time.Second
		transport.MaxIdleConnsPerHost = 2
		httpClient = &http.Client{Transport: transport}
	} else {
		clone := *httpClient
		httpClient = &clone
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: base, mediaBase: &media, http: httpClient}, nil
}

func (c *Client) get(ctx context.Context, base *url.URL, path string, query url.Values, limit int64) ([]byte, error) {
	u := *base
	u.Path = path
	if query != nil {
		u.RawQuery = query.Encode()
	}
	return c.getURL(ctx, u, path, limit)
}

func (c *Client) getURL(ctx context.Context, u url.URL, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("camera %s: HTTP %d", path, resp.StatusCode)
	}
	return body, nil
}

func (c *Client) command(ctx context.Context, path string, query url.Values) error {
	_, err := c.get(ctx, c.base, path, query, 64<<10)
	return err
}

// Info reads the camera identity.
func (c *Client) Info(ctx context.Context) (Info, error) {
	body, err := c.get(ctx, c.base, "/gp/gpControl/info", nil, 64<<10)
	if err != nil {
		return Info{}, err
	}
	var raw struct {
		Info struct {
			ModelName string `json:"model_name"`
			Firmware  string `json:"firmware_version"`
			Serial    string `json:"serial_number"`
		} `json:"info"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Info{}, fmt.Errorf("camera info: %w", err)
	}
	if raw.Info.ModelName == "" {
		return Info{}, errors.New("camera info: missing model name")
	}
	return Info{Model: raw.Info.ModelName, Firmware: raw.Info.Firmware, Serial: raw.Info.Serial}, nil
}

// Status reads and parses the camera status.
func (c *Client) Status(ctx context.Context) (CameraStatus, error) {
	body, err := c.get(ctx, c.base, "/gp/gpControl/status", nil, 256<<10)
	if err != nil {
		return CameraStatus{}, err
	}
	return parseStatus(body)
}

func parseStatus(body []byte) (CameraStatus, error) {
	var raw struct {
		Status   map[string]json.RawMessage `json:"status"`
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(stripControlBytes(body), &raw); err != nil {
		return CameraStatus{}, fmt.Errorf("camera status: %w", err)
	}
	if len(raw.Status) == 0 {
		return CameraStatus{}, errors.New("camera status: empty status object")
	}
	num := func(m map[string]json.RawMessage, key string) (int, bool) {
		v, ok := m[key]
		if !ok {
			return 0, false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(v)))
		return n, err == nil
	}
	st := CameraStatus{}
	flat, ok := num(raw.Status, statusFlatMode)
	if !ok {
		return CameraStatus{}, errors.New("camera status: missing current mode")
	}
	st.FlatMode = flat
	st.Mode = modeFromFlat(flat)
	if v, _ := num(raw.Status, statusBusy); v != 0 {
		st.Recording = true
	}
	if v, _ := num(raw.Status, statusEncoding); v != 0 {
		st.Encoding = true
	}
	if v, ok := num(raw.Status, statusSystemReady); ok {
		st.Ready = v != 0
	} else {
		st.Ready = true
	}
	st.RecordingSeconds, _ = num(raw.Status, statusVideoProgress)
	st.BatteryPercent, _ = num(raw.Status, statusBatteryPercent)
	st.BatteryBars, _ = num(raw.Status, statusBatteryBars)
	if v, _ := num(raw.Status, statusHot); v != 0 {
		st.Hot = true
	}
	st.SDStatus, _ = num(raw.Status, statusSDStatus)
	if v, _ := num(raw.Status, statusOrientation); v == 1 {
		st.UpsideDown = true
	}
	if kb, ok := num(raw.Status, statusRemainingSpaceKB); ok {
		st.RemainingSpaceMB = kb / 1000
	}
	st.RemainingVideoSec, _ = num(raw.Status, statusRemainingVideo)
	st.RemainingTimelapseSec, _ = num(raw.Status, statusRemainingTLV)
	st.RemainingPhotos, _ = num(raw.Status, statusRemainingPhotos)
	if opt, ok := num(raw.Settings, settingTimelapseVideoInterval); ok {
		for seconds, option := range timelapseVideoIntervalOption {
			if option == opt {
				st.TimelapseVideoInterval = seconds
			}
		}
	}
	if secs, ok := num(raw.Settings, settingTimelapsePhotoInterval); ok {
		if secs == 0 {
			st.TimelapsePhotoInterval = 0.5
		} else {
			st.TimelapsePhotoInterval = float64(secs)
		}
	}
	return st, nil
}

// stripControlBytes blanks raw control bytes, which JSON forbids inside
// strings. HERO8 Labs firmware has served them in status 29/30 (SSID
// fields) over USB (seen 2026-12-05); the numeric fields Sensei reads are
// unaffected.
func stripControlBytes(body []byte) []byte {
	var out []byte
	for i, b := range body {
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' {
			if out == nil {
				out = append([]byte(nil), body...)
			}
			out[i] = ' '
		}
	}
	if out == nil {
		return body
	}
	return out
}

// WebcamExit leaves USB webcam mode. While the webcam preview has been
// used, HERO8 answers the shutter with HTTP 500 until this is called
// (verified 2026-12-05); outside webcam mode it is a no-op.
func (c *Client) WebcamExit(ctx context.Context) error {
	return c.command(ctx, "/gp/gpWebcam/EXIT", nil)
}

// Shutter starts (true) or stops (false) capture in the current mode.
func (c *Client) Shutter(ctx context.Context, on bool) error {
	p := "0"
	if on {
		p = "1"
	}
	return c.command(ctx, "/gp/gpControl/command/shutter", url.Values{"p": {p}})
}

// SelectMode switches the camera into mode with the legacy mode/sub_mode
// call. On HERO8 Labs HD8.01.02.51.75 set_mode answers 200 but does not
// change the mode (verified 2026-12-04); sub_mode does: video group 0 has
// video (0) and time-lapse video (1), multishot group 2 has time-lapse
// photo (1). Callers verify the switch through status 89.
func (c *Client) SelectMode(ctx context.Context, mode Mode) error {
	var group, sub string
	switch mode {
	case ModeVideo:
		group, sub = "0", "0"
	case ModeTimelapseVideo:
		group, sub = "0", "1"
	case ModeTimelapsePhoto:
		group, sub = "2", "1"
	case ModePhoto:
		group, sub = "1", "1"
	default:
		return fmt.Errorf("unsupported capture mode %q", mode)
	}
	return c.command(ctx, "/gp/gpControl/command/sub_mode", url.Values{"mode": {group}, "sub_mode": {sub}})
}

// SetInterval sets the time-lapse interval for mode.
func (c *Client) SetInterval(ctx context.Context, mode Mode, seconds float64) error {
	option, ok := timelapseVideoIntervalOption[seconds]
	if !ok {
		return fmt.Errorf("unsupported time-lapse interval %gs", seconds)
	}
	switch mode {
	case ModeTimelapseVideo:
		return c.command(ctx, "/gp/gpControl/setting/"+settingTimelapseVideoInterval+"/"+strconv.Itoa(option), nil)
	case ModeTimelapsePhoto:
		value := int(seconds)
		if seconds < 1 {
			value = 0
		}
		return c.command(ctx, "/gp/gpControl/setting/"+settingTimelapsePhotoInterval+"/"+strconv.Itoa(value), nil)
	default:
		return fmt.Errorf("mode %q has no interval", mode)
	}
}

// SetDateTime sets the camera clock so file timestamps match job history.
func (c *Client) SetDateTime(ctx context.Context, t time.Time) error {
	// The query is a literal %-separated list of hex bytes; build it by hand
	// because url.Values would escape the percent signs.
	p := fmt.Sprintf("%%%02x%%%02x%%%02x%%%02x%%%02x%%%02x", t.Year()-2000, int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second())
	u := *c.base
	u.Path = "/gp/gpControl/command/setup/date_time"
	u.RawQuery = "p=" + p
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("camera date_time: HTTP %d", resp.StatusCode)
	}
	return nil
}

// MediaFile is one file on the camera's SD card.
type MediaFile struct {
	Folder    string    `json:"folder"`
	Name      string    `json:"name"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
	// Photos is how many photos a group entry (burst or time-lapse photos,
	// named G<group><first>.JPG) stands for; 0 for a single file.
	Photos int `json:"photos,omitempty"`
}

// isGroupName tells a photo group entry (G0010009.JPG) from a single photo
// (GOPR0001.JPG) or a video (GH010027.MP4).
func isGroupName(name string) bool {
	if len(name) != 12 || name[0] != 'G' || !strings.EqualFold(name[8:], ".JPG") {
		return false
	}
	for _, r := range name[1:8] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// MediaList lists the files on the SD card, oldest first as the camera
// reports them.
func (c *Client) MediaList(ctx context.Context) ([]MediaFile, error) {
	body, err := c.get(ctx, c.mediaBase, "/gp/gpMediaList", nil, 8<<20)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Media []struct {
			D  string `json:"d"`
			FS []struct {
				N   string `json:"n"`
				Cre string `json:"cre"`
				S   string `json:"s"`
				G   string `json:"g"`
				B   string `json:"b"`
				L   string `json:"l"`
			} `json:"fs"`
		} `json:"media"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("camera media list: %w", err)
	}
	var files []MediaFile
	for _, dir := range raw.Media {
		if !safeMediaName(dir.D) {
			continue
		}
		for _, f := range dir.FS {
			if !safeMediaName(f.N) {
				continue
			}
			size, _ := strconv.ParseInt(f.S, 10, 64)
			cre, _ := strconv.ParseInt(f.Cre, 10, 64)
			file := MediaFile{Folder: dir.D, Name: f.N, SizeBytes: size}
			if f.G != "" {
				first, err1 := strconv.Atoi(f.B)
				last, err2 := strconv.Atoi(f.L)
				if err1 == nil && err2 == nil && last >= first {
					file.Photos = last - first + 1
				}
			}
			if cre > 0 {
				// The camera reports its local wall clock as if it were UTC.
				wall := time.Unix(cre, 0).UTC()
				file.CreatedAt = time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), 0, time.Local)
			}
			files = append(files, file)
		}
	}
	return files, nil
}

func isJPEG(b []byte) bool { return len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF }

// ErrMediaBusy is returned for file downloads while the camera records:
// HERO8 answers them with 503 "File temporarily unavailable while
// recording" (seen 2026-12-05).
var ErrMediaBusy = errors.New("the camera does not hand out files while it is recording")

// MediaStream is an open SD card file, or the byte range of it asked for.
type MediaStream struct {
	Body         io.ReadCloser
	Status       int // 200, or 206 for a range
	Length       int64
	ContentRange string
	AcceptRanges string
}

// OpenMedia streams one file from the SD card.
func (c *Client) OpenMedia(ctx context.Context, folder, name string) (io.ReadCloser, int64, error) {
	ms, err := c.OpenMediaRange(ctx, folder, name, "")
	if err != nil {
		return nil, 0, err
	}
	return ms.Body, ms.Length, nil
}

// OpenMediaRange streams one file, passing an HTTP Range header (bytes=...)
// through so a browser video player can seek.
func (c *Client) OpenMediaRange(ctx context.Context, folder, name, rangeHeader string) (*MediaStream, error) {
	if !safeMediaName(folder) || !safeMediaName(name) {
		return nil, ErrInvalidMediaPath
	}
	u := *c.mediaBase
	u.Path = "/videos/DCIM/" + folder + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
	case http.StatusServiceUnavailable:
		resp.Body.Close()
		return nil, ErrMediaBusy
	default:
		resp.Body.Close()
		return nil, fmt.Errorf("camera media: HTTP %d", resp.StatusCode)
	}
	return &MediaStream{Body: resp.Body, Status: resp.StatusCode, Length: resp.ContentLength,
		ContentRange: resp.Header.Get("Content-Range"), AcceptRanges: resp.Header.Get("Accept-Ranges")}, nil
}

// ErrInvalidMediaPath rejects folder/file names outside the camera DCIM naming.
var ErrInvalidMediaPath = errors.New("invalid media path")

// safeMediaName admits the camera's own DCIM folder and file names only.
func safeMediaName(s string) bool {
	if s == "" || len(s) > 64 || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
		default:
			return false
		}
	}
	return true
}

// DeleteMedia removes one file from the SD card through the camera's own
// storage/delete command. The path goes in unescaped ("p=100GOPRO/x.MP4"),
// as the camera expects; folder and name are checked against DCIM naming
// first, so nothing else can reach the query. A photo group entry is
// deleted with storage/delete/group, which removes every photo in it;
// plain delete would take only the first.
func (c *Client) DeleteMedia(ctx context.Context, folder, name string) error {
	if !safeMediaName(folder) || !safeMediaName(name) {
		return ErrInvalidMediaPath
	}
	path := "/gp/gpControl/command/storage/delete"
	if isGroupName(name) {
		path += "/group"
	}
	u := *c.base
	u.Path = path
	u.RawQuery = "p=" + folder + "/" + name
	_, err := c.getURL(ctx, u, path, 64<<10)
	return err
}
