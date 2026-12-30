package camera

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestImageSettingsControlsSetModeBeforeManualExposure(t *testing.T) {
	manual := ImageSettings{AutoExposure: false, ExposureTime: 156, Gain: 40, Brightness: 128, PowerLine: 1}
	want := []string{"power_line_frequency=1", "auto_exposure=1", "exposure_dynamic_framerate=0", "brightness=128", "gain=40", "exposure_time_absolute=156"}
	if got := manual.controls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("manual controls = %v, want %v", got, want)
	}
	auto := manual
	auto.AutoExposure = true
	auto.DynamicFramerate = true
	for _, control := range auto.controls() {
		if control == "exposure_time_absolute=156" || control == "gain=40" {
			t.Fatalf("automatic exposure must not write %s", control)
		}
	}
	if auto.controls()[1] != "auto_exposure=3" || auto.controls()[2] != "exposure_dynamic_framerate=1" {
		t.Fatalf("auto controls = %v", auto.controls())
	}
}

func TestImageSettingsValidate(t *testing.T) {
	ok := ImageSettings{ExposureTime: 250, Gain: 0, Brightness: 128, PowerLine: 1}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]ImageSettings{
		"exposure":   {ExposureTime: 2, PowerLine: 1},
		"gain":       {ExposureTime: 250, Gain: 256, PowerLine: 1},
		"brightness": {ExposureTime: 250, Brightness: -1, PowerLine: 1},
		"power line": {ExposureTime: 250, PowerLine: 3},
	} {
		if bad.validate() == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}

func TestControlOutputReadsMenuValues(t *testing.T) {
	values := parseFocusControlOutput([]byte("gain: 0\nauto_exposure: 3 (Aperture Priority Mode)\npower_line_frequency: 1 (50 Hz)\n"))
	if values["auto_exposure"] != 3 || values["power_line_frequency"] != 1 || values["gain"] != 0 {
		t.Fatalf("values = %v", values)
	}
}

// A successful set-ctrl is only a transport acknowledgement. This stand-in
// reports independently chosen device values on the subsequent queries.
func cameraControlFixture(t *testing.T) *Manager {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("v4l2-ctl fixture requires a POSIX shell")
	}
	dir := t.TempDir()
	const script = `#!/bin/sh
case "$3" in
  --set-ctrl=*) exit 0 ;;
  --get-ctrl=focus_automatic_continuous) echo "focus_automatic_continuous: $CAMERA_AUTO" ;;
  --get-ctrl=focus_absolute) echo "focus_absolute: $CAMERA_FOCUS" ;;
  --get-ctrl=auto_exposure,*) echo "$CAMERA_IMAGE" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "v4l2-ctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CAMERA_AUTO", "0")
	t.Setenv("CAMERA_FOCUS", "15")
	t.Setenv("CAMERA_IMAGE", manualImageReadback)
	m, err := New(Config{ExternalDevice: "camera-test", ExternalSettingsPath: filepath.Join(dir, "camera.json")})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const manualImageReadback = `auto_exposure: 1
exposure_time_absolute: 156
gain: 40
brightness: 128
power_line_frequency: 1
exposure_dynamic_framerate: 0`

func TestFocusReadbackBeforePersistenceAndRestore(t *testing.T) {
	m := cameraControlFixture(t)
	ctx := t.Context()
	if _, err := m.SetFocus(ctx, false, 30); err == nil || !strings.Contains(err.Error(), "focus 15, requested 30") {
		t.Fatalf("mismatched focus: %v", err)
	}
	if _, err := os.Stat(m.settingsPath); !os.IsNotExist(err) {
		t.Fatalf("unverified focus was saved: %v", err)
	}
	if _, err := m.SetFocus(ctx, false, 15); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CAMERA_FOCUS", "30")
	if err := m.applyStored(ctx); err == nil || !strings.Contains(err.Error(), "focus 30, requested 15") {
		t.Fatalf("unverified reconnect: %v", err)
	}
	if _, err := m.SetFocus(ctx, true, 15); err == nil {
		t.Fatal("autofocus mode mismatch accepted")
	}
	t.Setenv("CAMERA_AUTO", "1")
	if status, err := m.SetFocus(ctx, true, 15); err != nil || status.Absolute != 30 {
		t.Fatalf("autofocus should permit a moving lens: %+v, %v", status, err)
	}
}

func TestImageReadbackBeforePersistenceAndRestore(t *testing.T) {
	m := cameraControlFixture(t)
	ctx := t.Context()
	manual := ImageSettings{ExposureTime: 156, Gain: 40, Brightness: 128, PowerLine: 1}
	if _, err := m.SetFocus(ctx, false, 15); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetImage(ctx, manual); err != nil {
		t.Fatal(err)
	}
	for _, assignment := range manual.controls() {
		name, _, _ := strings.Cut(assignment, "=")
		t.Setenv("CAMERA_IMAGE", strings.Replace(manualImageReadback, name+": ", name+": 9", 1))
		if _, err := m.SetImage(ctx, manual); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("accepted mismatched %s: %v", name, err)
		}
	}
	if err := m.applyStored(ctx); err == nil {
		t.Fatal("reconnect accepted an exposure mismatch")
	}
	auto := ImageSettings{AutoExposure: true, ExposureTime: 250, Gain: 0, Brightness: 128, PowerLine: 1}
	if _, err := m.SetImage(ctx, auto); err == nil {
		t.Fatal("unverified auto mode accepted")
	}
	stored, err := m.loadStoredLocked()
	if err != nil || stored.Focus == nil || stored.Focus.Absolute != 15 || stored.Image == nil || *stored.Image != manual {
		t.Fatalf("prior verified settings lost: %+v, %v", stored, err)
	}
	t.Setenv("CAMERA_IMAGE", strings.Replace(manualImageReadback, "auto_exposure: 1", "auto_exposure: 3", 1))
	status, err := m.SetImage(ctx, auto)
	if err != nil || status.Gain != 40 || status.ExposureTime != 156 {
		t.Fatalf("dynamic controls: %+v, %v", status, err)
	}
}

func TestCameraControlsReturnPersistenceErrors(t *testing.T) {
	m := cameraControlFixture(t)
	if err := os.WriteFile(m.settingsPath, []byte("broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetFocus(t.Context(), false, 15); err == nil || !strings.Contains(err.Error(), "save camera focus") {
		t.Fatalf("failed focus save: %v", err)
	}
	if data, err := os.ReadFile(m.settingsPath); err != nil || string(data) != "broken json" {
		t.Fatalf("overwrote unreadable settings: %q, %v", data, err)
	}
	m.settingsPath = filepath.Join(m.settingsPath, "camera.json")
	manual := ImageSettings{ExposureTime: 156, Gain: 40, Brightness: 128, PowerLine: 1}
	if _, err := m.SetImage(t.Context(), manual); err == nil || !strings.Contains(err.Error(), "save camera exposure") {
		t.Fatalf("failed exposure save: %v", err)
	}
}
