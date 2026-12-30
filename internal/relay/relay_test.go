package relay

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
	"github.com/uwin/cnc-proxy/internal/gcodelog"
	"github.com/uwin/cnc-proxy/internal/machinetransport"
	"github.com/uwin/cnc-proxy/internal/protocol"
)

type testDownloadCache struct {
	files map[string][]byte
}

func (c testDownloadCache) OpenDownloadCache(remotePath string) (io.ReaderAt, io.Closer, int64, string, error) {
	b, ok := c.files[remotePath]
	if !ok {
		return nil, nil, 0, "", io.EOF
	}
	sum := md5.Sum(b)
	return bytes.NewReader(b), io.NopCloser(bytes.NewReader(nil)), int64(len(b)), hex.EncodeToString(sum[:]), nil
}

// frameMachine is a minimal in-test machine that reads whole frames and lets the
// test script its replies. It records the controller frames it received.
type frameMachine struct {
	ln       net.Listener
	mu       sync.Mutex
	received []protocol.Frame
	onFrame  func(c net.Conn, f protocol.Frame)
}

func newFrameMachine(t *testing.T) *frameMachine {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &frameMachine{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return m
}

func (m *frameMachine) serve(c net.Conn) {
	defer c.Close()
	var sc protocol.Scanner
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		for _, f := range sc.Push(buf[:n]) {
			m.mu.Lock()
			m.received = append(m.received, f)
			fn := m.onFrame
			m.mu.Unlock()
			if fn != nil {
				fn(c, f)
			}
		}
		if err != nil {
			return
		}
	}
}

func (m *frameMachine) recvFrames() []protocol.Frame {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]protocol.Frame(nil), m.received...)
}

func startRelay(t *testing.T, m *frameMachine) (*Server, string) {
	t.Helper()
	srv := &Server{Dial: func() (string, error) { return m.ln.Addr().String(), nil }}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proxyLn.Close() })
	go srv.Serve(proxyLn)
	return srv, proxyLn.Addr().String()
}

// TestRelayForwardsFramesVerbatim checks a controller frame reaches the machine
// byte-for-byte and a machine reply reaches the controller byte-for-byte.
func TestRelayForwardsFramesVerbatim(t *testing.T) {
	m := newFrameMachine(t)
	// Echo an "ok" NORMAL_INFO reply for each gcode the machine receives.
	m.onFrame = func(c net.Conn, f protocol.Frame) {
		if f.Cmd == protocol.CmdCtrlMulti {
			c.Write(protocol.Encode(protocol.CmdNormalInfo, []byte("ok\r\n")))
		}
	}
	_, addr := startRelay(t, m)

	client, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	gcode := protocol.Encode(protocol.CmdCtrlMulti, []byte("G0 X10\n"))
	if _, err := client.Write(gcode); err != nil {
		t.Fatal(err)
	}

	// Read the reply frame back.
	client.SetReadDeadline(time.Now().Add(2 * time.Second))
	var sc protocol.Scanner
	buf := make([]byte, 256)
	n, _ := client.Read(buf)
	frames := sc.Push(buf[:n])
	if len(frames) == 0 || frames[0].Cmd != protocol.CmdNormalInfo || string(frames[0].Data) != "ok\r\n" {
		t.Fatalf("controller did not get the ok reply: %+v", frames)
	}

	// Machine should have received exactly the gcode frame, unaltered.
	time.Sleep(50 * time.Millisecond)
	rf := m.recvFrames()
	if len(rf) != 1 || !bytes.Equal(rf[0].Raw, gcode) {
		t.Fatalf("machine received %d frames; first matches gcode=%v", len(rf), len(rf) == 1 && bytes.Equal(rf[0].Raw, gcode))
	}
}

func TestRelayUsesGenericMachineTransport(t *testing.T) {
	m := newFrameMachine(t)
	m.onFrame = func(c net.Conn, f protocol.Frame) {
		if f.Cmd == protocol.CmdCtrlSingle && len(f.Data) == 1 && f.Data[0] == '?' {
			c.Write(protocol.Encode(protocol.CmdStatusRes, []byte("<Idle|MPos:0,0,0>")))
		}
	}
	var dials atomic.Int32
	srv := &Server{
		MachineDial: func() (*machinetransport.Opened, error) {
			dials.Add(1)
			c, err := net.Dial("tcp", m.ln.Addr().String())
			if err != nil {
				return nil, err
			}
			return &machinetransport.Opened{
				Conn:       c,
				Label:      "fake-usb",
				Kind:       machinetransport.KindUSB,
				PacketSize: machinetransport.USBPacketSize,
			}, nil
		},
	}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proxyLn.Close() })
	go srv.Serve(proxyLn)

	controller, err := net.Dial("tcp", proxyLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	if _, err := controller.Write(protocol.QueryStatus()); err != nil {
		t.Fatal(err)
	}
	readControllerFrame(t, controller, protocol.CmdStatusRes)
	if got := dials.Load(); got != 1 {
		t.Fatalf("MachineDial calls = %d, want 1", got)
	}
}

func TestRelayServesControllerDownloadFromCache(t *testing.T) {
	m := newFrameMachine(t)
	srv, addr := startRelay(t, m)
	content := []byte("G0 X0\nG1 X10 Y5\n")
	sum := md5.Sum(content)
	wantMD5 := hex.EncodeToString(sum[:])
	srv.DownloadCache = testDownloadCache{files: map[string][]byte{
		"/sd/gcodes/from web.nc": content,
	}}

	controller, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()

	if _, err := controller.Write(protocol.DownloadCommand("/sd/gcodes/from web.nc")); err != nil {
		t.Fatal(err)
	}
	md5Frame := readControllerFrame(t, controller, protocol.CmdFileMD5)
	if string(md5Frame.Data) != wantMD5 {
		t.Fatalf("FILE_MD5 = %q, want %q", md5Frame.Data, wantMD5)
	}
	if _, err := controller.Write(protocol.Encode(protocol.CmdFileView, nil)); err != nil {
		t.Fatal(err)
	}
	view := readControllerFrame(t, controller, protocol.CmdFileView)
	if len(view.Data) != 6 {
		t.Fatalf("FILE_VIEW len = %d, want 6", len(view.Data))
	}
	if got := binary.BigEndian.Uint32(view.Data[:4]); got != 1 {
		t.Fatalf("FILE_VIEW packets = %d, want 1", got)
	}
	req := make([]byte, 4)
	binary.BigEndian.PutUint32(req, 1)
	if _, err := controller.Write(protocol.Encode(protocol.CmdFileData, req)); err != nil {
		t.Fatal(err)
	}
	data := readControllerFrame(t, controller, protocol.CmdFileData)
	if gotSeq := binary.BigEndian.Uint32(data.Data[:4]); gotSeq != 1 {
		t.Fatalf("FILE_DATA seq = %d, want 1", gotSeq)
	}
	if got := data.Data[4:]; !bytes.Equal(got, content) {
		t.Fatalf("FILE_DATA content = %q, want %q", got, content)
	}
	if _, err := controller.Write(protocol.Encode(protocol.CmdFileEnd, nil)); err != nil {
		t.Fatal(err)
	}
	readControllerFrame(t, controller, protocol.CmdFileEnd)

	time.Sleep(50 * time.Millisecond)
	if frames := m.recvFrames(); len(frames) != 0 {
		t.Fatalf("cache hit should not reach machine; got %s", frameSummary(frames))
	}
}

func TestRelayForwardsControllerDownloadOnCacheMiss(t *testing.T) {
	m := newFrameMachine(t)
	m.onFrame = func(c net.Conn, f protocol.Frame) {
		if f.Cmd == protocol.CmdFileStart {
			c.Write(protocol.Encode(protocol.CmdFileCancel, []byte("not found")))
		}
	}
	srv, addr := startRelay(t, m)
	srv.DownloadCache = testDownloadCache{files: map[string][]byte{}}

	controller, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()

	raw := protocol.DownloadCommand("/sd/gcodes/missing.nc")
	if _, err := controller.Write(raw); err != nil {
		t.Fatal(err)
	}
	readControllerFrame(t, controller, protocol.CmdFileCancel)
	waitForMachineFrame(t, m, protocol.CmdFileStart)
	frames := m.recvFrames()
	if len(frames) == 0 || !bytes.Equal(frames[0].Raw, raw) {
		t.Fatalf("machine did not receive original download frame; got %s", frameSummary(frames))
	}
	checkTransferReleased(t, srv)
}

func TestRelayReleasesAfterMachineEndsUpload(t *testing.T) {
	m := newFrameMachine(t)
	m.onFrame = func(c net.Conn, f protocol.Frame) {
		switch f.Cmd {
		case protocol.CmdFileMD5:
			c.Write(protocol.Encode(protocol.CmdFileView, nil))
		case protocol.CmdFileView:
			c.Write(protocol.Encode(protocol.CmdFileData, []byte{0, 0, 0, 1}))
		case protocol.CmdFileData:
			c.Write(protocol.Encode(protocol.CmdFileEnd, nil))
		}
	}
	srv, addr := startRelay(t, m)
	controller, err := client.Dial(addr, time.Second, client.WithUploadStartDelay(0))
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	content := []byte("G21\n")
	sum := md5.Sum(content)
	if err := controller.Upload("/sd/gcodes/job.nc", bytes.NewReader(content), int64(len(content)), hex.EncodeToString(sum[:]), 2*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	checkTransferReleased(t, srv)
}

func checkTransferReleased(t *testing.T, srv *Server) {
	t.Helper()
	_, release, err := srv.AcquireMachine()
	if err != nil {
		t.Fatalf("injection after transfer: %v", err)
	}
	release()
	_, _, release, err = srv.AcquireInteractive()
	if err != nil {
		t.Fatalf("interactive lease after transfer: %v", err)
	}
	release()
}

// TestRelaySniffsGcodeIntoLog verifies that a controller's command lines and
// the machine's textual replies land in the gcode log, while `?` status polls
// and their STATUS_RES replies stay out of it.
func TestRelaySniffsGcodeIntoLog(t *testing.T) {
	m := newFrameMachine(t)
	m.onFrame = func(c net.Conn, f protocol.Frame) {
		switch f.Cmd {
		case protocol.CmdCtrlMulti:
			c.Write(protocol.Encode(protocol.CmdNormalInfo, []byte("ok\r\n")))
		case protocol.CmdCtrlSingle:
			if len(f.Data) == 1 && f.Data[0] == '?' {
				c.Write(protocol.Encode(protocol.CmdStatusRes, []byte("<Idle|MPos:0,0,0>")))
			}
		}
	}
	glog := gcodelog.New(50)
	srv, addr := startRelay(t, m)
	srv.GcodeLog = glog

	controller, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	drainController(controller)

	// A status poll (must NOT be logged), then a gcode line (must be logged,
	// with its escaped space decoded), then the machine's "ok" reply.
	controller.Write(protocol.QueryStatus())
	controller.Write(protocol.Encode(protocol.CmdCtrlMulti, []byte("G0\x01X10\n")))

	deadline := time.Now().Add(2 * time.Second)
	var lines []gcodelog.Line
	for time.Now().Before(deadline) {
		lines = glog.Recent()
		if len(lines) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(lines) != 2 {
		t.Fatalf("log = %+v, want exactly [send G0 X10, recv ok]", lines)
	}
	if lines[0].Dir != gcodelog.DirSend || lines[0].Source != gcodelog.SourceController || lines[0].Text != "G0 X10" {
		t.Errorf("send line = %+v", lines[0])
	}
	if lines[1].Dir != gcodelog.DirRecv || lines[1].Text != "ok" {
		t.Errorf("recv line = %+v", lines[1])
	}
}

// TestInjectionResponsesNotLoggedAsController verifies frames diverted to an
// injected operation do not appear in the log as controller traffic (the
// injecting side logs its own conversation under the "api" source).
func TestInjectionResponsesNotLoggedAsController(t *testing.T) {
	m := newFrameMachine(t)
	m.onFrame = func(c net.Conn, f protocol.Frame) {
		if f.Cmd == protocol.CmdCtrlMulti {
			c.Write(protocol.Encode(protocol.CmdNormalInfo, []byte("injected-reply\r\n")))
		}
	}
	glog := gcodelog.New(50)
	srv, addr := startRelay(t, m)
	srv.GcodeLog = glog

	controller, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close()
	drainController(controller)
	time.Sleep(100 * time.Millisecond) // let the session establish

	it, release, err := srv.AcquireMachine()
	if err != nil {
		t.Fatalf("AcquireMachine: %v", err)
	}
	it.Write(protocol.Encode(protocol.CmdCtrlMulti, []byte("version\n")))
	it.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 4096)
	it.Read(buf) // consume the diverted reply
	release()

	for _, ln := range glog.Recent() {
		if ln.Source == gcodelog.SourceController && ln.Text == "injected-reply" {
			t.Errorf("diverted injection reply was logged as controller traffic: %+v", ln)
		}
	}
}

// TestRelaySingleSession verifies a second controller is refused while one is
// active.
func TestRelaySingleSession(t *testing.T) {
	m := newFrameMachine(t)
	_, addr := startRelay(t, m)

	first, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	time.Sleep(100 * time.Millisecond)

	second, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	second.SetReadDeadline(time.Now().Add(time.Second))
	b := make([]byte, 1)
	if _, err := second.Read(b); err == nil {
		t.Error("second session was not refused")
	}
}

// TestInjectionNoSession confirms AcquireMachine fails when no controller is
// connected (callers fall back to owner mode).
func TestInjectionNoSession(t *testing.T) {
	srv := &Server{Dial: func() (string, error) { return "", nil }}
	if _, _, err := srv.AcquireMachine(); err != ErrNoSession {
		t.Errorf("AcquireMachine with no session = %v, want ErrNoSession", err)
	}
}

// drainController reads and discards from a connection until closed, so the
// relay's controller->machine pump isn't blocked on a full socket.
func drainController(c net.Conn) {
	go io.Copy(io.Discard, c)
}
