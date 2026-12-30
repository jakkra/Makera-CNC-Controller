package service

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/gcodelog"
	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/protocol"
	"github.com/uwin/cnc-proxy/internal/session"
	"github.com/uwin/cnc-proxy/internal/store"
)

func upcomingProgram(j store.Job, order int) store.UpcomingProgram {
	if j.Size <= 0 {
		return store.UpcomingProgram{}
	}
	switch strings.ToLower(path.Ext(j.Path)) {
	case ".nc", ".cnc", ".gcode", ".ngc", ".tap":
		return store.UpcomingProgram{ID: j.ID, Path: j.Path, MD5: j.MD5, Order: order}
	}
	return store.UpcomingProgram{}
}

// upcomingLimit is how many recent uploads Up next lists.
const upcomingLimit = 3

type UpcomingItem struct {
	store.UpcomingProgram
	Sync  store.SyncState `json:"sync"`
	Ready bool            `json:"ready"`
}
type UpcomingState struct {
	Items    []UpcomingItem  `json:"items"`
	OfferID  int64           `json:"offer_id,omitempty"`
	OfferMs  int64           `json:"offer_ms,omitempty"`
	Transfer *store.Transfer `json:"transfer,omitempty"`
}

func (s *Service) Upcoming() UpcomingState {
	result := UpcomingState{Items: []UpcomingItem{}}
	for _, entry := range s.store.ListEntries() {
		u := entry.Upcoming
		if u.ID == 0 || u.Path != entry.Path || u.MD5 != entry.MD5 {
			continue
		}
		switch entry.Sync {
		case store.PendingUpload, store.Uploading, store.Synced, store.Error:
			result.Items = append(result.Items, UpcomingItem{UpcomingProgram: u, Sync: entry.Sync, Ready: entry.Sync == store.Synced && entry.CacheState == store.CacheReady && !u.ReadyAt.IsZero()})
		}
	}
	// Programs started outside Sensei never consume their Up next slot, so
	// only the newest few uploads are listed or offered.
	if len(result.Items) > upcomingLimit {
		sort.Slice(result.Items, func(i, j int) bool { return result.Items[i].ID > result.Items[j].ID })
		result.Items = result.Items[:upcomingLimit]
	}
	sort.Slice(result.Items, func(i, j int) bool {
		a, b := result.Items[i], result.Items[j]
		if a.Order != b.Order {
			if a.Order == 0 {
				return false
			}
			if b.Order == 0 {
				return true
			}
			return a.Order < b.Order
		}
		return a.ID < b.ID
	})
	s.RefreshUpcomingOffer(&result)
	return result
}

// RefreshUpcomingOffer updates the short-lived action for a status change.
// The ordered list only needs rebuilding when the catalog changes.
func (s *Service) RefreshUpcomingOffer(result *UpcomingState) {
	result.OfferID, result.OfferMs = 0, 0
	for _, item := range result.Items {
		if !item.Ready {
			continue
		}
		if remaining := s.offerRemaining(item.UpcomingProgram); remaining > 0 {
			result.OfferID = item.ID
			result.OfferMs = remaining.Milliseconds()
			break
		}
	}
	result.Transfer = s.store.Transfer()
}

func (s *Service) offerRemaining(u store.UpcomingProgram) time.Duration {
	if u.ReadyAt.IsZero() || s.arb == nil {
		return 0
	}
	tracker := s.arb.Tracker()
	state, age := tracker.Snapshot()
	if state != machine.Idle || age > s.arb.StateMaxAge() || tracker.LastNonIdle().After(u.ReadyAt) {
		return 0
	}
	return time.Until(u.ReadyAt.Add(30 * time.Second))
}

type UpcomingAction struct {
	ID        int64      `json:"id"`
	Path      string     `json:"path"`
	MD5       string     `json:"md5"`
	FromOffer bool       `json:"from_offer"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
}

func (s *Service) consumeUpcoming(action UpcomingAction, start bool) error {
	return s.store.Batch(func(b *store.Batch) error {
		entry, ok := b.GetEntry(action.Path)
		if !ok || entry.Upcoming.ID == 0 || entry.Upcoming.ID != action.ID || entry.Upcoming.Path != action.Path || entry.MD5 != action.MD5 || entry.Upcoming.MD5 != action.MD5 {
			return fmt.Errorf("%w: this upload is no longer in Up next", ErrActiveGcodeUnavailable)
		}
		if start && (entry.Sync != store.Synced || entry.Upcoming.ReadyAt.IsZero() || entry.CacheState != store.CacheReady) {
			return fmt.Errorf("%w: uploaded file is not ready", ErrActiveGcodeUnavailable)
		}
		if start && action.FromOffer && s.offerRemaining(entry.Upcoming) <= 0 {
			return fmt.Errorf("%w: start prompt expired", ErrActiveGcodeUnavailable)
		}
		entry.Upcoming = store.UpcomingProgram{}
		b.PutEntry(entry)
		if start {
			b.SetActiveGcodePath(entry.Path)
		}
		return nil
	})
}

func (s *Service) RemoveUpcoming(action UpcomingAction) error {
	return s.consumeUpcoming(action, false)
}

func (s *Service) StartUpcoming(action UpcomingAction) (MachineActionResult, error) {
	if action.LastRunAt != nil {
		return MachineActionResult{}, fmt.Errorf("%w: review the last run before starting", ErrInvalidArgument)
	}
	return s.startProgram(context.Background(), action, false)
}

// startProgram shares the final machine checks and the single play write for
// a selected preview and a specific Up next claim. Only a selected preview
// can be confirmed as a repeat of the last observed run.
func (s *Service) startProgram(ctx context.Context, action UpcomingAction, requireSelection bool) (MachineActionResult, error) {
	result := MachineActionResult{Action: "run_gcode", Path: action.Path}
	withMachine := s.arb.WithMachine
	if action.LastRunAt != nil {
		withMachine = s.arb.TryWithMachine
	}
	err := withMachine(true, func(c *client.Conn) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := s.queryRecoveryStatus(c)
		if err != nil {
			return err
		}
		if st.State != machine.Idle {
			return session.ErrNotIdle
		}
		if action.LastRunAt != nil {
			if err := s.verifyRepeatProgram(c, action); err != nil {
				return err
			}
			// A Z1 transfer can take time. Recheck Idle and the alignment
			// setup against a fresh report after the transfer.
			st, err = s.queryRecoveryStatus(c)
			if err != nil {
				return err
			}
			if st.State != machine.Idle {
				return session.ErrNotIdle
			}
		}
		if isAlignmentProgram(action.Path) {
			entry, ok := s.store.GetEntry(action.Path)
			if !ok || entry.MD5 != action.MD5 {
				return ErrActiveGcodeUnavailable
			}
			setup, err := readAlignmentSetup(entry)
			if err != nil {
				return err
			}
			if err := setup.verify(st); err != nil {
				return err
			}
		}
		// Claim the specific revision durably before issuing play, including when the
		// outcome of the write is ambiguous. Another tab cannot replay the claim.
		claim := !requireSelection
		if requireSelection {
			entry, err := s.confirmedActiveEntry(action)
			if err != nil {
				return err
			}
			claim = entry.Upcoming.ID != 0 && !entry.Upcoming.ReadyAt.IsZero() && entry.Sync == store.Synced && entry.CacheState == store.CacheReady
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if claim {
			if err := s.consumeUpcoming(action, true); err != nil {
				return err
			}
		}
		display := "play " + action.Path
		s.gcodeLog.Append(gcodelog.DirSend, gcodelog.SourceAPI, display)
		result.Command = display
		result.Output, err = s.sendOperatorConsole(c, ensureWireLine(protocol.PlayLine(action.Path)), client.GcodeOpts{Cap: gcodeReplyCap})
		if result.Output != "" {
			s.gcodeLog.Append(gcodelog.DirRecv, gcodelog.SourceAPI, result.Output)
		}
		if err != nil {
			s.gcodeLog.Append(gcodelog.DirRecv, gcodelog.SourceAPI, "error: "+err.Error())
			return err
		}
		if result.Output == "" {
			s.gcodeLog.Append(gcodelog.DirRecv, gcodelog.SourceAPI, "sent: no reply observed")
		}
		result.Message = "Run command sent for " + action.Path + "; machine confirmation was not available."
		if observed, err := s.queryRecoveryStatus(c); err == nil && stateMayReportActiveGcode(observed.State) {
			player := s.observeStartedPlayback(c, observed)
			if observed.State == machine.Run && player.Path == action.Path && strings.EqualFold(player.MD5, action.MD5) {
				result.Verified = true
				result.Message = "Machine running " + action.Path + "."
			}
		}
		return nil
	})
	if err != nil {
		result.Message = err.Error()
	}
	return result, err
}

// Verify both the preview and the machine file. Catalog metadata alone
// cannot detect a same-size edit made outside Sensei on a Z1.
func (s *Service) verifyRepeatProgram(c *client.Conn, action UpcomingAction) error {
	if _, err := s.confirmedActiveEntry(action); err != nil {
		return err
	}
	rc, entry, err := s.ReadCache(action.Path)
	if err != nil {
		return fmt.Errorf("%w: reopen the last program to load its preview: %w", ErrActiveGcodeUnavailable, err)
	}
	defer rc.Close()
	hash := md5.New()
	n, err := io.Copy(hash, rc)
	if err != nil || n != entry.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), action.MD5) {
		return fmt.Errorf("%w: cached program does not match the last run", ErrActiveGcodeUnavailable)
	}
	var digest string
	if supportsMachineProgressCommand(s.store.UISettings().Machine.Learned.Identity.Model) {
		digest, err = c.Md5(action.Path, activePlaybackTimeout)
	} else {
		// Z1 does not answer md5sum. Finish the normal download handshake
		// to leave the parser ready for the next command. No bytes are published.
		var wire bytes.Buffer
		digest, _, err = c.Download(action.Path, &wire, downloadTimeout, nil)
		if err == nil {
			_, digest, err = verifiedDownload(action.Path, wire.Bytes(), digest, "")
		}
	}
	if err != nil {
		return fmt.Errorf("%w: cannot verify the last program on the machine: %w", ErrActiveGcodeUnavailable, err)
	}
	digest = strings.ToLower(strings.Trim(digest, "\x00 \t\r\n"))
	if !strings.EqualFold(digest, action.MD5) {
		if err := s.noteChangedMachineFile(entry, digest); err != nil {
			return fmt.Errorf("%w: machine file changed and the catalog could not be refreshed: %w", ErrActiveGcodeUnavailable, err)
		}
		return fmt.Errorf("%w: machine file differs from the last run. Review the current file before starting", ErrActiveGcodeUnavailable)
	}
	return nil
}
