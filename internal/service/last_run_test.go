package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/gcodelog"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/protocol"
	"github.com/uwin/cnc-proxy/internal/store"
)

func TestLastRunRequiresMachinePlayerEvidence(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	entry := putCachedEntry(t, svc, "selected.nc", []byte("G1 X1\n"), store.Synced)
	if _, err := svc.SelectActiveGcode(entry.Path); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"M23 " + entry.Path, "play " + entry.Path} {
		svc.observeExecutionLine(gcodelog.Line{Dir: gcodelog.DirSend, Source: gcodelog.SourceController, Text: command, Time: time.Now()})
	}
	svc.observeExecutionStatus(machine.Status{State: machine.Run, Progress: []float64{1, 2, 3}, ObservedAt: time.Now()})
	svc.loadActiveGcodeFromMachine(true, 0) // empty B7 response
	if got := svc.Status().LastRun; got != nil {
		t.Fatalf("selection, outgoing command or motion became playback evidence: %+v", got)
	}

	// The catalog has different pending bytes at the real player's path.
	const path = "/sd/gcodes/external job.nc"
	playing := []byte("G1 Y2\n")
	m.PutFile(path, playing)
	m.SetActivePlayback(path)
	pending := putCachedEntry(t, svc, "external job.nc", []byte("G1 Y3\n"), store.PendingUpload)
	svc.loadActiveGcodeFromMachine(true, 0)
	got := svc.Status().LastRun
	if got == nil || got.Path != path || got.MD5 != md5hex(playing) || got.CurrentMD5 != pending.MD5 || got.Available || got.ObservedAt.IsZero() {
		t.Fatalf("external player and queued upload were confused: %+v", got)
	}
	if durable := svc.store.ExecutionContext().LastRun; durable != got.LastRun {
		t.Fatalf("last run not checkpointed with player: %+v", durable)
	}
	if err := svc.ClearRunHistory(); err != nil {
		t.Fatal(err)
	}
	svc.loadActiveGcodeFromMachine(true, 0) // stale query from before the clear
	if got := svc.LastRun(); got != nil {
		t.Fatalf("stale player probe revived history: %+v", got)
	}
}

func TestLastRunLegacyProgressDoesNotBorrowCatalogDigest(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	entry := putCachedEntry(t, svc, "legacy, part.nc", []byte("G1 X1\n"), store.Synced)
	ui := svc.UISettings()
	ui.Machine.Learned.Identity.Model = "CarveraAir"
	if _, err := svc.SetUISettings(ui); err != nil {
		t.Fatal(err)
	}
	m.SetGcodeReply("progress", "file: "+entry.Path+", 42 % complete, elapsed time: 00:01:02")
	observed := machine.Status{State: machine.Run, Progress: []float64{1, 42, 62}, ObservedAt: time.Now()}
	if err := svc.arb.WithMachine(false, func(c *client.Conn) error {
		got := svc.observeStartedPlayback(c, observed)
		if got != (protocol.PlayStatus{Path: entry.Path}) {
			t.Errorf("legacy player identity = %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := svc.Status().LastRun
	if got == nil || !got.Available || got.Path != entry.Path || got.MD5 != "" || got.CurrentMD5 != entry.MD5 {
		t.Fatalf("legacy last run = %+v", got)
	}
}

func TestLastRunStartProbeAndQueuedObserverRecordOnce(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	content := []byte("G1 X23\n")
	entry := putCachedEntry(t, svc, "short.nc", content, store.Synced)
	m.PutFile(entry.Path, content)
	m.SetActivePlayback(entry.Path)
	m.SetStatus("<Run|MPos:0,0,0|P:1,40,1>")
	before := time.Now()
	if err := svc.arb.WithMachine(false, func(c *client.Conn) error {
		observed, err := svc.queryRecoveryStatus(c)
		if err != nil {
			return err
		}
		if player := svc.observeStartedPlayback(c, observed); player.Path != entry.Path || player.MD5 != entry.MD5 {
			t.Errorf("player at start = %+v", player)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run := svc.ExecutionContext().LastRun
	if run.Path != entry.Path || run.MD5 != entry.MD5 || run.ObservedAt.Before(before) {
		t.Fatalf("missing immediate start checkpoint: %+v", run)
	}
	// The observer may process a preflight Idle after the in-lease reply.
	svc.maybeLoadActiveGcodeFromMachine(machine.Status{Raw: "<Idle>", State: machine.Idle, ObservedAt: before})
	svc.loadActiveGcodeFromMachine(true, 0)
	svc.loadActiveGcodeFromMachine(true, 1)
	if got := svc.ExecutionContext().LastRun; got != run {
		t.Fatalf("queued observer restamped the same play: %+v -> %+v", run, got)
	}
	svc.maybeLoadActiveGcodeFromMachine(machine.Status{Raw: "<Idle>", State: machine.Idle, ObservedAt: time.Now()})
	svc.loadActiveGcodeFromMachine(true, 2)
	if got := svc.ExecutionContext().LastRun; got.Path != run.Path || !got.ObservedAt.After(run.ObservedAt) {
		t.Fatalf("a later play of the same file was missed: %+v -> %+v", run, got)
	}
}

func TestLastRunAvailabilityFollowsCatalogWithoutChangingHistory(t *testing.T) {
	svc, st, path := newServiceWithStatePath(t)
	const remote = "/sd/gcodes/last.nc"
	digest := md5hex([]byte("G1 X1\n"))
	if err := svc.setMachineReportedActiveGcode(remote, digest); err != nil {
		t.Fatal(err)
	}
	run := svc.ExecutionContext().LastRun
	reopened, err := store.Open(path)
	if err != nil || reopened.ExecutionContext().LastRun != run {
		t.Fatalf("last run did not survive reopen: %v", err)
	}
	if got := svc.Status().LastRun; got == nil || got.LastRun != run || got.CurrentMD5 != digest || !got.Available {
		t.Fatalf("newly discovered program: %+v", got)
	}
	replacement := md5hex([]byte("G1 X2\n"))
	for _, tc := range []struct {
		entry store.Entry
		want  bool
	}{
		{store.Entry{Sync: store.Synced, MD5: replacement, CachePath: "/cache/last", CacheState: store.CacheValidating}, false},
		{store.Entry{Sync: store.Synced, MD5: replacement, CachePath: "/cache/last", CacheState: store.CacheReady}, true},
		{store.Entry{Sync: store.RemoteOnly}, true},
		{store.Entry{Sync: store.LocalOnly, RangeTotal: 42}, false},
		{store.Entry{Sync: store.PendingUpload, MD5: replacement}, false},
		{store.Entry{Sync: store.PendingDelete, MD5: digest}, false},
		{store.Entry{Sync: store.Synced, IsDir: true}, false},
	} {
		tc.entry.Path = remote
		if err := st.PutEntry(tc.entry); err != nil {
			t.Fatal(err)
		}
		if got := svc.Status().LastRun; got == nil || got.LastRun != run || got.CurrentMD5 != tc.entry.MD5 || got.Available != tc.want {
			t.Fatalf("entry %+v: last run %+v", tc.entry, got)
		}
	}
	if err := st.DeleteEntry(remote); err != nil {
		t.Fatal(err)
	}
	if got := svc.Status().LastRun; got == nil || got.LastRun != run || got.Available || got.CurrentMD5 != "" {
		t.Fatalf("deleted program: %+v", got)
	}
}

func TestLastRunBackupClearAndCheckpoint(t *testing.T) {
	svc, st, statePath := newServiceWithStatePath(t)
	if err := svc.setMachineReportedActiveGcode("/sd/gcodes/part.nc", md5hex([]byte("G1 Y2\n"))); err != nil {
		t.Fatal(err)
	}
	run := svc.ExecutionContext().LastRun
	raw, err := json.Marshal(svc.ExportBackup())
	if err != nil {
		t.Fatal(err)
	}
	var backup Backup
	if err := json.Unmarshal(raw, &backup); err != nil {
		t.Fatal(err)
	}
	if err := svc.ClearRunHistory(); err != nil {
		t.Fatal(err)
	}
	svc.recordExecutionCommand("M3 S7000", gcodelog.SourceController, time.Now())
	reopened, err := store.Open(statePath)
	if err != nil || svc.Status().LastRun != nil || reopened.ExecutionContext().LastRun != (store.LastRun{}) {
		t.Fatalf("clear was not durable: %v, %+v", err, svc.LastRun())
	}
	if err := svc.ImportBackup(backup); err != nil {
		t.Fatal(err)
	}
	svc.recordExecutionCommand("M5", gcodelog.SourceController, time.Now())
	if got := svc.Status().LastRun; got == nil || got.LastRun != run || st.ExecutionContext().LastRun != run {
		t.Fatalf("import overwritten by next checkpoint: %+v", got)
	}
	for _, invalid := range []store.LastRun{
		{Path: "/sd/config.txt", ObservedAt: time.Now()},
		{Path: run.Path, MD5: strings.Repeat("x", 32), ObservedAt: time.Now()},
		{Path: run.Path},
	} {
		backup.State.Execution.LastRun = invalid
		if err := svc.ImportBackup(backup); !errors.Is(err, ErrInvalidArgument) || svc.ExecutionContext().LastRun != run {
			t.Fatalf("invalid backup %+v: %v", invalid, err)
		}
	}
	forceStoreFlushFailure(t, statePath)
	if err := svc.ClearRunHistory(); err == nil || svc.ExecutionContext().LastRun != run || st.ExecutionContext().LastRun != run {
		t.Fatalf("failed clear was reported or published as successful: %v", err)
	}
}
