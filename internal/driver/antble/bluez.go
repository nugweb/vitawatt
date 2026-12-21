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
	svcIface      = "org.bluez.GattService1"
	propsIface    = "org.freedesktop.DBus.Properties"
	antServiceID  = "0000ffe0-0000-1000-8000-00805f9b34fb"
	antCharID     = "0000ffe1-0000-1000-8000-00805f9b34fb"
	gattWriteType = "command"

	serviceResolveTimeout = 10 * time.Second
	serviceResolvePoll    = 100 * time.Millisecond
)

// dbusBus is the subset of *dbus.Conn used by BlueZ. Tests substitute a fake.
type dbusBus interface {
	Object(dest string, path dbus.ObjectPath) dbus.BusObject
	Signal(ch chan<- *dbus.Signal)
	RemoveSignal(ch chan<- *dbus.Signal)
	AddMatchSignal(options ...dbus.MatchOption) error
	RemoveMatchSignal(options ...dbus.MatchOption) error
}

// BlueZ talks to bluetoothd over the system D-Bus socket. It never uses the
// privileged HCI raw socket.
type BlueZ struct {
	mu      sync.Mutex
	conn    dbusBus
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

func getProp(conn dbusBus, path dbus.ObjectPath, iface, name string) (dbus.Variant, error) {
	obj := conn.Object(bluezName, path)
	var v dbus.Variant
	err := obj.Call(propsIface+".Get", 0, iface, name).Store(&v)
	return v, err
}

func propBool(conn dbusBus, path dbus.ObjectPath, iface, name string) bool {
	v, err := getProp(conn, path, iface, name)
	if err != nil {
		return false
	}
	b, _ := v.Value().(bool)
	return b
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

// Connect opens the BLE GATT link (or reuses an existing BlueZ connection),
// enables notifications on the ANT notify characteristic, and returns a
// transport. A reused connection is left connected when the transport closes.
func (b *BlueZ) Connect(ctx context.Context, address string) (Transport, error) {
	if strings.TrimSpace(address) == "" {
		return nil, ErrNoAddress
	}
	path, err := b.devicePath(address)
	if err != nil {
		return nil, err
	}
	dev := b.conn.Object(bluezName, path)
	owned := false
	reused := false
	if propBool(b.conn, path, deviceIface, "Connected") {
		// Another BlueZ client (for example the vendor app) already owns the
		// link. All D-Bus clients on one adapter share that one GATT
		// connection, so reuse it instead of failing.
		if err := b.waitServicesResolved(ctx, path); err != nil {
			return nil, fmt.Errorf("ant-ble: wait for services on %s: %w", address, err)
		}
	} else {
		if err := dev.CallWithContext(ctx, deviceIface+".Connect", 0).Err; err != nil {
			// A concurrent client may have connected just before us. If the
			// link is now up, use it; otherwise surface a real failure.
			if propBool(b.conn, path, deviceIface, "Connected") {
				if werr := b.waitServicesResolved(ctx, path); werr == nil {
					reused = true
				}
			}
			if !reused {
				msg := strings.ToLower(err.Error())
				if strings.Contains(msg, "already") || strings.Contains(msg, "in progress") || strings.Contains(msg, "inprogress") {
					return nil, fmt.Errorf("%w: %w", ErrInUse, err)
				}
				if strings.Contains(msg, "does not exist") || strings.Contains(msg, "not found") {
					return nil, fmt.Errorf("%w: %s", ErrDeviceNotFound, address)
				}
				return nil, fmt.Errorf("ant-ble: connect %s: %w", address, err)
			}
		} else {
			owned = true
			if err := b.waitServicesResolved(ctx, path); err != nil {
				_ = dev.Call(deviceIface+".Disconnect", 0).Err
				return nil, fmt.Errorf("ant-ble: wait for services on %s: %w", address, err)
			}
			if !propBool(b.conn, path, deviceIface, "Connected") {
				return nil, fmt.Errorf("ant-ble: connect %s: device did not stay connected", address)
			}
		}
	}
	notifyPath, writePath, err := b.findCharacteristics(path)
	if err != nil {
		if owned {
			_ = dev.Call(deviceIface+".Disconnect", 0).Err
		}
		return nil, err
	}
	sigCh := make(chan *dbus.Signal, 128)
	b.conn.Signal(sigCh)
	matchErr := b.conn.AddMatchSignal(
		dbus.WithMatchObjectPath(notifyPath),
		dbus.WithMatchInterface(propsIface),
		dbus.WithMatchMember("PropertiesChanged"),
	)
	if matchErr != nil {
		b.conn.RemoveSignal(sigCh)
		if owned {
			_ = dev.Call(deviceIface+".Disconnect", 0).Err
		}
		return nil, fmt.Errorf("ant-ble: watch notifications: %w", matchErr)
	}
	notifyChar := b.conn.Object(bluezName, notifyPath)
	if err := notifyChar.Call(charIface+".StartNotify", 0).Err; err != nil {
		_ = b.conn.RemoveMatchSignal(dbus.WithMatchObjectPath(notifyPath), dbus.WithMatchInterface(propsIface), dbus.WithMatchMember("PropertiesChanged"))
		b.conn.RemoveSignal(sigCh)
		if owned {
			_ = dev.Call(deviceIface+".Disconnect", 0).Err
		}
		return nil, fmt.Errorf("ant-ble: enable notifications: %w", err)
	}
	t := &bluezTransport{
		bluez:          b,
		owned:          owned,
		devicePath:     path,
		notifyPath:     notifyPath,
		notifyChar:     notifyChar,
		char:           b.conn.Object(bluezName, writePath),
		sigCh:          sigCh,
		notifyCh:       make(chan []byte, 64),
		done:           make(chan struct{}),
		disconnectCall: dev,
	}
	go t.forward()
	return t, nil
}

func (b *BlueZ) waitServicesResolved(ctx context.Context, path dbus.ObjectPath) error {
	if propBool(b.conn, path, deviceIface, "ServicesResolved") {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, serviceResolveTimeout)
	defer cancel()
	tick := time.NewTicker(serviceResolvePoll)
	defer tick.Stop()
	for {
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-tick.C:
			if propBool(b.conn, path, deviceIface, "ServicesResolved") {
				return nil
			}
		}
	}
}

type antCharacteristic struct {
	path  dbus.ObjectPath
	uuid  string
	flags map[string]bool
}

// chooseCharacteristics picks the ANT notification and write characteristics
// from service 0xFFE0. It prefers the documented 0xFFE1 characteristic and
// otherwise derives the pair from the advertised GATT flags.
func chooseCharacteristics(chars []antCharacteristic) (notifyPath, writePath dbus.ObjectPath, err error) {
	has := func(c antCharacteristic, flag string) bool { return c.flags[flag] }
	canNotify := func(c antCharacteristic) bool { return has(c, "notify") }
	canWrite := func(c antCharacteristic) bool { return has(c, "write") || has(c, "write-without-response") }
	for _, c := range chars {
		if strings.EqualFold(c.uuid, antCharID) && canNotify(c) && canWrite(c) {
			return c.path, c.path, nil
		}
	}
	sort.Slice(chars, func(i, j int) bool {
		if chars[i].uuid != chars[j].uuid {
			return chars[i].uuid < chars[j].uuid
		}
		return chars[i].path < chars[j].path
	})
	for _, c := range chars {
		if canNotify(c) && canWrite(c) {
			return c.path, c.path, nil
		}
	}
	for _, c := range chars {
		if canWrite(c) {
			writePath = c.path
			break
		}
	}
	for _, c := range chars {
		if canNotify(c) {
			notifyPath = c.path
			break
		}
	}
	if notifyPath == "" || writePath == "" {
		return "", "", ErrNotANT
	}
	return notifyPath, writePath, nil
}

func (b *BlueZ) findCharacteristics(devicePath dbus.ObjectPath) (dbus.ObjectPath, dbus.ObjectPath, error) {
	objs, err := b.managed()
	if err != nil {
		return "", "", err
	}
	var chars []antCharacteristic
	for path, ifaces := range objs {
		props, ok := ifaces[charIface]
		if !ok {
			continue
		}
		svc, _ := props["Service"].Value().(dbus.ObjectPath)
		if svc == "" {
			continue
		}
		svcProps, ok := objs[svc][svcIface]
		if !ok {
			continue
		}
		if suuid, _ := svcProps["UUID"].Value().(string); !strings.EqualFold(suuid, antServiceID) {
			continue
		}
		// Ignore characteristics belonging to a different device on the same
		// adapter.
		if dev, _ := svcProps["Device"].Value().(dbus.ObjectPath); dev != "" && dev != devicePath {
			continue
		}
		uuid, _ := props["UUID"].Value().(string)
		rawFlags, _ := props["Flags"].Value().([]string)
		flags := make(map[string]bool, len(rawFlags))
		for _, f := range rawFlags {
			flags[f] = true
		}
		chars = append(chars, antCharacteristic{path: path, uuid: uuid, flags: flags})
	}
	return chooseCharacteristics(chars)
}

type bluezTransport struct {
	bluez          *BlueZ
	owned          bool
	devicePath     dbus.ObjectPath
	notifyPath     dbus.ObjectPath
	notifyChar     dbus.BusObject
	char           dbus.BusObject
	disconnectCall dbus.BusObject
	sigCh          chan *dbus.Signal
	notifyCh       chan []byte
	done           chan struct{}
	closeOnce      sync.Once
	mu             sync.Mutex
	closed         bool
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
			if sig == nil || sig.Path != t.notifyPath || len(sig.Body) < 2 {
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
		_ = t.notifyChar.Call(charIface+".StopNotify", 0).Err
		_ = t.bluez.conn.RemoveMatchSignal(
			dbus.WithMatchObjectPath(t.notifyPath),
			dbus.WithMatchInterface(propsIface),
			dbus.WithMatchMember("PropertiesChanged"),
		)
		t.bluez.conn.RemoveSignal(t.sigCh)
		close(t.done)
		if t.owned && t.disconnectCall != nil {
			_ = t.disconnectCall.Call(deviceIface+".Disconnect", 0).Err
		}
	})
	return nil
}
