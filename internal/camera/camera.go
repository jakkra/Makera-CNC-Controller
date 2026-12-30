// Package camera owns the fixed, operator-configured camera upstreams used by
// the web API.  It deliberately has no request-time URL input: browser clients
// can only use the same-origin routes exposed by internal/api.
package camera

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
	"sync"
	"time"
)

var ErrNotConfigured = errors.New("camera source is not configured")
var ErrFocusUnavailable = errors.New("external camera focus controls are not configured")

const (
	ExternalModeMJPEG    = "mjpeg"
	ExternalModeSnapshot = "snapshot"
)

// Config is process-start configuration. URLs are supplied by the operator,
// never by a browser request.
type Config struct {
	// BuiltinMachineAddr resolves the pinned CNC identity for each new camera connection.
	BuiltinMachineAddr func() (string, error)
	BuiltinWSURL       string
	BuiltinDerived     bool
	ExternalURL        string
	// ExternalStatusURL optionally points at a ustreamer /state endpoint.
	ExternalStatusURL string
	// ExternalMode is intentionally explicit because a snapshot needs periodic
	// browser reloads while an MJPEG response must stay open. Empty defaults to
	// MJPEG for backwards-compatible streaming behavior.
	ExternalMode   string
	ExternalDevice string
	// ExternalSettingsPath keeps the operator's focus and exposure choices so
	// they can be applied again after the camera is reconnected.
	ExternalSettingsPath string
	// HTTPClient is primarily useful for tests. Nil selects a client that does
	// not use environment proxies or follow redirects to another endpoint.
	HTTPClient *http.Client
}

// SourceStatus intentionally reports configuration, not liveness. A camera
// connection is made only when its same-origin stream endpoint is opened, so
// calling a configured source "connected" here would be misleading.
type SourceStatus struct {
	Configured       bool   `json:"configured"`
	State            string `json:"state"`
	Transport        string `json:"transport,omitempty"`
	Mode             string `json:"mode,omitempty"`
	Derived          bool   `json:"derived,omitempty"`
	StreamURL        string `json:"stream_url,omitempty"`
	FramesURL        string `json:"frames_url,omitempty"`
	HealthConfigured bool   `json:"health_configured,omitempty"`
	Online           *bool  `json:"online,omitempty"`
}

type Status struct {
	Builtin  SourceStatus `json:"builtin"`
	External SourceStatus `json:"external"`
}

type FocusStatus struct {
	Available bool `json:"available"`
	Autofocus bool `json:"autofocus"`
	Absolute  int  `json:"absolute"`
	Min       int  `json:"min"`
	Max       int  `json:"max"`
	Step      int  `json:"step"`
}

// Manager holds validated fixed upstreams.
type Manager struct {
	builtinMachineAddr            func() (string, error)
	builtin                       *url.URL
	builtinDerived                bool
	external                      *url.URL
	externalStatus                *url.URL
	externalMode                  string
	externalDevice                string
	settingsPath                  string
	httpClient                    *http.Client
	focusMu                       sync.Mutex
	builtinStream, externalStream stream
}

func New(cfg Config) (*Manager, error) {
	builtin, err := parseSourceURL(cfg.BuiltinWSURL, "builtin WebSocket", map[string]bool{"ws": true, "wss": true})
	if err != nil {
		return nil, err
	}
	external, err := parseSourceURL(cfg.ExternalURL, "external HTTP", map[string]bool{"http": true, "https": true})
	if err != nil {
		return nil, err
	}
	externalStatus, err := parseSourceURL(cfg.ExternalStatusURL, "external camera status HTTP", map[string]bool{"http": true, "https": true})
	if err != nil {
		return nil, err
	}
	externalMode, err := normalizeExternalMode(cfg.ExternalMode)
	if err != nil {
		return nil, err
	}
	client := cfg.HTTPClient
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		transport.TLSHandshakeTimeout = 5 * time.Second
		transport.ResponseHeaderTimeout = 10 * time.Second
		client = &http.Client{
			Transport: transport,
		}
	} else {
		// Do not let a test or future embedding caller accidentally turn this
		// fixed-source proxy into a redirect-following proxy.
		clone := *client
		client = &clone
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Manager{builtinMachineAddr: cfg.BuiltinMachineAddr, builtin: builtin, builtinDerived: builtin != nil && cfg.BuiltinDerived, external: external, externalStatus: externalStatus, externalMode: externalMode, externalDevice: strings.TrimSpace(cfg.ExternalDevice), settingsPath: strings.TrimSpace(cfg.ExternalSettingsPath), httpClient: client}, nil
}

func normalizeExternalMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return ExternalModeMJPEG, nil
	}
	if mode != ExternalModeMJPEG && mode != ExternalModeSnapshot {
		return "", fmt.Errorf("external camera mode must be %q or %q", ExternalModeMJPEG, ExternalModeSnapshot)
	}
	return mode, nil
}

func parseSourceURL(raw, label string, schemes map[string]bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.Contains(raw, "#") {
		return nil, fmt.Errorf("%s URL must not contain a fragment", label)
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%s URL must be an absolute URL", label)
	}
	if !schemes[strings.ToLower(u.Scheme)] {
		return nil, fmt.Errorf("%s URL has unsupported scheme %q", label, u.Scheme)
	}
	if u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%s URL must not contain credentials or a fragment", label)
	}
	return u, nil
}

// DeriveBuiltinWSURL maps a fixed TCP -machine host or host:port to the Z1
// built-in camera endpoint. It intentionally does not derive from UDP
// discovery: doing so would change an operator's configured camera source at
// runtime.
func DeriveBuiltinWSURL(machineAddr string) (string, error) {
	raw := strings.TrimSpace(machineAddr)
	if raw == "" {
		return "", errors.New("machine address is empty")
	}
	if strings.Contains(raw, "://") {
		return "", fmt.Errorf("invalid machine host %q", machineAddr)
	}
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		// -machine also accepts a bare hostname or IP. An unbracketed IPv6
		// literal is valid as a bare host, but paths and URL-like values are not.
		host = strings.Trim(raw, "[]")
	}
	if host == "" || strings.ContainsAny(host, "/?#@") {
		return "", fmt.Errorf("invalid machine host %q", machineAddr)
	}
	u := &url.URL{Scheme: "ws", Host: net.JoinHostPort(host, "82"), Path: "/ws_video"}
	return u.String(), nil
}

func (m *Manager) Status() Status {
	if m == nil {
		return DisabledStatus()
	}
	status := DisabledStatus()
	if m.builtin != nil || m.builtinMachineAddr != nil {
		status.Builtin = SourceStatus{Configured: true, State: "configured", Transport: "websocket-jpeg", Derived: m.builtinDerived || m.builtinMachineAddr != nil, StreamURL: "/api/camera/builtin/ws"}
	}
	if m.external != nil {
		status.External = SourceStatus{Configured: true, State: "configured", Transport: "http-" + m.externalMode, Mode: m.externalMode, HealthConfigured: m.externalStatus != nil, StreamURL: "/api/camera/external", FramesURL: "/api/camera/external/ws"}
	}
	return status
}

func DisabledStatus() Status {
	return Status{
		Builtin:  SourceStatus{State: "not_configured"},
		External: SourceStatus{State: "not_configured"},
	}
}

func (m *Manager) BuiltinWSURL() string {
	if m == nil {
		return ""
	}
	if m.builtin == nil && m.builtinMachineAddr != nil {
		addr, err := m.builtinMachineAddr()
		if err != nil {
			return ""
		}
		u, err := DeriveBuiltinWSURL(addr)
		if err != nil {
			return ""
		}
		return u
	}
	if m.builtin == nil {
		return ""
	}
	return m.builtin.String()
}

// ExternalResponse opens the configured source with no caller-controlled URL,
// headers, credentials, or redirect destination.
func (m *Manager) ExternalResponse(ctx context.Context) (*http.Response, error) {
	if m == nil || m.external == nil {
		return nil, ErrNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.external.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "multipart/x-mixed-replace, image/jpeg, image/png;q=0.9")
	return m.httpClient.Do(req)
}

func (m *Manager) Focus(ctx context.Context) (FocusStatus, error) {
	if m == nil || m.externalDevice == "" {
		return FocusStatus{}, ErrFocusUnavailable
	}
	m.focusMu.Lock()
	defer m.focusMu.Unlock()
	return m.readFocusLocked(ctx)
}

func (m *Manager) SetFocus(ctx context.Context, autofocus bool, absolute int) (FocusStatus, error) {
	if m == nil || m.externalDevice == "" {
		return FocusStatus{}, ErrFocusUnavailable
	}
	m.focusMu.Lock()
	defer m.focusMu.Unlock()
	focus := storedFocus{Autofocus: autofocus, Absolute: absolute}
	observed, err := m.applyFocusLocked(ctx, focus)
	if err != nil {
		return FocusStatus{}, err
	}
	if err := m.updateStoredLocked(func(stored *storedCameraSettings) { stored.Focus = &focus }); err != nil {
		return observed, fmt.Errorf("save camera focus: %w", err)
	}
	return observed, nil
}

func (m *Manager) applyFocusLocked(ctx context.Context, focus storedFocus) (FocusStatus, error) {
	if focus.Absolute < 0 || focus.Absolute > 250 || focus.Absolute%5 != 0 {
		return FocusStatus{}, fmt.Errorf("focus value must be between 0 and 250 in steps of 5")
	}
	auto := "0"
	if focus.Autofocus {
		auto = "1"
	}
	if _, err := m.runV4L2(ctx, "--set-ctrl=focus_automatic_continuous="+auto); err != nil {
		return FocusStatus{}, fmt.Errorf("set camera autofocus: %w", err)
	}
	if !focus.Autofocus {
		if _, err := m.runV4L2(ctx, "--set-ctrl=focus_absolute="+strconv.Itoa(focus.Absolute)); err != nil {
			return FocusStatus{}, fmt.Errorf("set camera focus: %w", err)
		}
	}
	observed, err := m.readFocusLocked(ctx)
	if err != nil {
		return FocusStatus{}, err
	}
	if observed.Autofocus != focus.Autofocus {
		return observed, fmt.Errorf("camera reported autofocus %t, requested %t", observed.Autofocus, focus.Autofocus)
	}
	if !focus.Autofocus && observed.Absolute != focus.Absolute {
		return observed, fmt.Errorf("camera reported focus %d, requested %d", observed.Absolute, focus.Absolute)
	}
	return observed, nil
}

func (m *Manager) readFocusLocked(ctx context.Context) (FocusStatus, error) {
	autoOutput, err := m.runV4L2(ctx, "--get-ctrl=focus_automatic_continuous")
	if err != nil {
		return FocusStatus{}, fmt.Errorf("read camera focus: %w", err)
	}
	values := parseFocusControlOutput(autoOutput)
	autofocus, okAuto := values["focus_automatic_continuous"]
	if !okAuto {
		return FocusStatus{}, fmt.Errorf("camera did not report autofocus control")
	}
	absolute := 0
	absOutput, absErr := m.runV4L2(ctx, "--get-ctrl=focus_absolute")
	if absErr == nil {
		absoluteValues := parseFocusControlOutput(absOutput)
		var okAbsolute bool
		absolute, okAbsolute = absoluteValues["focus_absolute"]
		if !okAbsolute && autofocus == 0 {
			return FocusStatus{}, fmt.Errorf("camera did not report manual focus control")
		}
	} else if autofocus == 0 {
		return FocusStatus{}, fmt.Errorf("read camera focus: %w", absErr)
	}
	return FocusStatus{Available: true, Autofocus: autofocus != 0, Absolute: absolute, Min: 0, Max: 250, Step: 5}, nil
}

func parseFocusControlOutput(output []byte) map[string]int {
	values := map[string]int{}
	for _, line := range strings.Split(string(output), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 2)
		if len(parts) != 2 {
			continue
		}
		// Menu controls report "3 (Aperture Priority Mode)"; use the number.
		fields := strings.Fields(parts[1])
		if len(fields) == 0 {
			continue
		}
		value, parseErr := strconv.Atoi(fields[0])
		if parseErr == nil {
			values[strings.TrimSpace(parts[0])] = value
		}
	}
	return values
}

// StatusWithHealth distinguishes a streamer's fallback JPEG from actual video.
// A failed status lookup is unknown, never proof that a USB camera is absent.
func (m *Manager) StatusWithHealth(ctx context.Context) Status {
	status := m.Status()
	if m == nil || m.externalStatus == nil || !status.External.Configured {
		return status
	}
	status.External.State = "health_unavailable"
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.externalStatus.String(), nil)
	if err != nil {
		return status
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return status
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status
	}
	var health struct {
		OK     bool `json:"ok"`
		Result struct {
			Source struct {
				Online *bool `json:"online"`
			} `json:"source"`
		} `json:"result"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health) != nil || !health.OK || health.Result.Source.Online == nil {
		return status
	}
	status.External.Online = health.Result.Source.Online
	status.External.State = "online"
	if !*status.External.Online {
		status.External.State = "no_video"
	}
	return status
}
