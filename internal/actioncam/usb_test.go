package actioncam

import (
	"context"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/uwin/cnc-proxy/internal/actioncam/actioncamtest"
)

// usbPort is a fake USB attachment the tests plug and unplug.
type usbPort struct {
	mu    sync.Mutex
	hosts []string
}

func (p *usbPort) set(hosts ...string) { p.mu.Lock(); p.hosts = hosts; p.mu.Unlock() }
func (p *usbPort) discover() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.hosts...)
}

func countRequests(cam *actioncamtest.Camera, prefix string) int {
	n := 0
	for _, r := range cam.Requests(true) {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func TestUSBPreferredOverWiFi(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	port := &usbPort{}
	port.set(cam.StartUSB())
	cam.SetDown(true) // camera AP off: only USB answers
	link := &fakeLink{}
	m := newTestManager(t, cam, Config{Waker: link, Joiner: link, USBDiscover: port.discover})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls := link.Calls(); len(calls) != 0 {
		t.Fatalf("Wi-Fi/BLE used despite USB: %v", calls)
	}
	snap := m.Snapshot()
	if snap.Link != LinkOnline || snap.Transport != TransportUSB || !snap.USBConfigured || snap.Info == nil {
		t.Fatalf("snapshot = %+v", snap)
	}
	if countRequests(cam, "/gp/gpWebcam/EXIT") != 1 {
		t.Fatalf("webcam mode not left on a fresh USB link: %v", cam.Requests(true))
	}
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeTimelapseVideo, IntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	if _, rec := cam.State(); !rec {
		t.Fatal("not recording over USB")
	}
}

func TestSwitchesBetweenUSBAndWiFi(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	usbHost := cam.StartUSB()
	port := &usbPort{}
	m := newTestManager(t, cam, Config{USBDiscover: port.discover})
	ctx := context.Background()
	if err := m.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Transport; got != TransportWiFi {
		t.Fatalf("no cable: transport = %q", got)
	}
	// Cable plugged in: the next keep-alive moves to USB.
	port.set(usbHost)
	if err := m.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Transport; got != TransportUSB {
		t.Fatalf("cable in: transport = %q", got)
	}
	// Cable pulled: the interface disappears and Wi-Fi takes over.
	port.set()
	cam.SetUSBDown(true)
	if err := m.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Transport; got != TransportWiFi {
		t.Fatalf("cable out: transport = %q", got)
	}
	// Interface still listed but the camera no longer answers on it.
	port.set(usbHost)
	if err := m.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().Transport; got != TransportWiFi {
		t.Fatalf("dead USB: transport = %q", got)
	}
	// Each path change refreshed identity: Wi-Fi, USB, Wi-Fi.
	if n := countRequests(cam, "/gp/gpControl/command/setup/date_time"); n != 3 {
		t.Fatalf("clock set %d times, want 3", n)
	}
}

func TestUSBShutterRecoversFromWebcamMode(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	port := &usbPort{}
	port.set(cam.StartUSB())
	m := newTestManager(t, cam, Config{USBDiscover: port.discover})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	cam.SetWebcam(true) // a preview was opened after the link came up
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeVideo}); err != nil {
		t.Fatal(err)
	}
	if _, rec := cam.State(); !rec {
		t.Fatal("not recording after leaving webcam mode")
	}
}

func TestWiFiShutterErrorNeverUsesWebcamEndpoints(t *testing.T) {
	cam := actioncamtest.New()
	defer cam.Close()
	m := newTestManager(t, cam, Config{})
	if err := m.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	cam.SetWebcam(true)
	if err := m.StartCapture(context.Background(), CaptureRequest{Mode: ModeVideo}); err == nil {
		t.Fatal("start succeeded")
	}
	if n := countRequests(cam, "/gp/gpWebcam/"); n != 0 {
		t.Fatalf("webcam endpoints used over Wi-Fi: %d", n)
	}
}

func TestUSBHostsFromAddrs(t *testing.T) {
	addr := func(cidr string) net.Addr {
		ip, n, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		n.IP = ip
		return n
	}
	got := usbHostsFromAddrs([]net.Addr{
		addr("192.168.1.53/24"),
		addr("172.21.181.53/24"),
		addr("172.21.181.52/24"), // same camera, second host address
		addr("172.17.0.1/16"),    // docker
		addr("172.25.140.10/16"), // wrong mask
		addr("100.95.139.35/32"),
		addr("fe80::1/64"),
	})
	if want := []string{"172.21.181.51:8080"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts = %v, want %v", got, want)
	}
}

func TestParseStatusToleratesControlBytes(t *testing.T) {
	body := []byte("{\"status\":{\n\"1\":1,\"8\":0,\"29\":\"\x94\xf6u\x08j\",\"30\":\"\x89v\x04\",\"70\":5,\"82\":1,\"89\":12},\"settings\":{}}")
	st, err := parseStatus(body)
	if err != nil {
		t.Fatal(err)
	}
	if st.BatteryPercent != 5 || !st.Ready || st.Mode != ModeVideo {
		t.Fatalf("status = %+v", st)
	}
}
