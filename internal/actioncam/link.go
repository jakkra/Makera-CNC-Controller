package actioncam

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Waker turns on the camera's Wi-Fi access point, normally over BLE.
type Waker interface {
	Wake(ctx context.Context) error
}

// Joiner joins the host to the camera's Wi-Fi access point.
type Joiner interface {
	Join(ctx context.Context) error
}

// ReadBLEAddress returns the first field of the credentials file, which holds
// the camera's BLE address. The rest of the file (SSID and password) is never
// read into memory beyond the first line.
func ReadBLEAddress(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("camera credentials: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return "", errors.New("camera credentials: file is empty")
	}
	fields := strings.Fields(sc.Text())
	if len(fields) == 0 {
		return "", errors.New("camera credentials: first line is empty")
	}
	addr := strings.ToUpper(fields[0])
	if _, err := net.ParseMAC(addr); err != nil {
		return "", errors.New("camera credentials: first line is not a BLE address")
	}
	return addr, nil
}

// GoPro BLE command/response characteristics (service FEA6).
const (
	goproCommandUUID  = "b5f90072-aa8d-11e3-9046-0002a5d5c51b"
	goproResponseUUID = "b5f90073-aa8d-11e3-9046-0002a5d5c51b"
)

// apOnCommand is "AP control: on"; the camera answers 02 17 00 on success.
var apOnCommand = []byte{0x03, 0x17, 0x01, 0x01}

// BlueZWaker enables the camera AP through BlueZ on the system D-Bus. The
// camera must already be bonded (BlueZ then encrypts the link on its own),
// so no pairing agent is needed at run time.
type BlueZWaker struct {
	// Address returns the camera BLE address; read lazily so a missing
	// credentials file only fails wake attempts, not service start.
	Address func() (string, error)
}

func (w *BlueZWaker) Wake(ctx context.Context) error {
	addr, err := w.Address()
	if err != nil {
		return err
	}
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		// The bus connection closes when ctx ends, which surfaces as a bare
		// "use of closed network connection"; report the timeout instead.
		if ctx.Err() != nil {
			return fmt.Errorf("ble: the GoPro did not wake before the time limit (is it switched off or out of power?): %w", ctx.Err())
		}
		return fmt.Errorf("ble: system bus: %w", err)
	}
	defer conn.Close()

	devPath, err := findBlueZDevice(ctx, conn, addr)
	if err != nil {
		return err
	}
	dev := conn.Object("org.bluez", devPath)
	if call := dev.CallWithContext(ctx, "org.bluez.Device1.Connect", 0); call.Err != nil {
		return fmt.Errorf("ble: connect: %w", call.Err)
	}
	defer func() {
		discCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dev.CallWithContext(discCtx, "org.bluez.Device1.Disconnect", 0)
	}()

	var cmdPath, respPath dbus.ObjectPath
	for cmdPath == "" || respPath == "" {
		objects, err := managedObjects(ctx, conn)
		if err != nil {
			return err
		}
		for path, ifaces := range objects {
			if !strings.HasPrefix(string(path), string(devPath)+"/") {
				continue
			}
			props, ok := ifaces["org.bluez.GattCharacteristic1"]
			if !ok {
				continue
			}
			uuid, _ := props["UUID"].Value().(string)
			switch strings.ToLower(uuid) {
			case goproCommandUUID:
				cmdPath = path
			case goproResponseUUID:
				respPath = path
			}
		}
		if cmdPath != "" && respPath != "" {
			break
		}
		select {
		case <-ctx.Done():
			return errors.New("ble: GoPro command characteristics not found (services not resolved)")
		case <-time.After(300 * time.Millisecond):
		}
	}

	if err := conn.AddMatchSignalContext(ctx,
		dbus.WithMatchObjectPath(respPath),
		dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
		dbus.WithMatchMember("PropertiesChanged")); err != nil {
		return fmt.Errorf("ble: match signal: %w", err)
	}
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)

	resp := conn.Object("org.bluez", respPath)
	if call := resp.CallWithContext(ctx, "org.bluez.GattCharacteristic1.StartNotify", 0); call.Err != nil {
		return fmt.Errorf("ble: start notify: %w", call.Err)
	}
	defer resp.CallWithContext(context.Background(), "org.bluez.GattCharacteristic1.StopNotify", 0)

	opts := map[string]dbus.Variant{"type": dbus.MakeVariant("request")}
	if call := conn.Object("org.bluez", cmdPath).CallWithContext(ctx, "org.bluez.GattCharacteristic1.WriteValue", 0, apOnCommand, opts); call.Err != nil {
		return fmt.Errorf("ble: write AP on: %w", call.Err)
	}
	for {
		select {
		case <-ctx.Done():
			return errors.New("ble: no response to AP on")
		case sig := <-signals:
			if sig == nil || sig.Path != respPath || len(sig.Body) < 2 {
				continue
			}
			changed, ok := sig.Body[1].(map[string]dbus.Variant)
			if !ok {
				continue
			}
			v, ok := changed["Value"]
			if !ok {
				continue
			}
			value, _ := v.Value().([]byte)
			if len(value) >= 3 && value[1] == 0x17 {
				if value[2] != 0 {
					return fmt.Errorf("ble: camera rejected AP on (status %d)", value[2])
				}
				return nil
			}
		}
	}
}

func managedObjects(ctx context.Context, conn *dbus.Conn) (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, error) {
	var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	err := conn.Object("org.bluez", "/").CallWithContext(ctx, "org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objects)
	if err != nil {
		return nil, fmt.Errorf("ble: list BlueZ objects: %w", err)
	}
	return objects, nil
}

// findBlueZDevice returns the BlueZ object for addr, scanning briefly when
// BlueZ has not seen the camera recently.
func findBlueZDevice(ctx context.Context, conn *dbus.Conn, addr string) (dbus.ObjectPath, error) {
	lookup := func() (dbus.ObjectPath, dbus.ObjectPath, bool, error) {
		objects, err := managedObjects(ctx, conn)
		if err != nil {
			return "", "", false, err
		}
		var adapter dbus.ObjectPath
		for path, ifaces := range objects {
			if _, ok := ifaces["org.bluez.Adapter1"]; ok && adapter == "" {
				adapter = path
			}
			props, ok := ifaces["org.bluez.Device1"]
			if !ok {
				continue
			}
			if a, _ := props["Address"].Value().(string); strings.EqualFold(a, addr) {
				paired, _ := props["Paired"].Value().(bool)
				return path, adapter, paired, nil
			}
		}
		return "", adapter, false, nil
	}
	path, adapter, paired, err := lookup()
	if err != nil {
		return "", err
	}
	if path == "" && adapter != "" {
		ad := conn.Object("org.bluez", adapter)
		if call := ad.CallWithContext(ctx, "org.bluez.Adapter1.StartDiscovery", 0); call.Err == nil {
			defer ad.CallWithContext(context.Background(), "org.bluez.Adapter1.StopDiscovery", 0)
		}
		for path == "" {
			select {
			case <-ctx.Done():
				return "", errors.New("ble: camera not found; is it powered and in range?")
			case <-time.After(time.Second):
			}
			if path, _, paired, err = lookup(); err != nil {
				return "", err
			}
		}
	}
	if path == "" {
		return "", errors.New("ble: no Bluetooth adapter")
	}
	if !paired {
		return "", errors.New("ble: camera is not bonded with this host; pair it once with a NoInputNoOutput agent")
	}
	return path, nil
}

// CommandWaker runs an operator-configured helper instead of the built-in
// BlueZ client. A non-zero exit is a failed wake.
type CommandWaker struct {
	Argv []string
}

func (w *CommandWaker) Wake(ctx context.Context) error {
	if len(w.Argv) == 0 {
		return errors.New("ble: wake command is empty")
	}
	out, err := exec.CommandContext(ctx, w.Argv[0], w.Argv[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ble: wake command: %w: %s", err, lastLine(out))
	}
	return nil
}

// NMCLIJoiner brings up a stored NetworkManager connection, which already
// holds the AP password, so Sensei never handles the secret.
type NMCLIJoiner struct {
	Connection string
	Interface  string
}

func (j *NMCLIJoiner) Join(ctx context.Context) error {
	if strings.TrimSpace(j.Connection) == "" {
		return errors.New("wifi: no NetworkManager connection configured")
	}
	args := []string{"--wait", "25", "connection", "up", "id", j.Connection}
	if j.Interface != "" {
		args = append(args, "ifname", j.Interface)
	}
	out, err := exec.CommandContext(ctx, "nmcli", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("wifi: nmcli connection up %s: %w: %s", j.Connection, err, lastLine(out))
	}
	return nil
}

func lastLine(out []byte) string {
	out = bytes.TrimSpace(out)
	if i := bytes.LastIndexByte(out, '\n'); i >= 0 {
		out = out[i+1:]
	}
	if len(out) > 200 {
		out = out[:200]
	}
	return string(out)
}

// DiscoverUSBHosts returns the gpControl address of every GoPro reachable
// over USB. A HERO8 on USB is a CDC Ethernet device that hands the host an
// address in 172.2X.1YZ.0/24 (X, Y, Z from the camera serial) and serves
// gpControl on .51:8080 of that subnet. Only local interface addresses are
// inspected; nothing is sent on the network.
func DiscoverUSBHosts() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var addrs []net.Addr
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		a, err := ifc.Addrs()
		if err == nil {
			addrs = append(addrs, a...)
		}
	}
	return usbHostsFromAddrs(addrs)
}

func usbHostsFromAddrs(addrs []net.Addr) []string {
	var hosts []string
	seen := map[string]bool{}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipn.IP.To4()
		if ip == nil {
			continue
		}
		if ones, bits := ipn.Mask.Size(); ones != 24 || bits != 32 {
			continue
		}
		if ip[0] != 172 || ip[1] < 20 || ip[1] > 29 || ip[2] < 100 || ip[3] == 51 {
			continue
		}
		h := fmt.Sprintf("%d.%d.%d.51:8080", ip[0], ip[1], ip[2])
		if !seen[h] {
			seen[h] = true
			hosts = append(hosts, h)
		}
	}
	return hosts
}
