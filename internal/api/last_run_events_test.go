package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/service"
	"github.com/uwin/cnc-proxy/internal/session"
	"github.com/uwin/cnc-proxy/internal/store"
)

func TestLastRunEventsAcrossTabsWhileOffline(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(st, session.New(session.Config{Dial: func() (*client.Conn, error) {
		t.Error("history or status refresh contacted the CNC")
		return nil, io.EOF
	}}))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	srv := httptest.NewServer(New(svc).Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	read := func(scanner *bufio.Scanner, event string) *service.LastRunInfo {
		t.Helper()
		var kind string
		for scanner.Scan() {
			if name, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
				kind = name
			}
			data, ok := strings.CutPrefix(scanner.Text(), "data: ")
			if !ok || kind != event {
				continue
			}
			var status map[string]json.RawMessage
			if err := json.Unmarshal([]byte(data), &status); err != nil {
				t.Fatal(err)
			}
			if kind == "snapshot" {
				var machine map[string]json.RawMessage
				if err := json.Unmarshal(status["machine"], &machine); err != nil {
					t.Fatal(err)
				}
				status = machine
			}
			var run *service.LastRunInfo
			if err := json.Unmarshal(status["last_run"], &run); err != nil {
				t.Fatalf("missing or malformed last_run in %s: %v", kind, err)
			}
			return run
		}
		t.Fatalf("missing %s event: %v", event, scanner.Err())
		return nil
	}
	var tabs []*bufio.Scanner
	for _, scope := range []string{"files", "control"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events?scope="+scope, nil)
		resp := do(t, req)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		if got := read(scanner, "snapshot"); got != nil {
			t.Fatalf("initial %s snapshot has unexpected last run %+v", scope, got)
		}
		tabs = append(tabs, scanner)
	}
	run := store.LastRun{Path: "/sd/gcodes/current.nc", MD5: md5Hex([]byte("G1 X1")), ObservedAt: time.Now().UTC()}
	backup := svc.ExportBackup()
	backup.State.Execution.LastRun = run
	entry := store.Entry{Path: run.Path, MD5: run.MD5, Sync: store.RemoteOnly}
	backup.State.Entries[entry.Path] = entry
	if err := svc.ImportBackup(backup); err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs {
		if got := read(tab, "machine"); got == nil || got.LastRun != run || got.CurrentMD5 != run.MD5 || !got.Available {
			t.Fatalf("restored last run %+v", got)
		}
	}
	// The first entry update doesn't change the shortcut. It must not
	// generate a duplicate status before the actual revision change.
	if err := st.PutEntry(entry); err != nil {
		t.Fatal(err)
	}
	entry.Sync = store.PendingUpload
	entry.MD5 = md5Hex([]byte("G1 X2"))
	if err := st.PutEntry(entry); err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs {
		if got := read(tab, "machine"); got == nil || got.LastRun != run || got.CurrentMD5 != entry.MD5 || got.Available {
			t.Fatalf("overlay for pending replacement %+v", got)
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, srv.URL+"/api/runs", nil)
	resp := do(t, req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear runs returned HTTP %d", resp.StatusCode)
	}
	for _, tab := range tabs {
		if got := read(tab, "machine"); got != nil {
			t.Fatalf("clear did not remove the last run: %+v", got)
		}
	}
}
