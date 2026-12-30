package service

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/protocol"
	"github.com/uwin/cnc-proxy/internal/quicklz"
	"github.com/uwin/cnc-proxy/internal/session"
	"github.com/uwin/cnc-proxy/internal/store"
)

// Supply independent FILE_MD5 and FILE_DATA frames. The regular fake computes
// its digest from the plaintext and therefore cannot model a stale sidecar.
type downloadFrames struct{ io.Reader }

func (downloadFrames) Write(p []byte) (int, error)     { return len(p), nil }
func (downloadFrames) SetReadDeadline(time.Time) error { return nil }
func (downloadFrames) Close() error                    { return nil }

func TestFetchToCacheChecksUncompressedDigest(t *testing.T) {
	plain := []byte("G1 X1 F100\n")
	var compressed bytes.Buffer
	if _, err := quicklz.CompressStream(&compressed, bytes.NewReader(plain)); err != nil {
		t.Fatal(err)
	}
	stale := md5hex([]byte("G1 X2 F100\n"))
	for _, tc := range []struct {
		name      string
		wire      []byte
		digest    string
		playback  string
		wantError bool
	}{
		{"stale plain", plain, stale, "", true},
		{"stale compressed", compressed.Bytes(), stale, "", true},
		{"broken compressed", compressed.Bytes()[:5], md5hex(plain), "", true},
		{"changed after playback query", plain, md5hex(plain), stale, true},
		{"uppercase digest", plain, strings.ToUpper(md5hex(plain)) + "\r\n", "", false},
		{"compressed with playback digest only", compressed.Bytes(), "", md5hex(plain), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var frames bytes.Buffer
			frames.Write(protocol.Encode(protocol.CmdFileMD5, []byte(tc.digest)))
			frames.Write(protocol.Encode(protocol.CmdFileView, []byte{0, 0, 0, 1, 4, 0}))
			frames.Write(protocol.Encode(protocol.CmdFileData, append([]byte{0, 0, 0, 1}, tc.wire...)))
			svc, st := newService(t)
			svc.arb = session.New(session.Config{Dial: func() (*client.Conn, error) {
				return client.NewTransport(downloadFrames{&frames}), nil
			}})
			svc.arb.Tracker().Observe(machine.Idle)
			const path = "/sd/gcodes/test.nc"
			if err := svc.PutRemoteOnly(path, int64(len(plain)), time.Now(), tc.playback); err != nil {
				t.Fatal(err)
			}
			before, _ := st.GetEntry(path)
			err := svc.fetchToCache(path, true, tc.playback)
			after, _ := st.GetEntry(path)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "md5 mismatch") || after != before {
					t.Fatalf("mismatched download: err=%v before=%+v after=%+v", err, before, after)
				}
				if files, err := os.ReadDir(st.CacheDir()); err != nil || len(files) != 0 {
					t.Fatalf("unexpected staged files: %v, %v", files, err)
				}
				return
			}
			if err != nil || after.Sync != store.Synced || after.MD5 != md5hex(plain) {
				t.Fatalf("valid download: err=%v entry=%+v", err, after)
			}
			if got, err := os.ReadFile(after.CachePath); err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("cached bytes = %q, err=%v", got, err)
			}
		})
	}
}

func TestPlaybackDigestReplacesSameSizeCachedProgram(t *testing.T) {
	svc, m, _ := serviceWithMachine(t)
	old := putCachedEntry(t, svc, "part.nc", []byte("G0 X0\nG1 X1\n"), store.Synced)
	if _, err := svc.SelectActiveGcode(old.Path); err != nil {
		t.Fatal(err)
	}
	replacement := []byte("G0 X0\nG1 X9\n")
	m.PutFile(old.Path, replacement)
	m.SetActivePlayback(old.Path)
	m.SetStatus("<Run|MPos:0,0,0|WPos:0,0,0|P:1,20,5>")
	svc.loadActiveGcodeFromMachine(true, 0)
	got, _ := svc.store.GetEntry(old.Path)
	if got.Sync != store.Synced || got.CacheState != store.CacheReady || got.MD5 != md5hex(replacement) || got.CachePath == old.CachePath {
		t.Fatalf("player identity did not replace stale cache: %+v", got)
	}
	// Direct window requests can arrive before the first summary refresh.
	segments, err := svc.ActiveGcodeSegments(0, 5)
	if err != nil || len(segments.Segments) != 1 || segments.Segments[0].To[0] != 9 {
		t.Fatalf("player segments=%+v err=%v", segments, err)
	}
	source, err := svc.ActiveGcodeSource(1, 5)
	if err != nil || len(source.Lines) != 2 || source.Lines[1] != "G1 X9" {
		t.Fatalf("player source=%+v err=%v", source, err)
	}
}

func TestPlaybackDigestInvalidatesWindowsAndPreservesPendingUpload(t *testing.T) {
	svc, st := newService(t)
	old := putCachedEntry(t, svc, "part.nc", []byte("G0 X0\nG1 X1\n"), store.Synced)
	if _, err := svc.SelectActiveGcode(old.Path); err != nil {
		t.Fatal(err)
	}
	digest := md5hex([]byte("G0 X0\nG1 X9\n"))
	if err := svc.setMachineReportedActiveGcode(old.Path, digest); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetEntry(old.Path); got.Sync != store.RemoteOnly || got.CachePath != "" || got.MD5 != digest {
		t.Fatalf("stale revision remains available: %+v", got)
	}
	if _, err := svc.ActiveGcodeSegments(0, 5); !errors.Is(err, ErrNoActiveGcode) {
		t.Fatalf("stale segments still available: %v", err)
	}
	if _, err := svc.ActiveGcodeSource(1, 5); !errors.Is(err, ErrNoActiveGcode) {
		t.Fatalf("stale source still available: %v", err)
	}
	pending, err := svc.Upload(old.Path, strings.NewReader("G0 X8\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.setMachineReportedActiveGcode(old.Path, digest); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetEntry(old.Path)
	if got.Sync != store.PendingUpload || got.CachePath != pending.CachePath || got.MD5 != pending.MD5 ||
		got.Upcoming != pending.Upcoming || len(st.QueuedJobs()) != 1 {
		t.Fatalf("pending upload lost: %+v", got)
	}
}

func TestActivePlayerNeverShowsPendingReplacementAsRunningSource(t *testing.T) {
	svc, st := newService(t)
	entry, err := svc.Upload("part.nc", strings.NewReader("G1 X2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SelectActiveGcode(entry.Path); err != nil {
		t.Fatal(err)
	}
	for _, digest := range []string{md5hex([]byte("G1 X1\n")), ""} {
		svc.activeProbeMu.Lock()
		svc.activePlayback = protocol.PlayStatus{Path: entry.Path, MD5: digest}
		svc.activeProbeMu.Unlock()
		if err := svc.setMachineReportedActiveGcode(entry.Path, digest); err != nil {
			t.Fatal(err)
		}
		if got := svc.ActiveGcode(); got.Path != entry.Path || got.Preview != nil || got.Runnable {
			t.Fatalf("showing local replacement as running: %+v", got)
		}
		if _, err := svc.SelectActiveGcode(entry.Path); !errors.Is(err, ErrActiveGcodeUnavailable) {
			t.Fatalf("selection should report unavailable preview: %v", err)
		}
		if _, err := svc.ActiveGcodeSegments(0, 5); !errors.Is(err, ErrNoActiveGcode) {
			t.Fatalf("segments: %v", err)
		}
		if _, err := svc.ActiveGcodeSource(1, 5); !errors.Is(err, ErrNoActiveGcode) {
			t.Fatalf("source: %v", err)
		}
		if got, _ := st.GetEntry(entry.Path); got.Upcoming != entry.Upcoming || got.Sync != store.PendingUpload {
			t.Fatalf("pending revision lost: %+v", got)
		}
	}
	svc.activeProbeMu.Lock()
	svc.activePlayback = protocol.PlayStatus{}
	svc.activeProbeMu.Unlock()
	if got := svc.ActiveGcode(); got.Preview == nil || got.Entry.MD5 != entry.MD5 {
		t.Fatal("pending preview missing after playback")
	}
}
