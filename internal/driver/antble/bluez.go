package antble

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	bluezName     = "org.bluez"
	objManager    = "org.freedesktop.DBus.ObjectManager"
	deviceIface   = "org.bluez.Device1"
	adapterIface  = "org.bluez.Adapter1"
	charIface     = "org.bluez.GattCharacteristic1"
	propsIface    = "org.freedesktop.DBus.Properties"
	antServiceID  = "0000ffe0-0000-1000-8000-00805f9b34fb"
	antCharID     = "0000ffe1-0000-1000-8000-00805f9b34fb"
	gattWriteType = "command"
)

// BlueZ talks to bluetoothd over the system D-Bus socket. It never uses the
// privileged HCI raw socket.
type BlueZ struct {
	mu      sync.Mutex
	conn    *dbus.Conn
	adapter dbus.ObjectPath
}

// NewBlueZ connects to the system bus.
func NewBlueZ() (*BlueZ, error) {
	conn, err := dbus.SystemBus()
	if err != nil {
		return nil, fmt.Errorf("ant-ble: connect to system D-Bus: %w", err)
	}
	return &BlueZ{conn: conn}, nil
}

func (b *BlueZ) managed() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, error) {
	var objs map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	obj := b.conn.Object(bluezName, "/")
	if err := obj.Call(objManager+".GetManagedObjects", 0).Store(&objs); err != nil {
		return nil, fmt.Errorf("ant-ble: list BlueZ objects: %w", err)
	}
	return objs, nil
}

func (b *BlueZ) adapterPath() (dbus.ObjectPath, error) {
	b.mu.Lock()
	if b.adapter != "" {
		p := b.adapter
		b.mu.Unlock()
		return p, nil
	}
	b.mu.Unlock()
	objs, err := b.managed()
	if err != nil {
		return "", err
	}
	var found dbus.ObjectPath
	for path, ifaces := range objs {
		if _, ok := ifaces[adapterIface]; ok {
			if found == "" || string(path) < string(found) {
				found = path
			}
		}
	}
	if found == "" {
		return "", errors.New("ant-ble: no Bluetooth adapter found")
	}
	b.mu.Lock()
	b.adapter = found
	b.mu.Unlock()
	return found, nil
}

func (b *BlueZ) devicePath(address string) (dbus.ObjectPath, error) {
	objs, err := b.managed()
	if err != nil {
		return "", err
	}
	want := strings.ToUpper(strings.TrimSpace(address))
	for path, ifaces := range objs {
		props, ok := ifaces[deviceIface]
		if !ok {
			continue
		}
		addr, _ := props["Address"].Value().(string)
		if strings.EqualFold(addr, want) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w: %s", ErrDeviceNotFound, address)
}

func getProp(conn *dbus.Conn, path dbus.ObjectPath, iface, name string) (dbus.Variant, error) {
	obj := conn.Object(bluezName, path)
	var v dbus.Variant
	err := obj.Call(propsIface+".Get", 0, iface, name).Store(&v)
	return v, err
}

// Scan discovers nearby advertising BLE devices for timeout.
func (b *BlueZ) Scan(ctx context.Context, timeout time.Duration) ([]Device, error) {
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	adapter, err := b.adapterPath()
	if err != nil {
		return nil, err
	}
	adapterObj := b.conn.Object(bluezName, adapter)
	if err := adapterObj.Call(adapterIface+".StartDiscovery", 0).Err; err != nil {
		// Already discovering is fine.
		if !strings.Contains(strings.ToLower(err.Error()), "in progress") {
			return nil, fmt.Errorf("ant-ble: start discovery: %w", err)
		}
	}
	defer func() {
		_ = adapterObj.Call(adapterIface+".StopDiscovery", 0).Err
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	seen := map[string]Device{}
	collect := func() error {
		objs, err := b.managed()
		if err != nil {
			return err
		}
		for _, ifaces := range objs {
			props, ok := ifaces[deviceIface]
			if !ok {
				continue
			}
			rssiVar, hasRSSI := props["RSSI"]
			if !hasRSSI {
				continue
			}
			rssi, _ := rssiVar.Value().(int16)
			addr, _ := props["Address"].Value().(string)
			name, _ := props["Name"].Value().(string)
			if name == "" {
				name, _ = props["Alias"].Value().(string)
			}
			if addr == "" || name == "" {
				continue
			}
			seen[addr] = Device{Name: name, Address: addr, RSSI: int(rssi)}
		}
		return nil
	}
	if err := collect(); err != nil {
		return nil, err
	}
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return devicesSorted(seen), ctx.Err()
		case <-timer.C:
			return devicesSorted(seen), nil
		case <-tick.C:
			if err := collect(); err != nil {
				return nil, err
			}
		}
	}
}

func devicesSorted(seen map[string]Device) []Device {
	out := make([]Device, 0, len(seen))
	for _, d := range seen {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RSSI != out[j].RSSI {
			return out[i].RSSI > out[j].RSSI
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// Connect opens the BLE GATT link and enables notifications on 0xFFE1.
func (b *BlueZ) Connect(ctx context.Context, address string) (Transport, error) {
	if strings.TrimSpace(address) == "" {
		return nil, ErrNoAddress
	}
	path, err := b.devicePath(address)
	if err != nil {
		return nil, err
	}
	dev := b.conn.Object(bluezName, path)
	if v, err := getProp(b.conn, path, deviceIface, "Connected"); err == nil {
		if connected, _ := v.Value().(bool); connected {
			return nil, ErrInUse
		}
	}
	if err := dev.CallWithContext(ctx, deviceIface+".Connect", 0).Err; err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "already") || strings.Contains(msg, "in progress") || strings.Contains(msg, "inprogress") {
			return nil, fmt.Errorf("%w: %w", ErrInUse, err)
		}
		if strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found") {
			return nil, fmt.Errorf("%w: %s", ErrDeviceNotFound, address)
		}
		return nil, fmt.Errorf("ant-ble: connect %s: %w", address, err)
	}
	if v, err := getProp(b.conn, path, deviceIface, "Connected"); err == nil {
		if connected, _ := v.Value().(bool); !connected {
			return nil, fmt.Errorf("ant-ble: connect %s: device did not stay connected", address)
		}
	}

	charPath, err := b.findCharacteristic()
	if err != nil {
		_ = dev.Call(deviceIface+".Disconnect", 0).Err
		return nil, err
	}
	sigCh := make(chan *dbus.Signal, 128)
	b.conn.Signal(sigCh)
	matchErr := b.conn.AddMatchSignal(
		dbus.WithMatchObjectPath(charPath),
		dbus.WithMatchInterface(propsIface),
		dbus.WithMatchMember("PropertiesChanged"),
	)
	if matchErr != nil {
		b.conn.RemoveSignal(sigCh)
		_ = dev.Call(deviceIface+".Disconnect", 0).Err
		return nil, fmt.Errorf("ant-ble: watch notifications: %w", matchErr)
	}
	char := b.conn.Object(bluezName, charPath)
	if err := char.Call(charIface+".StartNotify", 0).Err; err != nil {
		_ = b.conn.RemoveMatchSignal(dbus.WithMatchObjectPath(charPath), dbus.WithMatchInterface(propsIface), dbus.WithMatchMember("PropertiesChanged"))
		b.conn.RemoveSignal(sigCh)
		_ = dev.Call(deviceIface+".Disconnect", 0).Err
		return nil, fmt.Errorf("ant-ble: enable notifications: %w", err)
	}
	t := &bluezTransport{
		bluez:      b,
		devicePath: path,
		charPath:   charPath,
		char:       char,
		sigCh:      sigCh,
		notifyCh:   make(chan []byte, 64),
		done:       make(chan struct{}),
	}
	go t.forward()
	return t, nil
}

func (b *BlueZ) findCharacteristic() (dbus.ObjectPath, error) {
	objs, err := b.managed()
	if err != nil {
		return "", err
	}
	for path, ifaces := range objs {
		props, ok := ifaces[charIface]
		if !ok {
			continue
		}
		uuid, _ := props["UUID"].Value().(string)
		if !strings.EqualFold(uuid, antCharID) {
			continue
		}
		svc, _ := props["Service"].Value().(dbus.ObjectPath)
		if svc == "" {
			continue
		}
		if svcProps, ok := objs[svc]["org.bluez.GattService1"]; ok {
			if suuid, _ := svcProps["UUID"].Value().(string); strings.EqualFold(suuid, antServiceID) {
				return path, nil
			}
		}
	}
	return "", ErrNotANT
}

type bluezTransport struct {
	bluez      *BlueZ
	devicePath dbus.ObjectPath
	charPath   dbus.ObjectPath
	char       dbus.BusObject
	sigCh      chan *dbus.Signal
	notifyCh   chan []byte
	done       chan struct{}
	closeOnce  sync.Once
	mu         sync.Mutex
	closed     bool
}

func (t *bluezTransport) forward() {
	for {
		select {
		case <-t.done:
			return
		case sig, ok := <-t.sigCh:
			if !ok {
				return
			}
			if sig == nil || sig.Path != t.charPath || len(sig.Body) < 2 {
				continue
			}
			iface, _ := sig.Body[0].(string)
			if iface != charIface {
				continue
			}
			changed, _ := sig.Body[1].(map[string]dbus.Variant)
			v, ok := changed["Value"]
			if !ok {
				continue
			}
			raw, ok := v.Value().([]byte)
			if !ok || len(raw) == 0 {
				continue
			}
			chunk := append([]byte(nil), raw...)
			select {
			case t.notifyCh <- chunk:
			case <-t.done:
				return
			}
		}
	}
}

func (t *bluezTransport) Write(ctx context.Context, data []byte) error {
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return errors.New("ant-ble: transport closed")
	}
	opts := map[string]dbus.Variant{"type": dbus.MakeVariant(gattWriteType)}
	// BLE writes are tiny request frames (10 bytes), but chunk at 20 bytes so
	// they fit any negotiated MTU.
	for start := 0; start < len(data); start += 20 {
		end := start + 20
		if end > len(data) {
			end = len(data)
		}
		if err := t.char.CallWithContext(ctx, charIface+".WriteValue", 0, data[start:end], opts).Err; err != nil {
			return err
		}
	}
	return nil
}

func (t *bluezTransport) Notifications() <-chan []byte { return t.notifyCh }

func (t *bluezTransport) Close() error {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		t.mu.Unlock()
		_ = t.char.Call(charIface+".StopNotify", 0).Err
		_ = t.bluez.conn.RemoveMatchSignal(
			dbus.WithMatchObjectPath(t.charPath),
			dbus.WithMatchInterface(propsIface),
			dbus.WithMatchMember("PropertiesChanged"),
		)
		t.bluez.conn.RemoveSignal(t.sigCh)
		close(t.done)
		dev := t.bluez.conn.Object(bluezName, t.devicePath)
		_ = dev.Call(deviceIface+".Disconnect", 0).Err
	})
	return nil
}
