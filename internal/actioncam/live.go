package actioncam

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LivePort is the UDP port a HERO8 sends its preview stream to, on the host
// that asked for it, and the port it listens on for keep-alive packets.
const LivePort = 8554

// liveKeepAlive is the packet the camera needs every few seconds or it stops
// the preview stream.
var liveKeepAlive = []byte("_GPHD_:0:0:2:0.000000\n")

// ErrLiveRecording is returned while the camera captures: Sensei shows the
// live view only while the GoPro is idle.
var ErrLiveRecording = errors.New("the GoPro is recording; its live view comes back when it stops")

// ErrLiveNoVideo is returned when the camera accepted the stream command but
// no picture arrived.
var ErrLiveNoVideo = errors.New("the GoPro sent no live video")

// liveFrameLimit bounds one decoded JPEG.
const liveFrameLimit = 4 << 20

// LiveDecoder turns the camera's UDP MPEG-TS preview, arriving on port, into
// an mpjpeg stream (ffmpeg's "--ffmpeg" multipart framing with
// Content-length headers). Closing the reader ends the decoder.
type LiveDecoder func(ctx context.Context, port int) (io.ReadCloser, error)

// FFmpegLiveDecoder decodes with the ffmpeg binary at path, re-encoding the
// preview as JPEG frames at fps. flip turns every frame 180 degrees.
func FFmpegLiveDecoder(path string, fps int, flip func() bool) LiveDecoder {
	return func(ctx context.Context, port int) (io.ReadCloser, error) {
		filters := "fps=" + strconv.Itoa(fps)
		if flip != nil && flip() {
			filters += ",hflip,vflip"
		}
		src := fmt.Sprintf("udp://0.0.0.0:%d?overrun_nonfatal=1&fifo_size=1000000&timeout=15000000", port)
		cmd := exec.CommandContext(ctx, path,
			"-nostdin", "-hide_banner", "-loglevel", "error",
			"-fflags", "nobuffer+discardcorrupt", "-flags", "low_delay",
			"-probesize", "256000", "-analyzeduration", "1000000",
			"-f", "mpegts", "-i", src,
			"-an", "-sn", "-vf", filters, "-q:v", "6",
			"-f", "mpjpeg", "-")
		cmd.WaitDelay = 3 * time.Second
		stderr := &limitedBuffer{limit: 4 << 10}
		cmd.Stderr = stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("start ffmpeg: %w", err)
		}
		return &processReader{ReadCloser: out, cmd: cmd, stderr: stderr}, nil
	}
}

type processReader struct {
	io.ReadCloser
	cmd    *exec.Cmd
	stderr *limitedBuffer
	once   sync.Once
}

func (p *processReader) Close() error {
	p.once.Do(func() {
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_ = p.cmd.Wait()
		if msg := strings.TrimSpace(p.stderr.String()); msg != "" {
			log.Printf("actioncam: live decoder: %s", msg)
		}
	})
	return nil
}

type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// readMPJPEG calls emit with each JPEG of an mpjpeg stream until r ends.
func readMPJPEG(r io.Reader, emit func([]byte)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		length := -1
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return err
			}
			if len(line) > 1024 {
				return errors.New("live video: header line too long")
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if length >= 0 {
					break
				}
				continue
			}
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-length") {
				n, err := strconv.Atoi(strings.TrimSpace(v))
				if err != nil {
					return fmt.Errorf("live video: bad frame length %q", v)
				}
				length = n
			}
		}
		if length <= 0 || length > liveFrameLimit {
			return fmt.Errorf("live video: frame of %d bytes", length)
		}
		frame := make([]byte, length)
		if _, err := io.ReadFull(br, frame); err != nil {
			return err
		}
		emit(frame)
	}
}

// LiveConfig wires a Live.
type LiveConfig struct {
	Decoder LiveDecoder
	// Port receives the stream and is where keep-alives go (default LivePort).
	Port int
	// KeepAlive is the keep-alive period (default 2.5s).
	KeepAlive time.Duration
	// FirstFrame bounds the wait for the first picture (default 20s) and
	// NoFrame the gap between pictures once it runs (default 10s).
	FirstFrame time.Duration
	NoFrame    time.Duration
	// Linger keeps the stream running this long after the last viewer
	// leaves, so switching views does not restart it (default 5s).
	Linger time.Duration
	// StartTimeout bounds bringing the link up and starting the stream
	// (default 60s; a BLE wake and Wi-Fi join can take most of it).
	StartTimeout time.Duration
}

// Live shares one GoPro preview stream between every viewer. The stream runs
// only while someone watches and the camera is not recording.
type Live struct {
	m   *Manager
	cfg LiveConfig

	mu     sync.Mutex
	run    *liveRun
	subs   map[int]*liveSub
	nextID int
}

type liveRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	linger *time.Timer
}

type liveSub struct {
	run    *liveRun
	frames chan []byte
}

// NewLive returns a Live for m. A nil Manager or Decoder yields nil.
func NewLive(m *Manager, cfg LiveConfig) *Live {
	if m == nil || cfg.Decoder == nil {
		return nil
	}
	if cfg.Port == 0 {
		cfg.Port = LivePort
	}
	if cfg.KeepAlive <= 0 {
		cfg.KeepAlive = 2500 * time.Millisecond
	}
	if cfg.FirstFrame <= 0 {
		cfg.FirstFrame = 20 * time.Second
	}
	if cfg.NoFrame <= 0 {
		cfg.NoFrame = 10 * time.Second
	}
	if cfg.Linger <= 0 {
		cfg.Linger = 5 * time.Second
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 60 * time.Second
	}
	return &Live{m: m, cfg: cfg, subs: map[int]*liveSub{}}
}

// Watch calls emit with each live frame until ctx ends, emit fails or the
// stream stops, and returns why it stopped. A camera that is recording
// yields ErrLiveRecording.
func (l *Live) Watch(ctx context.Context, emit func([]byte) error) error {
	if l == nil {
		return ErrNotConfigured
	}
	if st := l.m.Snapshot().Camera; st != nil && st.Busy() {
		return ErrLiveRecording
	}
	id, sub := l.subscribe()
	defer l.unsubscribe(id)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sub.run.done:
			// Deliver a frame that raced the end of the run, then report.
			select {
			case frame := <-sub.frames:
				if err := emit(frame); err != nil {
					return err
				}
			default:
			}
			return sub.run.err
		case frame := <-sub.frames:
			if err := emit(frame); err != nil {
				return err
			}
		}
	}
}

func (l *Live) subscribe() (int, *liveSub) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.run == nil {
		ctx, cancel := context.WithCancel(context.Background())
		r := &liveRun{cancel: cancel, done: make(chan struct{})}
		l.run = r
		go l.loop(ctx, r)
	}
	if l.run.linger != nil {
		l.run.linger.Stop()
		l.run.linger = nil
	}
	id := l.nextID
	l.nextID++
	sub := &liveSub{run: l.run, frames: make(chan []byte, 1)}
	l.subs[id] = sub
	return id, sub
}

func (l *Live) unsubscribe(id int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sub, ok := l.subs[id]
	if !ok {
		return
	}
	delete(l.subs, id)
	r := sub.run
	if l.run != r {
		return
	}
	for _, s := range l.subs {
		if s.run == r {
			return
		}
	}
	if r.linger == nil {
		r.linger = time.AfterFunc(l.cfg.Linger, func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, s := range l.subs {
				if s.run == r {
					return
				}
			}
			r.cancel()
		})
	}
}

// broadcast hands frame to every viewer of r, replacing a frame a slow
// viewer has not taken yet.
func (l *Live) broadcast(r *liveRun, frame []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.subs {
		if s.run != r {
			continue
		}
		select {
		case <-s.frames:
		default:
		}
		select {
		case s.frames <- frame:
		default:
		}
	}
}

func (l *Live) loop(ctx context.Context, r *liveRun) {
	defer func() {
		l.mu.Lock()
		if l.run == r {
			l.run = nil
		}
		if r.linger != nil {
			r.linger.Stop()
		}
		l.mu.Unlock()
		r.cancel()
		close(r.done)
	}()
	r.err = l.stream(ctx, r)
}

func (l *Live) stream(ctx context.Context, r *liveRun) error {
	streamCtx, stop := context.WithCancel(ctx)
	defer stop()
	// The receiver must listen before the camera starts sending: the H.264
	// parameter sets come only at the start of the stream, and a decoder
	// that misses them cannot show a picture.
	rc, err := l.cfg.Decoder(streamCtx, l.cfg.Port)
	if err != nil {
		return err
	}
	go func() {
		<-streamCtx.Done()
		_ = rc.Close()
	}()
	startCtx, cancel := context.WithTimeout(streamCtx, l.cfg.StartTimeout)
	host, err := l.m.StartLiveStream(startCtx)
	cancel()
	if err != nil {
		return err
	}
	var why error
	var whyMu sync.Mutex
	fail := func(err error) {
		whyMu.Lock()
		if why == nil {
			why = err
		}
		whyMu.Unlock()
		stop()
	}
	defer func() {
		// The camera ends the stream by itself once keep-alives stop; the
		// stop command is a courtesy, never sent while it records.
		if st := l.m.Snapshot().Camera; st != nil && st.Busy() {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = l.m.StopLiveStream(stopCtx)
	}()

	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(2)
	go func() {
		defer wg.Done()
		l.keepAlive(streamCtx, host)
	}()
	go func() {
		defer wg.Done()
		snaps, unsubscribe := l.m.Subscribe()
		defer unsubscribe()
		for {
			select {
			case <-streamCtx.Done():
				return
			case s, ok := <-snaps:
				if !ok {
					return
				}
				if s.Camera != nil && s.Camera.Busy() {
					fail(ErrLiveRecording)
					return
				}
				if !s.Enabled {
					fail(errors.New("the GoPro was disconnected"))
					return
				}
			}
		}
	}()

	lastFrame := make(chan struct{}, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		wait := l.cfg.FirstFrame
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for {
			select {
			case <-streamCtx.Done():
				return
			case <-lastFrame:
				wait = l.cfg.NoFrame
			case <-timer.C:
				fail(ErrLiveNoVideo)
				return
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(wait)
		}
	}()
	readErr := readMPJPEG(rc, func(frame []byte) {
		select {
		case lastFrame <- struct{}{}:
		default:
		}
		l.broadcast(r, frame)
	})
	stop()
	whyMu.Lock()
	defer whyMu.Unlock()
	if why != nil {
		return why
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if readErr == nil || errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
		return ErrLiveNoVideo
	}
	return readErr
}

func (l *Live) keepAlive(ctx context.Context, host string) {
	conn, err := net.Dial("udp", net.JoinHostPort(host, strconv.Itoa(l.cfg.Port)))
	if err != nil {
		log.Printf("actioncam: live keep-alive: %v", err)
		return
	}
	defer conn.Close()
	t := time.NewTicker(l.cfg.KeepAlive)
	defer t.Stop()
	for {
		_, _ = conn.Write(liveKeepAlive)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// StartLiveStream asks the camera to send its preview stream to this host
// and returns the camera address keep-alives go to. Like a preview photo it
// connects the camera, and it refuses while the camera records.
func (m *Manager) StartLiveStream(ctx context.Context) (string, error) {
	if m == nil {
		return "", ErrNotConfigured
	}
	m.update(func(s *Snapshot) { s.Enabled = true })
	m.cmdMu.Lock()
	defer m.cmdMu.Unlock()
	if err := m.ensureOnlineLocked(ctx); err != nil {
		return "", err
	}
	st, err := m.pollLocked(ctx)
	if err != nil {
		return "", err
	}
	if st.Busy() {
		return "", ErrLiveRecording
	}
	c := m.cli()
	if err := c.LiveStream(ctx, true); err != nil {
		return "", err
	}
	return c.base.Hostname(), nil
}

// StopLiveStream asks the camera to end its preview stream.
func (m *Manager) StopLiveStream(ctx context.Context) error {
	if m == nil {
		return ErrNotConfigured
	}
	m.cmdMu.Lock()
	defer m.cmdMu.Unlock()
	return m.cli().LiveStream(ctx, false)
}

// LiveStream starts (restarts) or stops the legacy preview stream.
func (c *Client) LiveStream(ctx context.Context, on bool) error {
	action := "stop"
	if on {
		action = "restart"
	}
	u := *c.base
	u.Path = "/gp/gpControl/execute"
	u.RawQuery = "p1=gpStream&c1=" + action
	_, err := c.getURL(ctx, u, u.Path, 64<<10)
	return err
}
