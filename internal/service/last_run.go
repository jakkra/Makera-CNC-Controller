package service

import (
	"crypto/md5"
	"encoding/hex"
	"time"

	"github.com/uwin/cnc-proxy/internal/store"
)

// LastRunInfo keeps playback evidence separate from the catalog revision
// that an operator could select today. Available means selectable for review,
// not that the same bytes are still on the machine or that motion is allowed.
type LastRunInfo struct {
	store.LastRun
	CurrentMD5 string `json:"current_md5"`
	Available  bool   `json:"available"`
}

func (s *Service) LastRun() *LastRunInfo {
	run := s.ExecutionContext().LastRun
	if run.Path == "" {
		return nil
	}
	info := &LastRunInfo{LastRun: run}
	if entry, ok := s.store.GetEntry(run.Path); ok && !entry.IsDir {
		info.CurrentMD5 = entry.MD5
		info.Available = lastRunSelectable(entry)
	}
	return info
}

func lastRunSelectable(entry store.Entry) bool {
	return !entry.IsDir && !entry.IncompleteUpload() && (entry.Sync == store.RemoteOnly ||
		(entry.Sync == store.Synced && entry.CacheState == store.CacheReady && entry.CachePath != ""))
}

// commitLastRun makes player identity and any associated catalog changes
// durable together. Match the regular checkpoint lock order. Readers woken
// by the store event see the new marker, or the old one if the flush failed.
func (s *Service) commitLastRun(run store.LastRun, update func(*store.Batch)) error {
	s.executionPersistMu.Lock()
	defer s.executionPersistMu.Unlock()
	s.executionMu.Lock()
	defer s.executionMu.Unlock()
	next := s.execution
	next.LastRun = run
	if err := s.store.Batch(func(b *store.Batch) error {
		if update != nil {
			update(b)
		}
		b.SetExecutionContext(next)
		return nil
	}); err != nil {
		return err
	}
	s.execution = next
	return nil
}

// Invalidate only the exact settled revision we just checked. This enables
// Preview current even when a size-only sweep misses an out-of-band edit.
func (s *Service) noteChangedMachineFile(entry store.Entry, digest string) error {
	if decoded, err := hex.DecodeString(digest); err != nil || len(decoded) != md5.Size {
		return nil
	}
	return s.store.Batch(func(b *store.Batch) error {
		current, ok := b.GetEntry(entry.Path)
		if !ok || current != entry || current.Sync != store.Synced {
			return nil
		}
		current.MD5 = digest
		current.Sync = store.RemoteOnly
		current.CachePath = ""
		current.CacheState = store.CacheNone
		current.CacheCheckedAt = time.Time{}
		current.Upcoming = store.UpcomingProgram{}
		b.PutEntry(current)
		return nil
	})
}
