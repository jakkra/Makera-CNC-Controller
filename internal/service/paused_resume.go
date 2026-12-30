package service

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"io"
	"strings"

	"github.com/uwin/cnc-proxy/internal/machine"
	"github.com/uwin/cnc-proxy/internal/protocol"
)

// Program-authored pauses (M0/M1/M600) commonly sit before a tool change and
// spindle start: the Fusion plugin's "pause before each setup" writes M600
// ahead of `T<n>M6 … S<rpm> M3`. Resuming such a pause cannot cut with a
// stopped spindle, because the program itself starts the spindle before its
// next feed move. The spindle-ready resume gate exists to protect an operator
// pause that interrupted a cut, so it is relaxed only when the active program
// provably restarts the spindle first.

const (
	// pausedScanLookback is how many lines before the reported player line
	// may hold the pause code itself. The firmware stops reading at the pause
	// line, but this keeps the scan robust to an off-by-a-few progress value.
	pausedScanLookback = 8
	// pausedScanMaxLines bounds the forward scan. A program that has not
	// started the spindle within this many lines is treated as unsafe.
	pausedScanMaxLines = 2000
)

type pausedSpindleScanKey struct {
	path   string
	line   int64
	source string
}

// pausedProgramRestartsSpindle reports whether the active job, from the
// player's current paused line, starts the spindle before any feed motion.
// Results are memoized per job/line/cache identity so per-status snapshots do
// not reread the G-code.
func (s *Service) pausedProgramRestartsSpindle(st machine.Status, playback protocol.PlayStatus) bool {
	line := playerLine(st)
	if st.State != machine.Pause || line == 0 || playback.Path == "" || playback.MD5 == "" {
		return false
	}
	path, err := normalizeRemote(playback.Path)
	if err != nil {
		return false
	}
	key := pausedSpindleScanKey{path: path, line: line, source: playback.MD5}

	s.pausedSpindleScanMu.Lock()
	if s.pausedSpindleScanValid && s.pausedSpindleScanKey == key {
		result := s.pausedSpindleScanResult
		s.pausedSpindleScanMu.Unlock()
		return result
	}
	s.pausedSpindleScanMu.Unlock()

	// Verify the same open bytes that supplied the scan. A queued upload
	// can already have replaced this path in the local catalog.
	rc, entry, err := s.ReadCache(path)
	if err != nil {
		return false
	}
	defer rc.Close()
	if !strings.EqualFold(entry.MD5, playback.MD5) {
		return false
	}
	hash := md5.New()
	source := io.TeeReader(rc, hash)
	result, err := programRestartsSpindleAfterPause(source, line)
	if err != nil {
		return false
	}
	if _, err := io.Copy(io.Discard, source); err != nil || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), playback.MD5) {
		return false
	}

	s.pausedSpindleScanMu.Lock()
	s.pausedSpindleScanKey = key
	s.pausedSpindleScanResult = result
	s.pausedSpindleScanValid = true
	s.pausedSpindleScanMu.Unlock()
	return result
}

// A nearby M600 can explain the pause, but commands at or before the player's
// line have already run. Only subsequent blocks can restart the spindle.
func programRestartsSpindleAfterPause(r io.Reader, pausedLine int64) (bool, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	programPause := false
	for line := int64(1); line <= pausedLine; line++ {
		if !scanner.Scan() {
			return false, scanner.Err()
		}
		if line < pausedLine-pausedScanLookback {
			continue
		}
		text := strings.TrimSpace(stripGcodeComments(scanner.Text()))
		if strings.HasPrefix(text, "/") || strings.ContainsAny(text, "#[]") {
			// A skipped block cannot prove that the player paused here.
			programPause = false
			continue
		}
		for _, word := range parseGcodeWords(text) {
			switch word.letter {
			case 'M':
				switch word.value {
				case 0, 1, 600:
					programPause = true
				case 3, 4, 5, 98, 99:
					programPause = false
				}
			case 'X', 'Y', 'Z', 'A', 'B', 'C', 'I', 'J', 'K':
				programPause = false
			}
		}
	}
	if !programPause {
		return false, nil
	}

	rapid := false
	spindleStarted := false
	speed := 0.0
	for scanned := 0; scanned < pausedScanMaxLines; scanned++ {
		if !scanner.Scan() {
			return scanner.Err() == nil, scanner.Err()
		}
		line := strings.TrimSpace(stripGcodeComments(scanner.Text()))
		if strings.HasPrefix(line, "/") || strings.ContainsAny(line, "#[]") {
			return false, nil // optional blocks and expressions have no certain effect
		}
		block := parseGcodeWords(line)
		spindle := spindleBlock(block)
		if spindle.ambiguousSpeed {
			return false, nil
		}
		readyBefore := spindleStarted && speed > 0 && finite(speed)
		if spindle.hasSpeed {
			speed = spindle.speed
		}
		axis, end := false, false
		for _, word := range block {
			switch word.letter {
			case 'M':
				switch word.value {
				case 3, 4:
					spindleStarted = true
				case 5:
					spindleStarted = false
				case 0, 1, 2, 30, 600:
					end = true
				case 98, 99:
					return false, nil
				}
			case 'G':
				switch {
				case word.value == 0:
					rapid = true
				case word.value == 65 || (word.value >= 38 && word.value < 39):
					return false, nil
				case word.value == 1 || word.value == 2 || word.value == 3 || (word.value >= 81 && word.value <= 89):
					rapid = false
				}
			case 'X', 'Y', 'Z', 'A', 'B', 'C', 'I', 'J', 'K':
				axis = true
			}
		}
		if axis && !rapid {
			return readyBefore && spindleStarted && speed > 0 && finite(speed), nil
		}
		if end {
			return true, nil
		}
	}
	return false, nil
}
