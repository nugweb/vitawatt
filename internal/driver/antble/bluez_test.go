package antble

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeChar struct {
	uuid  string
	flags []string
}

type fakeBlueZ struct {
	mu                sync.Mutex
	address           string
	devicePath        dbus.ObjectPath
	connected         bool
	servicesResolv    bool
	connectErr        error
	connectAfterError bool
	notifyErr         error
	matchErr          error
	falseResolveReads int

	connects     int
	disconnects  int
	notifyStarts int
	notifyStops  int
	writes       int
	matches      int
	startPaths   []dbus.ObjectPath
	writePaths   []dbus.ObjectPath
	chars        []fakeChar
	signals      []chan<- *dbus.Signal
}

func newFakeBlueZ() *fakeBlueZ {
	return &fakeBlueZ{
		address:        "AA:BB",
		devicePath:     "/org/bluez/hci0/dev_AA_BB",
		servicesResolv: true,
		chars: []fakeChar{{
			uuid:  antCharID,
			flags: []string{"read", "write-without-response", "write", "notify"},
		}},
	}
}

func (f *fakeBlueZ) servicePath() dbus.ObjectPath {
	return f.devicePath + "/service000c"
}

func (f *fakeBlueZ) charPath(i int) dbus.ObjectPath {
	return f.servicePath() + dbus.ObjectPath(fmt.Sprintf("/char%04x", 0x0d+i*3))
}

func (f *fakeBlueZ) managedObjects() map[dbus.ObjectPath]map[string]map[string]dbus.Variant {
	svc := f.servicePath()
	objs := map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		f.devicePath: {
			deviceIface: {
				"Address":          dbus.MakeVariant(f.address),
				"Connected":        dbus.MakeVariant(f.connected),
				"ServicesResolved": dbus.MakeVariant(f.servicesResolv),
			},
		},
		svc: {
			svcIface: {
				"UUID":   dbus.MakeVariant(antServiceID),
				"Device": dbus.MakeVariant(f.devicePath),
			},
		},
	}
	for i, c := range f.chars {
		p := f.charPath(i)
		objs[p] = map[string]map[string]dbus.Variant{
			charIface: {
				"UUID":    dbus.MakeVariant(c.uuid),
				"Service": dbus.MakeVariant(svc),
				"Flags":   dbus.MakeVariant(c.flags),
			},
		}
	}
	return objs
}

func (f *fakeBlueZ) Object(_ string, path dbus.ObjectPath) dbus.BusObject {
	return &fakeBusObject{bus: f, path: path}
}

func (f *fakeBlueZ) Signal(ch chan<- *dbus.Signal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, ch)
}

func (f *fakeBlueZ) RemoveSignal(ch chan<- *dbus.Signal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, s := range f.signals {
		if s == ch {
			f.signals = append(f.signals[:i], f.signals[i+1:]...)
			return
		}
	}
}

func (f *fakeBlueZ) AddMatchSignal(...dbus.MatchOption) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.matchErr != nil {
		return f.matchErr
	}
	f.matches++
	return nil
}

func (f *fakeBlueZ) RemoveMatchSignal(...dbus.MatchOption) error { return nil }

type fakeBusObject struct {
	bus  *fakeBlueZ
	path dbus.ObjectPath
}

func (o *fakeBusObject) Call(method string, _ dbus.Flags, args ...any) *dbus.Call {
	return o.call(method, args...)
}

func (o *fakeBusObject) CallWithContext(_ context.Context, method string, _ dbus.Flags, args ...any) *dbus.Call {
	return o.call(method, args...)
}

func (o *fakeBusObject) Go(string, dbus.Flags, chan *dbus.Call, ...any) *dbus.Call {
	return &dbus.Call{Err: errors.New("fake dbus: Go not implemented")}
}

func (o *fakeBusObject) GoWithContext(context.Context, string, dbus.Flags, chan *dbus.Call, ...any) *dbus.Call {
	return &dbus.Call{Err: errors.New("fake dbus: Go not implemented")}
}

func (o *fakeBusObject) AddMatchSignal(string, string, ...dbus.MatchOption) *dbus.Call {
	return &dbus.Call{}
}

func (o *fakeBusObject) RemoveMatchSignal(string, string, ...dbus.MatchOption) *dbus.Call {
	return &dbus.Call{}
}

func (o *fakeBusObject) GetProperty(string) (dbus.Variant, error) {
	return dbus.Variant{}, errors.New("fake dbus: GetProperty not implemented")
}

func (o *fakeBusObject) StoreProperty(string, any) error {
	return errors.New("fake dbus: StoreProperty not implemented")
}

func (o *fakeBusObject) SetProperty(string, any) error {
	return errors.New("fake dbus: SetProperty not implemented")
}

func (o *fakeBusObject) Destination() string   { return bluezName }
func (o *fakeBusObject) Path() dbus.ObjectPath { return o.path }

func (o *fakeBusObject) call(method string, args ...any) *dbus.Call {
	f := o.bus
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case o.path == "/" && method == objManager+".GetManagedObjects":
		return &dbus.Call{Body: []any{f.managedObjects()}}
	case method == propsIface+".Get":
		iface, _ := args[0].(string)
		name, _ := args[1].(string)
		if iface == deviceIface {
			switch name {
			case "Connected":
				return &dbus.Call{Body: []any{dbus.MakeVariant(f.connected)}}
			case "ServicesResolved":
				if f.falseResolveReads > 0 {
					f.falseResolveReads--
					return &dbus.Call{Body: []any{dbus.MakeVariant(false)}}
				}
				return &dbus.Call{Body: []any{dbus.MakeVariant(f.servicesResolv)}}
			}
		}
		return &dbus.Call{Err: fmt.Errorf("fake dbus: unknown property %s %s", iface, name)}
	case o.path == f.devicePath && strings.HasSuffix(method, ".Connect"):
		f.connects++
		if f.connectErr != nil {
			if f.connectAfterError {
				f.connected = true
			}
			return &dbus.Call{Err: f.connectErr}
		}
		f.connected = true
		return &dbus.Call{}
	case o.path == f.devicePath && strings.HasSuffix(method, ".Disconnect"):
		f.disconnects++
		f.connected = false
		f.servicesResolv = false
		return &dbus.Call{}
	case strings.HasSuffix(method, ".StartNotify"):
		if f.notifyErr != nil {
			return &dbus.Call{Err: f.notifyErr}
		}
		f.notifyStarts++
		f.startPaths = append(f.startPaths, o.path)
		return &dbus.Call{}
	case strings.HasSuffix(method, ".StopNotify"):
		f.notifyStops++
		return &dbus.Call{}
	case strings.HasSuffix(method, ".WriteValue"):
		f.writes++
		f.writePaths = append(f.writePaths, o.path)
		return &dbus.Call{}
	}
	return &dbus.Call{Err: fmt.Errorf("fake dbus: unexpected call %s %s", o.path, method)}
}

func TestBlueZReusesExistingConnectionAndLeavesItOpenOnClose(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = true
	fake.servicesResolv = true
	b := &BlueZ{conn: fake}
	tr, err := b.Connect(context.Background(), "AA:BB")
	if err != nil {
		t.Fatalf("Connect on an already connected device: %v", err)
	}
	if fake.connects != 0 {
		t.Errorf("Device1.Connect calls = %d, want 0 when the device is already connected", fake.connects)
	}
	if fake.notifyStarts != 1 {
		t.Errorf("StartNotify calls = %d, want 1", fake.notifyStarts)
	}
	if err := tr.Write(context.Background(), StatusRequest); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if fake.writes != 1 {
		t.Errorf("WriteValue calls = %d, want 1", fake.writes)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if fake.disconnects != 0 || !fake.connected {
		t.Errorf("closing a reused transport must not disconnect the shared link (disconnects=%d connected=%v)", fake.disconnects, fake.connected)
	}
	if fake.notifyStops != 1 {
		t.Errorf("StopNotify calls = %d, want 1", fake.notifyStops)
	}
}

func TestBlueZConnectsAndDisconnectsOwnedConnection(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = false
	b := &BlueZ{conn: fake}
	tr, err := b.Connect(context.Background(), "AA:BB")
	if err != nil {
		t.Fatal(err)
	}
	if fake.connects != 1 || !fake.connected {
		t.Errorf("Connect must open the link once (calls=%d connected=%v)", fake.connects, fake.connected)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if fake.disconnects != 1 || fake.connected {
		t.Errorf("Close must disconnect a link the driver opened (disconnects=%d connected=%v)", fake.disconnects, fake.connected)
	}
}

func TestBlueZReportsInUseOnlyWhenConnectFails(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = false
	fake.connectErr = errors.New("org.bluez.Error.Failed: device is already connected to another central")
	b := &BlueZ{conn: fake}
	_, err := b.Connect(context.Background(), "AA:BB")
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("Connect error = %v, want ErrInUse", err)
	}
	if fake.connects != 1 {
		t.Errorf("Device1.Connect calls = %d, want 1", fake.connects)
	}
}

func TestBlueZReusesConnectionWhenConnectRacesWithAnotherClient(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = false
	fake.connectAfterError = true
	fake.connectErr = errors.New("org.bluez.Error.AlreadyExists: Already Connected")
	b := &BlueZ{conn: fake}
	tr, err := b.Connect(context.Background(), "AA:BB")
	if err != nil {
		t.Fatalf("Connect should reuse the link another client opened during the race: %v", err)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if fake.disconnects != 0 || !fake.connected {
		t.Errorf("race-reused link must not be disconnected on Close (disconnects=%d connected=%v)", fake.disconnects, fake.connected)
	}
}

func TestBlueZDoesNotDisconnectReusedLinkOnNotifyFailure(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = true
	fake.notifyErr = errors.New("notifications refused")
	b := &BlueZ{conn: fake}
	if _, err := b.Connect(context.Background(), "AA:BB"); err == nil {
		t.Fatal("Connect should fail when notifications cannot start")
	}
	if fake.disconnects != 0 || !fake.connected {
		t.Errorf("reused link must stay connected after a setup failure (disconnects=%d connected=%v)", fake.disconnects, fake.connected)
	}
}

func TestBlueZDoesDisconnectOwnedLinkOnNotifyFailure(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = false
	fake.notifyErr = errors.New("notifications refused")
	b := &BlueZ{conn: fake}
	if _, err := b.Connect(context.Background(), "AA:BB"); err == nil {
		t.Fatal("Connect should fail when notifications cannot start")
	}
	if fake.disconnects != 1 || fake.connected {
		t.Errorf("owned link must be disconnected after a setup failure (disconnects=%d connected=%v)", fake.disconnects, fake.connected)
	}
}

func TestBlueZFallsBackToCharacteristicsChosenByFlags(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = true
	fake.chars = []fakeChar{
		{uuid: "0000fff1-0000-1000-8000-00805f9b34fb", flags: []string{"write"}},
		{uuid: "0000fff2-0000-1000-8000-00805f9b34fb", flags: []string{"write-without-response", "notify"}},
	}
	b := &BlueZ{conn: fake}
	tr, err := b.Connect(context.Background(), "AA:BB")
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.startPaths) != 1 || fake.startPaths[0] != fake.charPath(1) {
		t.Errorf("StartNotify paths = %v, want %s", fake.startPaths, fake.charPath(1))
	}
	if err := tr.Write(context.Background(), StatusRequest); err != nil {
		t.Fatal(err)
	}
	if len(fake.writePaths) != 1 || fake.writePaths[0] != fake.charPath(1) {
		t.Errorf("WriteValue paths = %v, want %s", fake.writePaths, fake.charPath(1))
	}
}

func TestBlueZWaitsForServicesWhenReused(t *testing.T) {
	fake := newFakeBlueZ()
	fake.connected = true
	fake.servicesResolv = true
	fake.falseResolveReads = 1 // first ServicesResolved read reports false
	b := &BlueZ{conn: fake}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := b.Connect(ctx, "AA:BB"); err != nil {
		t.Fatalf("Connect should wait for services to resolve: %v", err)
	}
	if fake.connects != 0 {
		t.Errorf("Device1.Connect calls = %d, want 0", fake.connects)
	}
}
