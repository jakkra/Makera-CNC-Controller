package main

import (
	"context"
	"log"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/uwin/cnc-proxy/internal/actioncam"
	"github.com/uwin/cnc-proxy/internal/machine"
)

// actionCamFlags is the process-start GoPro configuration. Secrets are never
// flags: the AP password stays in NetworkManager and the credentials file
// is only read for its first line (the BLE address).
type actionCamFlags struct {
	enable          bool
	host            string
	credentialsFile string
	bleWakeCmd      string
	nmConnection    string
	wifiInterface   string
	usb             bool
	dataDir         string
}

// buildActionCam returns nil, nil when the action camera is disabled.
func buildActionCam(f actionCamFlags) (*actioncam.Manager, *actioncam.Automation, error) {
	if !f.enable {
		return nil, nil, nil
	}
	cfg := actioncam.Config{Host: f.host}
	switch {
	case strings.TrimSpace(f.bleWakeCmd) != "":
		cfg.Waker = &actioncam.CommandWaker{Argv: strings.Fields(f.bleWakeCmd)}
	case strings.TrimSpace(f.credentialsFile) != "":
		path := f.credentialsFile
		cfg.Waker = &actioncam.BlueZWaker{Address: func() (string, error) { return actioncam.ReadBLEAddress(path) }}
	}
	if strings.TrimSpace(f.nmConnection) != "" {
		cfg.Joiner = &actioncam.NMCLIJoiner{Connection: f.nmConnection, Interface: f.wifiInterface}
	}
	if f.usb {
		cfg.USBDiscover = actioncam.DiscoverUSBHosts
	}
	mgr, err := actioncam.New(cfg)
	if err != nil {
		return nil, nil, err
	}
	auto := actioncam.NewAutomation(mgr, actioncam.NewPolicyStore(filepath.Join(f.dataDir, "actioncam-policy.json")), actioncam.AutomationOptions{})
	if st := auto.Status(); st.LastError != "" {
		log.Printf("actioncam: %s (using defaults)", st.LastError)
	}
	log.Printf("actioncam: GoPro at %s, USB=%t, BLE wake=%t, Wi-Fi join=%t, automation=%t", f.host, f.usb, cfg.Waker != nil, cfg.Joiner != nil, auto.Policy().Enabled)
	return mgr, auto, nil
}

// runActionCam starts keep-alive and the job policy. statuses is a machine
// status subscription; unsubscribe runs when ctx ends.
func runActionCam(ctx context.Context, mgr *actioncam.Manager, auto *actioncam.Automation, statuses <-chan machine.Status, unsubscribe func()) {
	if mgr == nil {
		return
	}
	go mgr.Run(ctx)
	go func() {
		defer unsubscribe()
		auto.Run(ctx, statuses)
	}()
}

// buildActionCamLive offers the GoPro live view when ffmpeg is installed to
// decode the camera's preview stream. A nil Manager yields nil.
func buildActionCamLive(m *actioncam.Manager) *actioncam.Live {
	if m == nil {
		return nil
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		log.Printf("actioncam: ffmpeg not found, GoPro live view is off: %v", err)
		return nil
	}
	// The preview stream is not turned like recordings are, so turn it here
	// while the camera reports it hangs upside down.
	upsideDown := func() bool {
		st := m.Snapshot().Camera
		return st != nil && st.UpsideDown
	}
	return actioncam.NewLive(m, actioncam.LiveConfig{Decoder: actioncam.FFmpegLiveDecoder(ffmpeg, 15, upsideDown)})
}
