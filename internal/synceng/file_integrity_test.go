package synceng

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/uwin/cnc-proxy/internal/davfs"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/service"
	"github.com/uwin/cnc-proxy/internal/store"
)

func TestWebDAVIncompleteSourceCannotReplaceProgram(t *testing.T) {
	m, st, arb, tr := setup(t)
	tr.Observe(machine.Idle)
	eng := newEngine(st, arb)
	svc, err := service.New(st, arb)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	handler := davfs.New(svc).Handler("/dav")
	const src = "jobs/nested/source.nc"
	const dst = "other.nc"
	const original = "G0 X9\nG1 X8\n"
	for _, dir := range []string{"jobs", "jobs/nested"} {
		if _, err := svc.Mkdir(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{src, dst} {
		if _, err := svc.Upload(name, strings.NewReader(original)); err != nil {
			t.Fatal(err)
		}
	}
	eng.drain()
	putRange := func(body, contentRange string) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/dav/"+src, strings.NewReader(body))
		req.Header.Set("Content-Range", contentRange)
		handler.ServeHTTP(w, req)
		if w.Code < 200 || w.Code >= 300 {
			t.Fatalf("PUT %s: %d %s", contentRange, w.Code, w.Body)
		}
	}
	transfer := func(method, from, to, depth string) int {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/dav/"+from, nil)
		req.Header.Set("Destination", "/dav/"+to)
		req.Header.Set("Overwrite", "T")
		req.Header.Set("Depth", depth)
		handler.ServeHTTP(w, req)
		return w.Code
	}
	putRange("G0 X1\n", "bytes 0-5/12")
	entries, jobs := st.ListEntries(), st.ListJobs()
	for _, method := range []string{"COPY", "MOVE"} {
		for _, from := range []string{src, "jobs/"} {
			for _, to := range []string{"new.nc", dst} {
				if got := transfer(method, from, to, ""); got != http.StatusConflict {
					t.Fatalf("%s %s to %s: got %d", method, from, to, got)
				}
			}
		}
	}
	if err := svc.Rename(src, dst); !errors.Is(err, service.ErrInvalidArgument) {
		t.Fatalf("rename incomplete source: %v", err)
	}
	eng.drain()
	if !slices.Equal(entries, st.ListEntries()) || !slices.Equal(jobs, st.ListJobs()) {
		t.Fatal("rejected operation changed the catalog or queue")
	}
	for _, name := range []string{src, dst} {
		if got, _ := m.File("/sd/gcodes/" + name); string(got) != original {
			t.Fatalf("machine file %s changed: %q", name, got)
		}
	}
	// A shallow COPY includes only the directory itself.
	if got := transfer("COPY", "jobs/", "empty/", "0"); got != http.StatusCreated {
		t.Fatalf("shallow COPY returned %d", got)
	}
	putRange("G1 X2\n", "bytes 6-11/12")
	if got := transfer("COPY", src, dst, ""); got != http.StatusNoContent {
		t.Fatalf("complete COPY returned %d", got)
	}
	eng.drain()
	if got, _ := m.File("/sd/gcodes/" + dst); string(got) != "G0 X1\nG1 X2\n" {
		t.Fatalf("complete destination on machine: %q", got)
	}
}

func TestWebDAVFailedPutNeverPublishesPartialProgram(t *testing.T) {
	m, st, arb, tr := setup(t)
	tr.Observe(machine.Idle)
	eng := newEngine(st, arb)
	svc, err := service.New(st, arb)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	handler := davfs.New(svc).Handler("")
	const path = "/sd/gcodes/test.nc"
	const original = "G0 X9\nG1 X8\n"
	if _, err := svc.Upload(path, strings.NewReader(original)); err != nil {
		t.Fatal(err)
	}
	eng.drain()
	before, ok := st.GetEntry(path)
	if !ok || before.Sync != store.Synced {
		t.Fatalf("initial upload: %+v", before)
	}
	for _, mode := range []string{"body limit", "interrupted stream", "short body", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, "/test.nc", strings.NewReader("G0 X1\nG1 X2\n"))
			switch mode {
			case "body limit":
				req.Body = http.MaxBytesReader(w, req.Body, 6)
			case "interrupted stream":
				req.Body = io.NopCloser(io.MultiReader(strings.NewReader("G0 X1\n"), iotest.ErrReader(io.ErrUnexpectedEOF)))
				req.ContentLength = -1
			case "short body":
				req.ContentLength++
			case "canceled":
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			handler.ServeHTTP(w, req)
			if w.Code < 400 {
				t.Fatalf("failed PUT accepted: %d", w.Code)
			}
			eng.drain()
			if got, _ := m.File(path); string(got) != original {
				t.Fatalf("machine received partial program %q", got)
			}
			if after, _ := st.GetEntry(path); after != before || len(st.ListJobs()) != 1 {
				t.Fatalf("failed PUT changed catalog or queue: %+v, %+v", after, st.ListJobs())
			}
		})
	}
}

func TestWebDAVRangedOverwriteRequiresCompleteNewRevision(t *testing.T) {
	m, st, arb, tr := setup(t)
	tr.Observe(machine.Idle)
	eng := newEngine(st, arb)
	svc, err := service.New(st, arb)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	handler := davfs.New(svc).Handler("")
	const path = "/sd/gcodes/test.nc"
	put := func(body, contentRange string, success bool) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/test.nc", strings.NewReader(body))
		req.Header.Set("Content-Range", contentRange)
		handler.ServeHTTP(w, req)
		if (w.Code >= 200 && w.Code < 300) != success {
			t.Fatalf("PUT %q returned %d: %s", contentRange, w.Code, w.Body)
		}
		eng.drain()
	}
	const original = "G0 X9\nG1 X8\n"
	put(original, "", true)
	put("G1 X7\n", "bytes 6-11/12", false)
	put("G0 X1\n", "bytes 0-5/12", true)
	put("G1 X7\n", "bytes 6-11/13", false)
	if got, _ := m.File(path); string(got) != original {
		t.Fatalf("first part overwrote machine file: %q", got)
	}
	if len(st.ListJobs()) != 1 || len(svc.Upcoming().Items) != 0 {
		t.Fatalf("partial upload reached the queue: %+v", st.ListJobs())
	}
	reopened, err := store.Open(filepath.Join(filepath.Dir(st.CacheDir()), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if partial, _ := reopened.GetEntry(path); partial.Sync != store.LocalOnly || partial.Size != 6 || partial.RangeTotal != 12 {
		t.Fatalf("persisted partial upload: %+v", partial)
	}
	put("G1 X2\n", "bytes 6-11/12", true)
	if got, _ := m.File(path); string(got) != "G0 X1\nG1 X2\n" {
		t.Fatalf("assembled program on machine: %q", got)
	}
	items := svc.Upcoming().Items
	if entry, _ := st.GetEntry(path); entry.Sync != store.Synced || entry.RangeTotal != 0 || len(items) != 1 || !items[0].Ready {
		t.Fatalf("final upload: %+v", entry)
	}
}

func TestSyncedRenameKeepsOwnRevisionAfterSourceReused(t *testing.T) {
	m, st, arb, tr := setup(t)
	tr.Observe(machine.Idle)
	eng := newEngine(st, arb)
	svc, err := service.New(st, arb)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	const source = "/sd/gcodes/a.nc"
	const dest = "/sd/gcodes/b.nc"
	const original = "G0 X1\n"
	if _, err := svc.Upload(source, strings.NewReader(original)); err != nil {
		t.Fatal(err)
	}
	eng.drain()
	if err := svc.Rename(source, dest); err != nil {
		t.Fatal(err)
	}
	eng.drain()
	next, err := svc.Upload(source, strings.NewReader("G0 X9\n"))
	if err != nil {
		t.Fatal(err)
	}
	eng.drain()
	if got, _ := m.File(dest); string(got) != original {
		t.Fatalf("renamed machine file: %q", got)
	}
	rc, entry, err := svc.ReadCache(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	cached, err := io.ReadAll(rc)
	if err != nil || string(cached) != original || entry.MD5 != contentMD5(cached) || entry.CachePath == next.CachePath {
		t.Fatalf("renamed cache: %q entry=%+v err=%v", cached, entry, err)
	}
	if err := svc.Delete(dest); err != nil {
		t.Fatal(err)
	}
	eng.drain()
	if rc, _, err := svc.ReadCache(source); err != nil {
		t.Fatalf("deleting destination removed the new source cache: %v", err)
	} else {
		rc.Close()
	}
}

func TestStartupInvalidatesLegacyRenameAliasWithoutRemovingPendingData(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cache := writeCacheContent(t, []byte("G0 X9\n"))
	for _, entry := range []store.Entry{
		{Path: "/sd/gcodes/a.nc", Size: 6, CachePath: cache, Sync: store.PendingUpload},
		{Path: "/sd/gcodes/b.nc", Size: 6, CachePath: cache, Sync: store.Synced},
	} {
		if err := st.PutEntry(entry); err != nil {
			t.Fatal(err)
		}
	}
	eng := New(Config{Store: st})
	if err := eng.PrepareStartupCacheValidation(); err != nil {
		t.Fatal(err)
	}
	if old, _ := st.GetEntry("/sd/gcodes/b.nc"); old.Sync != store.RemoteOnly || old.CachePath != "" {
		t.Fatalf("stale alias survived: %+v", old)
	}
	if pending, _ := st.GetEntry("/sd/gcodes/a.nc"); pending.Sync != store.PendingUpload || pending.CachePath != cache {
		t.Fatalf("pending data lost: %+v", pending)
	}
}

func TestQueuedUploadRequiresIntactCachedBytes(t *testing.T) {
	for _, format := range []string{"nc", "lz"} {
		t.Run(format, func(t *testing.T) {
			m, st, arb, tr := setup(t)
			m.SetFtype(format)
			tr.Observe(machine.Idle)
			svc, err := service.New(st, arb)
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			entry, err := svc.Upload("changed.nc", strings.NewReader(strings.Repeat("G1 X1\n", 1000)))
			if err != nil {
				t.Fatal(err)
			}
			// A stale cache alias or damaged file can preserve the original length.
			if err := os.WriteFile(entry.CachePath, []byte(strings.Repeat("G1 X2\n", 1000)), 0600); err != nil {
				t.Fatal(err)
			}
			eng := newEngine(st, arb)
			eng.drain()
			if _, ok := m.File(entry.Path); ok || len(m.UploadPacketSizes()) != 0 {
				t.Fatal("corrupt cached revision reached the machine")
			}
			if job := st.ListJobs()[0]; job.State == store.Done || !strings.Contains(job.LastError, "cache content") {
				t.Fatalf("job %+v", job)
			}
		})
	}
}

func TestReconcileChecksKnownProgramsBeyondDiscoveryDepth(t *testing.T) {
	m, st, arb, tr := setup(t)
	svc, err := service.New(st, arb)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	tr.Observe(machine.Idle)
	if _, err := svc.Mkdir("fixture"); err != nil {
		t.Fatal(err)
	}
	entry, err := svc.Upload("fixture/part.nc", strings.NewReader("M30\n"))
	if err != nil {
		t.Fatal(err)
	}
	eng := newEngine(st, arb)
	eng.drain()
	m.PutFile("/sd/gcodes/fixture/untracked.nc", []byte("M30\n"))
	m.PutFile("/sd/gcodes/._part.nc", []byte("junk"))
	if err := eng.PrepareStartupCacheValidation(); err != nil {
		t.Fatal(err)
	}
	if err := eng.ValidateStartupCache(0); err != nil {
		t.Fatal(err)
	}
	if err := eng.Reconcile(0); err != nil {
		t.Fatal(err)
	}
	if got, ok := st.GetEntry(entry.Path); !ok || got.CacheState != store.CacheReady || got.MD5 != entry.MD5 {
		t.Fatalf("lost known nested program: %+v", got)
	}
	for _, ignore := range []string{"/sd/gcodes/fixture/untracked.nc", "/sd/gcodes/._part.nc"} {
		if _, ok := st.GetEntry(ignore); ok {
			t.Fatalf("unexpected discovery %s", ignore)
		}
	}
	if err := removeOnMachine(t, m.Addr(), entry.Path); err != nil {
		t.Fatal(err)
	}
	if err := eng.Reconcile(0); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.GetEntry(entry.Path); ok {
		t.Fatal("stale nested program survived observed removal")
	}
}
