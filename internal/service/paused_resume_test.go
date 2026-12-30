package service

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/gcodelog"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/protocol"
	"github.com/uwin/cnc-proxy/internal/store"
)

// fusionSetupPause mirrors the Fusion plugin's "pause before each setup"
// output: M600 precedes the tool change and the spindle start.
const fusionSetupPause = "G90 G94\nG17\nG21\nM600\n\nT4M6 \n(5)\nM400\nM851 S100\nS12000 M3\nG54\nG0 A0.\nG0 X1 Y1\nG1 Z-1 F100\nX2\n"

func TestProgramRestartsSpindleAfterPause(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		line int64
		want bool
	}{
		{"fusion setup pause at pause line", fusionSetupPause, 4, true},
		{"fusion setup pause progress past pause", fusionSetupPause, 6, true},
		{"rapids and tool change before M3", "M600\nG53 G0 Z-3\nG0 A90\nT2M6\nM3 S9000\nG1 X1 F100\n", 1, true},
		{"feed move before spindle start", "M600\nG1 X1 F100\nM3 S9000\n", 1, false},
		{"modal feed move before spindle start", "G1 X0 F100\nM600\nX1 Y1\nM3 S9000\n", 2, false},
		{"unknown modal treated as feed", "M600\nX1\nM3 S9000\n", 1, false},
		{"probe before spindle start", "M600\nG38.2 Z-10 F50\nM3 S9000\n", 1, false},
		{"program ends without cutting", "M600\nG0 Z10\nM30\n", 1, true},
		{"operator pause mid cut", "M3 S12000\nG1 X0 F100\nX1\nX2\nX3\nX4\nX5\nX6\nX7\nX8\nX9\nX10\nX11\nX12\n", 10, false},
		{"previous spindle start already executed", "G90\nM600\nM3 S12000\nG1 X0 F100\nX1\nX2\nX3\nX4\nX5\n", 8, false},
		{"later pause cannot hide feed", "M600\nG1 X1\nM600\nM3 S5000\n", 1, false},
		{"stop before feed", "M600\nM3 S12000\nM5\nG1 X1\n", 1, false},
		{"no speed", "M600\nM3 S0\nG1 X1\n", 1, false},
		{"comment before feed", "M600\n(pass) G1 X1\nM3 S9000\n", 1, false},
		{"unrelated setup speed", "M600\nM851 S100\nM3\nG1 X1\n", 1, false},
		{"ambiguous zero speed in mixed block", "M600\nS9000\nM3 S0 M8\nG1 X1\n", 1, false},
		{"ambiguous speed cannot reuse earlier speed", "M600\nS9000\nM851 S100 M4\nG1 X1\n", 1, false},
		{"feed in start block", "M600\nG1 X1 M3 S12000\n", 1, false},
		{"full circle before start", "M600\nG2 I10 J0\nM3 S12000\n", 1, false},
		{"optional spindle block", "M600\n/M3 S12000\nG1 X1\n", 1, false},
		{"optional pause", "/M600\nM3 S12000\nG1 X1\n", 1, false},
		{"full circle after earlier pause", "M600\nG2 I10 J0\nM3 S12000\nG1 X1\n", 2, false},
		{"standalone speed and dwell", "M600\nS9000\nM4\nG4 S2\nG1 X1\n", 1, true},
		{"line beyond file", "M600\n", 50, false},
	} {
		got, err := programRestartsSpindleAfterPause(strings.NewReader(tc.src), tc.line)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestProgramPauseBeforeSpindleStartCanResume(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	entry := putCachedEntry(t, svc, "setup-pause.cnc", []byte(fusionSetupPause), store.Synced)
	m.PutFile(entry.Path, []byte(fusionSetupPause))
	m.SetActivePlayback(entry.Path)
	// The player has reached the M600 on line 4; the spindle never started.
	m.SetStatus("<Run|MPos:10,20,-10|WPos:1,2,-3|S:0,0,100|P:4,30,5>")
	if paused, err := svc.PauseJob(); err != nil || paused.State != machine.Pause {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !svc.Status().JobControl.CanResume && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if control := svc.Status().JobControl; !control.Paused || !control.CanResume {
		t.Fatalf("program pause before spindle start: %+v, want resumable", control)
	}
	// An earlier successful B7 lookup cannot authorize another player.
	m.SetActivePlayback("")
	if _, err := svc.ResumeJob(); !errors.Is(err, ErrJobControlUnavailable) || slices.Contains(m.Gcodes(), "resume") {
		t.Fatalf("stale playback allowed resume: %v, %v", err, m.Gcodes())
	}
	m.SetActivePlayback(entry.Path)
	resumed, err := svc.ResumeJob()
	if err != nil || !resumed.Verified || resumed.State != machine.Run {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	if !slices.Contains(m.Gcodes(), "resume") {
		t.Fatal("resume did not reach firmware")
	}
}

func TestPausedCutIgnoresPreviewAndPendingUpload(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	cut := []byte("M3 S12000\nG1 X0 F100\nX1\nX2\nX3\nX4\nX5\nX6\nX7\nX8\n")
	entry := putCachedEntry(t, svc, "cut.nc", cut, store.Synced)
	m.PutFile(entry.Path, cut)
	m.SetActivePlayback(entry.Path)
	m.SetStatus("<Run|MPos:10,20,-10|WPos:1,2,-3|S:0,12000,100|P:4,30,5>")
	if _, err := svc.PauseJob(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for svc.playerHint().MD5 != entry.MD5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if svc.playerHint().MD5 != entry.MD5 {
		t.Fatal("paused player identity was not observed")
	}
	for _, name := range []string{"other.nc", "cut.nc"} {
		if _, err := svc.Upload(name, strings.NewReader(fusionSetupPause)); err != nil {
			t.Fatal(err)
		}
		_, err := svc.SelectActiveGcode(name)
		if name == "cut.nc" {
			if !errors.Is(err, ErrActiveGcodeUnavailable) {
				t.Fatalf("same-path replacement selected during playback: %v", err)
			}
			// A stale selection persisted before discovering the player must
			// still be unable to authorize resume.
			if err := svc.store.SetActiveGcodePath(entry.Path); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if svc.Status().JobControl.CanResume {
			t.Fatalf("selecting %s enabled resume", name)
		}
		if _, err := svc.ResumeJob(); !errors.Is(err, ErrJobControlUnavailable) || slices.Contains(m.Gcodes(), "resume") {
			t.Fatalf("selecting %s allowed resume: %v, %v", name, err, m.Gcodes())
		}
	}
}

func TestPauseBeforeFeedMoveStillRequiresSpindle(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	src := "M3 S12000\nG1 X0 F100\nX1\nX2\nX3\nX4\nX5\nX6\nX7\nX8\nX9\nX10\n"
	if _, err := svc.Upload("mid-cut.cnc", strings.NewReader(src)); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetActiveGcodePath("/sd/gcodes/mid-cut.cnc"); err != nil {
		t.Fatal(err)
	}
	m.SetStatus("<Run|MPos:10,20,-10|WPos:1,2,-3|S:0,12000,100|P:8,30,5>")
	if paused, err := svc.PauseJob(); err != nil || paused.State != machine.Pause {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	if control := svc.Status().JobControl; control.CanResume {
		t.Fatalf("mid-cut pause with stopped spindle: %+v, want not resumable", control)
	}
	if _, err := svc.ResumeJob(); !errors.Is(err, ErrJobControlUnavailable) {
		t.Fatalf("mid-cut resume: %v", err)
	}
	if slices.Contains(m.Gcodes(), "resume") {
		t.Fatal("resume reached firmware with spindle stopped mid-cut")
	}
}

func observePausedPlayer(t *testing.T, svc *Service, entry store.Entry, line int) {
	t.Helper()
	svc.activeProbeMu.Lock()
	svc.activePlayback = protocol.PlayStatus{Path: entry.Path, MD5: entry.MD5}
	svc.activeProbeLoaded = true
	svc.activeProbeMu.Unlock()
	svc.observeExecutionStatus(machine.Status{
		State: machine.Pause, ObservedAt: time.Now(), Progress: []float64{float64(line), 35, 10},
		Spindle: &machine.Spindle{TargetRPM: 9000, Override: 100},
	})
}

func TestPausedSpindleDefaultsFollowPlayerAndLine(t *testing.T) {
	svc, st := newService(t)
	first := putCachedEntry(t, svc, "part.nc", []byte("M4 S9000\nG1 X1\nM3 S12000\n"), store.Synced)
	observePausedPlayer(t, svc, first, 1)
	svc.recordExecutionCommand("M5", gcodelog.SourceAPI, time.Now())
	if got := st.ExecutionContext().Spindle; got.Direction != "M4" || got.PlayerPath != first.Path || got.PlayerMD5 != first.MD5 || got.PlayerLine != 1 {
		t.Fatalf("stop lost checkpoint identity: %+v", got)
	}
	// A repeated report may still contain the pre-stop target.
	observePausedPlayer(t, svc, first, 3)
	observePausedPlayer(t, svc, first, 3)
	if got := svc.ExecutionContext().Spindle; got.Direction != "M3" || got.SpeedRPM != 12000 || got.PlayerLine != 3 {
		t.Fatalf("stale line supplied defaults: %+v", got)
	}
	svc.recordExecutionCommand("M4 S11000", gcodelog.SourceController, time.Now())
	observePausedPlayer(t, svc, first, 3)
	if got := svc.ExecutionContext().Spindle; got.Direction != "M4" || got.SpeedRPM != 11000 {
		t.Fatalf("scanner replaced the operator's command: %+v", got)
	}
	next := putCachedEntry(t, svc, "part.nc", []byte("M3 S7500\nG1 X1\nG1 X2\n"), store.Synced)
	observePausedPlayer(t, svc, next, 3)
	if got := svc.ExecutionContext().Spindle; got.Direction != "M3" || got.SpeedRPM != 7500 || got.PlayerMD5 != next.MD5 {
		t.Fatalf("previous revision supplied defaults: %+v", got)
	}
	// Metadata still matches, but the open file's suffix has changed.
	other := putCachedEntry(t, svc, "other.nc", []byte("M4 S6000\nG1 X1\n"), store.Synced)
	if err := os.WriteFile(other.CachePath, []byte("M4 S6000\nG1 X2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	observePausedPlayer(t, svc, other, 1)
	if got := svc.ExecutionContext().Spindle; got.Direction != "" || got.SpeedKnown {
		t.Fatalf("mismatched bytes supplied defaults: %+v", got)
	}
}

func TestPausedStartSpindleVerifiesPlayerOnCommandLease(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	src := []byte("M4 S9000\nG1 X1\n")
	entry := putCachedEntry(t, svc, "part.nc", src, store.Synced)
	observePausedPlayer(t, svc, entry, 1)
	m.SetStatus("<Pause|S:0,9000,100|P:1,35,10>")
	m.PutFile("/sd/gcodes/other.nc", src)
	m.PutFile(entry.Path, []byte("M3 S9000\nG1 X1\n"))
	for _, path := range []string{"", "/sd/gcodes/other.nc", entry.Path} {
		m.SetActivePlayback(path)
		for _, req := range []PausedJobCommandRequest{{Action: "start_spindle"}, {Action: "start_spindle", Direction: "M3"}} {
			if _, err := svc.RunPausedJobCommand(req); !errors.Is(err, ErrJobControlUnavailable) || len(m.Gcodes()) != 0 {
				t.Fatalf("stale player %q allowed restart: %v commands=%v", path, err, m.Gcodes())
			}
		}
	}
	m.PutFile(entry.Path, src)
	m.SetActivePlayback(entry.Path)
	got, err := svc.RunPausedJobCommand(PausedJobCommandRequest{Action: "start_spindle"})
	if err != nil || !got.Verified || got.Command != "M4 S9000" {
		t.Fatalf("matching player failed: %+v %v", got, err)
	}
}
