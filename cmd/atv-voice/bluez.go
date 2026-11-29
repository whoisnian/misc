//go:build linux

package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/godbus/dbus/v5"
)

const (
	bluezService = "org.bluez"
	ifaceDevice  = "org.bluez.Device1"
	ifaceGattSvc = "org.bluez.GattService1"
	ifaceGattChr = "org.bluez.GattCharacteristic1"
	ifaceProps   = "org.freedesktop.DBus.Properties"
)

type managedObjects map[dbus.ObjectPath]map[string]map[string]dbus.Variant

// remote is a paired voice remote exposing the ATVV service, driven through BlueZ's GATT API.
type remote struct {
	conn        *dbus.Conn
	dev         dbus.ObjectPath
	addr, name  string
	tx, rx, ctl dbus.ObjectPath
}

func managed(conn *dbus.Conn) (managedObjects, error) {
	var objs managedObjects
	err := conn.Object(bluezService, "/").Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objs)
	if err != nil {
		return nil, fmt.Errorf("list BlueZ objects: %w", err)
	}
	return objs, nil
}

func variantString(props map[string]dbus.Variant, key string) string {
	s, _ := props[key].Value().(string)
	return s
}

func variantBool(props map[string]dbus.Variant, key string) bool {
	b, _ := props[key].Value().(bool)
	return b
}

// findRemote picks the device with the given address, or else the first known device exposing ATVV.
// BlueZ only lists GATT services of a device it has resolved once, which pairing already did.
func findRemote(conn *dbus.Conn, want string) (*remote, error) {
	objs, err := managed(conn)
	if err != nil {
		return nil, err
	}
	want = strings.ToUpper(want)
	var found []*remote
	for _, ifaces := range objs {
		svc, ok := ifaces[ifaceGattSvc]
		if !ok || !strings.EqualFold(variantString(svc, "UUID"), uuidATVV) {
			continue
		}
		dev, _ := svc["Device"].Value().(dbus.ObjectPath)
		props := objs[dev][ifaceDevice]
		r := &remote{conn: conn, dev: dev, addr: variantString(props, "Address"), name: variantString(props, "Alias")}
		if r.addr == want {
			return r, nil
		}
		found = append(found, r)
	}
	addrs := make([]string, len(found))
	for i, r := range found {
		addrs[i] = r.addr
	}
	switch {
	case len(found) == 0:
		return nil, errors.New("no paired Bluetooth device exposes the Android TV voice service, pair the remote first")
	case want != "":
		return nil, fmt.Errorf("no voice remote %s, found: %s", want, strings.Join(addrs, ", "))
	case len(found) > 1:
		return nil, fmt.Errorf("several voice remotes found (%s), pick one with -device", strings.Join(addrs, ", "))
	}
	return found[0], nil
}

// ready reports whether the remote is connected and its GATT characteristics are usable.
func (r *remote) ready() (bool, error) {
	objs, err := managed(r.conn)
	if err != nil {
		return false, err
	}
	props := objs[r.dev][ifaceDevice]
	if !variantBool(props, "Connected") || !variantBool(props, "ServicesResolved") {
		return false, nil
	}
	r.tx, r.rx, r.ctl = "", "", ""
	prefix := string(r.dev) + "/"
	for path, ifaces := range objs {
		chr, ok := ifaces[ifaceGattChr]
		if !ok || !strings.HasPrefix(string(path), prefix) {
			continue
		}
		switch strings.ToLower(variantString(chr, "UUID")) {
		case uuidATVVTx:
			r.tx = path
		case uuidATVVRx:
			r.rx = path
		case uuidATVVCtl:
			r.ctl = path
		}
	}
	if r.tx == "" || r.rx == "" || r.ctl == "" {
		return false, errors.New("the remote is connected but its voice service is incomplete")
	}
	return true, nil
}

// subscribe routes property changes of the device and its characteristics to ch.
func (r *remote) subscribe(ch chan *dbus.Signal) error {
	if err := r.conn.AddMatchSignal(
		dbus.WithMatchSender(bluezService),
		dbus.WithMatchInterface(ifaceProps),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchPathNamespace(r.dev),
	); err != nil {
		return fmt.Errorf("watch %s: %w", r.dev, err)
	}
	r.conn.Signal(ch)
	return nil
}

// start enables notifications and negotiates capabilities; the answer arrives on the control channel.
func (r *remote) start() error {
	for _, p := range []dbus.ObjectPath{r.rx, r.ctl} {
		if err := r.conn.Object(bluezService, p).Call(ifaceGattChr+".StartNotify", 0).Err; err != nil {
			return fmt.Errorf("enable notifications on %s: %w", p, err)
		}
	}
	return r.write(cmdGetCaps)
}

func (r *remote) write(b []byte) error {
	opts := map[string]dbus.Variant{"type": dbus.MakeVariant("request")}
	if err := r.conn.Object(bluezService, r.tx).Call(ifaceGattChr+".WriteValue", 0, b, opts).Err; err != nil {
		return fmt.Errorf("write % x: %w", b, err)
	}
	return nil
}

// valueChange extracts a characteristic value or device property change from a PropertiesChanged signal.
func valueChange(sig *dbus.Signal) (iface string, props map[string]dbus.Variant, ok bool) {
	if sig.Name != ifaceProps+".PropertiesChanged" || len(sig.Body) < 2 {
		return "", nil, false
	}
	iface, _ = sig.Body[0].(string)
	props, ok = sig.Body[1].(map[string]dbus.Variant)
	return iface, props, ok
}
