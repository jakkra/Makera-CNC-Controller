package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/service"
	"github.com/uwin/cnc-proxy/internal/store"
)

func TestRepeatProgramChecksPreviewMachineAndLastRunBeforePlay(t *testing.T) {
	const code = "G90\nG1 X25 F10\n"
	const changed = "G90\nG1 X26 F10\n"
	digest := md5Hex([]byte(code))
	srv, svc, st, tr, m := lastRunPreviewServer(t, digest)
	m.SetStatus("<Idle|MPos:0,0,0|WPos:0,0,0>")
	m.PutFile(lastRunPath, []byte(code))
	entry, err := svc.Upload(lastRunPath, strings.NewReader(code))
	if err != nil {
		t.Fatal(err)
	}
	entry.Sync = store.Synced
	entry.Upcoming.ReadyAt = time.Now()
	if err := st.PutEntry(entry); err != nil {
		t.Fatal(err)
	}
	last := svc.ExecutionContext().LastRun
	review := func() {
		t.Helper()
		postLastRunPreview(t, srv, lastRunPath, service.LastRunSelection{LastRun: last, CurrentMD5: digest}, http.StatusOK)
	}
	review()
	repeat := service.UpcomingAction{Path: last.Path, MD5: digest, ID: entry.Upcoming.ID, LastRunAt: &last.ObservedAt}
	reject := func(request service.UpcomingAction, status int) {
		t.Helper()
		resp := postJSON(t, srv.URL+"/api/gcode/active/run", request)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != status || len(m.Gcodes()) != 0 {
			t.Fatalf("rejected repeat: got %d %q, commands %q", resp.StatusCode, body, m.Gcodes())
		}
		if current, ok := st.GetEntry(lastRunPath); !ok || current.Upcoming.ID == 0 || current.Upcoming.ID != repeat.ID {
			t.Fatalf("rejected repeat consumed upload: %+v", current)
		}
	}
	stale := repeat
	then := last.ObservedAt.Add(-time.Nanosecond)
	stale.LastRunAt = &then
	reject(stale, http.StatusConflict)
	if _, err := svc.SelectActiveGcode("setup.nc"); err != nil {
		t.Fatal(err)
	}
	reject(repeat, http.StatusConflict)
	review()
	m.SetStatus("<Run|MPos:0,0,0|WPos:0,0,0>")
	reject(repeat, http.StatusServiceUnavailable) // cached Idle on the proxy, busy on the wire
	m.SetStatus("<Idle|MPos:0,0,0|WPos:0,0,0>")
	tr.Observe(machine.Idle)
	if err := os.WriteFile(entry.CachePath, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	reject(repeat, http.StatusConflict)
	if err := os.WriteFile(entry.CachePath, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	tr.Observe(machine.Idle)
	resp := postJSON(t, srv.URL+"/api/gcode/active/run", repeat)
	defer resp.Body.Close()
	var result service.MachineActionResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted || !result.Verified || result.Path != lastRunPath ||
		strings.Join(m.Gcodes(), ",") != "play "+lastRunPath {
		t.Fatalf("repeat: got %d %+v, commands %q", resp.StatusCode, result, m.Gcodes())
	}
	if current, _ := st.GetEntry(lastRunPath); current.Upcoming.ID != 0 {
		t.Fatal("verified repeat left a second Start offer")
	}
	if next := svc.ExecutionContext().LastRun; next.MD5 != digest || next.Path != lastRunPath || !next.ObservedAt.After(last.ObservedAt) {
		t.Fatalf("new playback missing: %+v", next)
	}
}

func TestRepeatProgramRechecksIntentAfterMachineTransfer(t *testing.T) {
	for _, change := range []string{"history cleared", "request canceled"} {
		t.Run(change, func(t *testing.T) {
			code := []byte("G90\nG1 X30 F10\n")
			digest := md5Hex(code)
			srv, svc, _, _, m := lastRunPreviewServer(t, digest)
			m.PutFile(lastRunPath, code)
			if err := svc.PutRemoteOnly(lastRunPath, int64(len(code)), time.Now(), digest); err != nil {
				t.Fatal(err)
			}
			last := svc.ExecutionContext().LastRun
			postLastRunPreview(t, srv, lastRunPath, service.LastRunSelection{LastRun: last, CurrentMD5: digest}, http.StatusOK)
			m.SetDownloadPacketDelay(350 * time.Millisecond)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			body, err := json.Marshal(service.UpcomingAction{Path: last.Path, MD5: digest, LastRunAt: &last.ObservedAt})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/gcode/active/run", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			changed := make(chan error, 1)
			go func() {
				for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
					if !m.Snapshot().TransferActive {
						time.Sleep(5 * time.Millisecond)
						continue
					}
					if change == "history cleared" {
						changed <- svc.ClearRunHistory()
					} else {
						cancel()
						changed <- nil
					}
					return
				}
				changed <- os.ErrDeadlineExceeded
			}()
			srv.Config.Handler.ServeHTTP(rec, req)
			if err := <-changed; err != nil {
				t.Fatalf("waiting for machine file transfer: %v, HTTP %d %q", err, rec.Code, rec.Body.String())
			}
			if rec.Code < 400 || len(m.Gcodes()) != 0 || (svc.LastRun() == nil) != (change == "history cleared") {
				t.Fatalf("intent changed, HTTP %d, commands %q", rec.Code, m.Gcodes())
			}
		})
	}
}

func TestRepeatProgramDetectsSameSizeMachineReplacement(t *testing.T) {
	code, changed := []byte("G90\nG1 X25 F10\n"), []byte("G90\nG1 X26 F10\n")
	digest := md5Hex(code)
	srv, svc, _, _, m := lastRunPreviewServer(t, digest)
	m.PutFile(lastRunPath, code)
	if err := svc.PutRemoteOnly(lastRunPath, int64(len(code)), time.Now(), digest); err != nil {
		t.Fatal(err)
	}
	last := svc.ExecutionContext().LastRun
	review := service.LastRunSelection{LastRun: last, CurrentMD5: digest}
	postLastRunPreview(t, srv, lastRunPath, review, http.StatusOK)
	m.PutFile(lastRunPath, changed)
	resp := postJSON(t, srv.URL+"/api/gcode/active/run", service.UpcomingAction{Path: last.Path, MD5: digest, LastRunAt: &last.ObservedAt})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || len(m.Gcodes()) != 0 {
		t.Fatalf("same-size edit: HTTP %d, commands %q", resp.StatusCode, m.Gcodes())
	}
	if info := svc.LastRun(); info == nil || info.LastRun != last || info.CurrentMD5 != md5Hex(changed) || !info.Available {
		t.Fatalf("missing Preview current state: %+v", info)
	}
	postLastRunPreview(t, srv, lastRunPath, review, http.StatusConflict)
	review.CurrentMD5 = md5Hex(changed)
	active := postLastRunPreview(t, srv, lastRunPath, review, http.StatusOK)
	if active.Preview == nil || active.Entry.MD5 != review.CurrentMD5 || len(m.Gcodes()) != 0 {
		t.Fatalf("changed program not previewed correctly: %+v", active)
	}
}
