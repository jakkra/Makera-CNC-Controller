package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/carveratest"
	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/service"
	"github.com/uwin/cnc-proxy/internal/session"
	"github.com/uwin/cnc-proxy/internal/store"
)

const lastRunPath = "/sd/gcodes/test part.nc"

func lastRunPreviewServer(t *testing.T, runMD5 string) (*httptest.Server, *service.Service, *store.Store, *machine.Tracker, *carveratest.FakeMachine) {
	t.Helper()
	m, err := carveratest.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	run := store.LastRun{Path: lastRunPath, MD5: runMD5, ObservedAt: time.Now().Add(-time.Hour)}
	if err := st.SetExecutionContext(store.ExecutionContext{LastRun: run}); err != nil {
		t.Fatal(err)
	}
	tr := machine.NewTracker()
	tr.Observe(machine.Idle)
	svc, err := service.New(st, session.New(session.Config{Tracker: tr, Dial: func() (*client.Conn, error) {
		return client.Dial(m.Addr(), 2*time.Second)
	}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	if _, err := svc.Upload("setup.nc", strings.NewReader("G1 X1\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SelectActiveGcode("setup.nc"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(svc).Handler())
	t.Cleanup(srv.Close)
	return srv, svc, st, tr, m
}

func postLastRunPreview(t *testing.T, srv *httptest.Server, path string, request service.LastRunSelection, wantStatus int) service.ActiveGcode {
	t.Helper()
	resp := postJSON(t, srv.URL+"/api/gcode/active", map[string]any{"path": path, "last_run": request})
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("selection %+v: HTTP %d, want %d: %s", request, resp.StatusCode, wantStatus, body)
	}
	var active service.ActiveGcode
	if wantStatus == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&active); err != nil {
			t.Fatal(err)
		}
	}
	return active
}

func TestLastRunPreviewPinsObservedRunAndCurrentRevision(t *testing.T) {
	const code = "G0 X0\nG1 X2\n"
	digest := md5Hex([]byte(code))
	srv, svc, st, tr, m := lastRunPreviewServer(t, digest)
	entry, err := svc.Upload(lastRunPath, strings.NewReader(code))
	if err != nil {
		t.Fatal(err)
	}
	selection := service.LastRunSelection{LastRun: svc.ExecutionContext().LastRun, CurrentMD5: digest}
	reject := func(path string, request service.LastRunSelection) {
		t.Helper()
		postLastRunPreview(t, srv, path, request, http.StatusConflict)
		if got := svc.ActiveGcode(); got.Path != "/sd/gcodes/setup.nc" || got.Preview == nil {
			t.Fatalf("failed selection replaced previous preview: %+v", got)
		}
	}
	reject(lastRunPath, selection) // pending upload
	if err := st.SetEntrySync(lastRunPath, store.Synced, ""); err != nil {
		t.Fatal(err)
	}
	reject("/sd/gcodes/setup.nc", selection)
	for _, change := range []func(*service.LastRunSelection){
		func(r *service.LastRunSelection) { r.Path = "/sd/gcodes/other.nc" },
		func(r *service.LastRunSelection) { r.ObservedAt = r.ObservedAt.Add(-time.Nanosecond) },
		func(r *service.LastRunSelection) { r.MD5 = "" },
		func(r *service.LastRunSelection) { r.CurrentMD5 = "" },
		func(r *service.LastRunSelection) { r.CurrentMD5 = md5Hex([]byte("changed")) },
	} {
		stale := selection
		change(&stale)
		reject(lastRunPath, stale)
	}
	for _, state := range []machine.State{machine.Run, machine.Hold, machine.Pause, machine.Wait, machine.Tool} {
		tr.Observe(state)
		reject(lastRunPath, selection)
	}
	tr.Observe(machine.Idle)
	if err := os.WriteFile(entry.CachePath, []byte("G0 X0\nG1 X9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reject(lastRunPath, selection) // same length, corrupt bytes
	if err := st.DeleteEntry(lastRunPath); err != nil {
		t.Fatal(err)
	}
	reject(lastRunPath, selection)
	if len(m.Gcodes()) != 0 || len(m.Controls()) != 0 {
		t.Fatal("preview rejection issued a machine command")
	}
}

func TestLastRunPreviewDoesNotStartOrConsumeUpcoming(t *testing.T) {
	const code = "G0 X0\nG1 X3\n"
	for _, observed := range []string{md5Hex([]byte(code)), md5Hex([]byte("old")), ""} {
		t.Run("observed-"+observed, func(t *testing.T) {
			srv, svc, st, _, m := lastRunPreviewServer(t, observed)
			entry, err := svc.Upload(lastRunPath, strings.NewReader(code))
			if err != nil {
				t.Fatal(err)
			}
			entry.Sync = store.Synced
			entry.Upcoming.ReadyAt = time.Now()
			if err := st.PutEntry(entry); err != nil {
				t.Fatal(err)
			}
			req := service.LastRunSelection{LastRun: svc.ExecutionContext().LastRun, CurrentMD5: entry.MD5}
			active := postLastRunPreview(t, srv, lastRunPath, req, http.StatusOK)
			if !active.Runnable || active.Path != lastRunPath || active.Entry == nil || active.Entry.MD5 != entry.MD5 ||
				active.Preview == nil || active.Preview.MoveCount != 1 || active.Entry.Upcoming.ID == 0 || active.Entry.Upcoming.ID != entry.Upcoming.ID {
				t.Fatalf("selected preview = %+v", active)
			}
			current, _ := st.GetEntry(lastRunPath)
			if st.ActiveGcodePath() != lastRunPath || current.Upcoming != entry.Upcoming || svc.ExecutionContext().LastRun.MD5 != observed ||
				len(m.Gcodes()) != 0 || len(m.Controls()) != 0 {
				t.Fatal("preview changed the run record or started the program")
			}
		})
	}
}

func TestLastRunPreviewLearnsUnknownRemoteDigest(t *testing.T) {
	for _, observed := range []string{"", md5Hex([]byte("old revision"))} {
		t.Run("observed-"+observed, func(t *testing.T) {
			srv, svc, _, _, m := lastRunPreviewServer(t, observed)
			code := []byte("G0 X0\nG1 X4\n")
			m.PutFile(lastRunPath, code)
			if err := svc.PutRemoteOnly(lastRunPath, int64(len(code)), time.Now(), ""); err != nil {
				t.Fatal(err)
			}
			req := service.LastRunSelection{LastRun: svc.ExecutionContext().LastRun}
			if observed != "" {
				postLastRunPreview(t, srv, lastRunPath, req, http.StatusConflict)
				if svc.ActiveGcodePath() != "/sd/gcodes/setup.nc" {
					t.Fatal("changed remote file was substituted for the observed revision")
				}
				req.CurrentMD5 = md5Hex(code) // explicit Preview current
			}
			active := postLastRunPreview(t, srv, lastRunPath, req, http.StatusOK)
			if active.Entry == nil || active.Entry.MD5 != md5Hex(code) || active.Preview == nil || len(m.Gcodes()) != 0 {
				t.Fatalf("remote preview = %+v, commands %v", active, m.Gcodes())
			}
		})
	}
}

func TestLastRunPreviewRechecksAfterDownload(t *testing.T) {
	for _, change := range []string{"history cleared", "job started", "new upload"} {
		t.Run(change, func(t *testing.T) {
			code := []byte("G0 X0\nG1 X4\n")
			srv, svc, _, tr, m := lastRunPreviewServer(t, md5Hex(code))
			m.PutFile(lastRunPath, code)
			m.SetDownloadPacketDelay(350 * time.Millisecond)
			if err := svc.PutRemoteOnly(lastRunPath, int64(len(code)), time.Now(), ""); err != nil {
				t.Fatal(err)
			}
			req := service.LastRunSelection{LastRun: svc.ExecutionContext().LastRun}
			changed := make(chan error, 1)
			go func() {
				for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
					if !m.Snapshot().TransferActive {
						time.Sleep(5 * time.Millisecond)
						continue
					}
					var err error
					switch change {
					case "history cleared":
						err = svc.ClearRunHistory()
					case "job started":
						tr.Observe(machine.Pause)
					case "new upload":
						_, err = svc.Upload(lastRunPath, strings.NewReader("G1 X99\n"))
					}
					changed <- err
					return
				}
				changed <- os.ErrDeadlineExceeded
			}()
			postLastRunPreview(t, srv, lastRunPath, req, http.StatusConflict)
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			if svc.ActiveGcodePath() != "/sd/gcodes/setup.nc" || len(m.Gcodes()) != 0 {
				t.Fatal("late preview displaced the previous selection or issued a command")
			}
		})
	}
}
