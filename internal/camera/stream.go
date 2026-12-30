package camera

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	frameLimit       = 8 << 20
	streamTimeout    = 12 * time.Second
	snapshotInterval = 1500 * time.Millisecond
)

// Frame is immutable after publication. Text is a Z1 status, never an image.
type Frame struct {
	Data        []byte
	ContentType string
	Text        bool
	Snapshot    bool
}

type producer func(context.Context, func(Frame)) error

// Each camera has one producer for the lifetime of its viewers. A viewer
// blocked on a network write skips directly to the latest frame on return.
type stream struct {
	mu     sync.Mutex
	run    *streamRun
	closed bool
}

type streamRun struct {
	cancel    context.CancelFunc
	done      chan struct{}
	changed   chan struct{}
	viewers   int
	latest    Frame
	published time.Time
	seq       uint64
	err       error
}

func (s *stream) watch(ctx context.Context, produce producer, timeout time.Duration, emit func(Frame) error) error {
	var r *streamRun
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return context.Canceled
		}
		r = s.run
		if r == nil {
			runCtx, cancel := context.WithCancel(context.Background())
			r = &streamRun{cancel: cancel, done: make(chan struct{}), changed: make(chan struct{})}
			s.run = r
			go s.produce(runCtx, r, produce, timeout)
		} else if r.viewers == 0 {
			// A previous viewer just left. Wait for stop_stream and socket
			// teardown before opening another conversation with this camera.
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-r.done:
				continue
			}
		}
		r.viewers++
		s.mu.Unlock()
		break
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		r.viewers--
		if r.viewers == 0 {
			r.cancel()
		}
	}()
	var seen uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		frame, seq, changed, err, published := r.latest, r.seq, r.changed, r.err, r.published
		s.mu.Unlock()
		// A late viewer must not treat a frozen producer's last picture
		// as new. Skip images older than one snapshot interval.
		if seq != seen && time.Since(published) <= snapshotInterval {
			if err := emit(frame); err != nil {
				return err
			}
			seen = seq
			continue
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (s *stream) produce(ctx context.Context, r *streamRun, produce producer, timeout time.Duration) {
	watchdog := time.AfterFunc(timeout, r.cancel)
	err := produce(ctx, func(frame Frame) {
		if !frame.Text {
			watchdog.Reset(timeout)
		}
		s.mu.Lock()
		r.seq++
		r.latest = frame
		r.published = time.Now()
		close(r.changed)
		r.changed = make(chan struct{})
		s.mu.Unlock()
	})
	watchdog.Stop()
	r.cancel()
	if err == nil {
		err = io.EOF
	}
	s.mu.Lock()
	r.err = err
	s.run = nil
	close(r.changed)
	close(r.done)
	s.mu.Unlock()
}

func (s *stream) close() {
	s.mu.Lock()
	s.closed = true
	r := s.run
	if r != nil {
		r.cancel()
	}
	s.mu.Unlock()
	if r != nil {
		<-r.done
	}
}

// Close stops the camera producers, including hijacked WebSocket sessions.
func (m *Manager) Close() {
	m.builtinStream.close()
	m.externalStream.close()
}

func (m *Manager) WatchBuiltin(ctx context.Context, emit func(Frame) error) error {
	return m.builtinStream.watch(ctx, m.readBuiltin, streamTimeout, emit)
}

func (m *Manager) readBuiltin(ctx context.Context, publish func(Frame)) error {
	source := m.BuiltinWSURL()
	if source == "" {
		return ErrNotConfigured
	}
	ws, _, err := websocket.Dial(ctx, source, &websocket.DialOptions{
		HTTPClient: m.httpClient, CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(frameLimit)
	start, cancel := context.WithTimeout(ctx, 2*time.Second)
	err = ws.Write(start, websocket.MessageText, []byte("start_stream"))
	cancel()
	if err != nil {
		return err
	}

	// Cancelling a coder/websocket read closes the socket. Send stop before
	// unblocking the read, even if the camera never supplied its first frame.
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ws.Write(stopCtx, websocket.MessageText, []byte("stop_stream"))
		_ = ws.CloseNow()
	})
	defer func() {
		if !stop() {
			<-stopped
		}
	}()
	for {
		typ, data, err := ws.Read(context.Background())
		if err != nil {
			return err
		}
		publish(Frame{Text: typ == websocket.MessageText, Data: data, ContentType: "image/jpeg"})
	}
}

func (m *Manager) WatchExternal(ctx context.Context, emit func(Frame) error) error {
	return m.externalStream.watch(ctx, m.readExternal, streamTimeout, emit)
}

func (m *Manager) readExternal(ctx context.Context, publish func(Frame)) error {
	for {
		resp, err := m.ExternalResponse(ctx)
		if err != nil {
			return err
		}
		snapshot, err := readResponse(resp, publish)
		resp.Body.Close()
		if err != nil || !snapshot {
			return err
		}
		// All dashboard viewers share the same polling cadence. A single
		// HTTP snapshot viewer unsubscribes immediately after the first image.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(snapshotInterval):
		}
	}
}

func readResponse(resp *http.Response, publish func(Frame)) (bool, error) {
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return false, fmt.Errorf("camera returned status %d", resp.StatusCode)
	}
	media, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return false, err
	}
	if media != "multipart/x-mixed-replace" {
		return true, readFrame(resp.Body, media, true, resp.ContentLength, publish)
	}
	boundary := params["boundary"]
	if boundary == "" || len(boundary) > 70 {
		return false, errors.New("invalid camera boundary")
	}
	reader := multipart.NewReader(resp.Body, boundary)
	for {
		part, err := reader.NextRawPart()
		if err != nil {
			return false, err
		}
		contentType := part.Header.Get("Content-Type")
		if contentType == "" {
			contentType = "image/jpeg"
		}
		media, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return false, err
		}
		// uStreamer supplies a length. Publish without waiting for the
		// next MIME boundary, particularly on a low-frame-rate source.
		length := int64(-1)
		if raw := part.Header.Get("Content-Length"); raw != "" {
			length, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || length < 1 {
				return false, errors.New("invalid camera part length")
			}
		}
		if err := readFrame(part, media, false, length, publish); err != nil {
			return false, err
		}
	}
}

func readFrame(r io.Reader, media string, snapshot bool, length int64, publish func(Frame)) error {
	switch strings.ToLower(media) {
	case "image/jpeg", "image/png":
	default:
		return errors.New("unsupported camera image type")
	}
	if length > frameLimit {
		return errors.New("camera frame too large")
	}
	var data []byte
	var err error
	if length > 0 {
		data = make([]byte, length)
		_, err = io.ReadFull(r, data)
	} else {
		data, err = io.ReadAll(io.LimitReader(r, frameLimit+1))
	}
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > frameLimit {
		return errors.New("invalid camera frame size")
	}
	publish(Frame{Data: data, ContentType: media, Snapshot: snapshot})
	return nil
}
