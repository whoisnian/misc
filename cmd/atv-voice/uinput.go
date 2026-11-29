//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	evSyn        = 0
	evKey        = 1
	synReport    = 0
	keyUp        = 103        // KEY_UP, used to tell the remote's keyboard device from its mouse
	eviocgrab    = 0x40044590 // _IOW('E', 0x90, int)
	uiSetEvbit   = 0x40045564 // _IOW('U', 100, int)
	uiSetKeybit  = 0x40045565 // _IOW('U', 101, int)
	uiDevSetup   = 0x405c5503 // _IOW('U', 3, struct uinput_setup)
	uiDevCreate  = 0x5501     // _IO('U', 1)
	uiDevDestroy = 0x5502     // _IO('U', 2)
)

// struct input_event: struct timeval + __u16 type + __u16 code + __s32 value
var eventSize = int(unsafe.Sizeof(unix.Timeval{})) + 8

// uinputKeyboard is the virtual keyboard that sends the mapped keys.
type uinputKeyboard struct {
	fd int
}

func newUinputKeyboard(name string, keys []uint16) (*uinputKeyboard, error) {
	fd, err := unix.Open("/dev/uinput", unix.O_WRONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/uinput: %w", err)
	}
	u := &uinputKeyboard{fd: fd}
	fail := func(what string, err error) (*uinputKeyboard, error) {
		unix.Close(fd)
		return nil, fmt.Errorf("uinput %s: %w", what, err)
	}
	if err := unix.IoctlSetInt(fd, uiSetEvbit, evKey); err != nil {
		return fail("UI_SET_EVBIT", err)
	}
	for _, k := range keys {
		if err := unix.IoctlSetInt(fd, uiSetKeybit, int(k)); err != nil {
			return fail("UI_SET_KEYBIT", err)
		}
	}
	// struct uinput_setup: struct input_id {bustype, vendor, product, version} + name[80] + ff_effects_max
	var setup [92]byte
	binary.LittleEndian.PutUint16(setup[0:], 0x06) // BUS_VIRTUAL
	copy(setup[8:87], name)
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uiDevSetup, uintptr(unsafe.Pointer(&setup[0]))); e != 0 {
		return fail("UI_DEV_SETUP", e)
	}
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uiDevCreate, 0); e != 0 {
		return fail("UI_DEV_CREATE", e)
	}
	return u, nil
}

func (u *uinputKeyboard) write(typ, code uint16, value int32) error {
	buf := make([]byte, eventSize)
	off := eventSize - 8
	binary.NativeEndian.PutUint16(buf[off:], typ)
	binary.NativeEndian.PutUint16(buf[off+2:], code)
	binary.NativeEndian.PutUint32(buf[off+4:], uint32(value))
	_, err := unix.Write(u.fd, buf)
	return err
}

func (u *uinputKeyboard) key(code uint16, down bool) error {
	v := int32(0)
	if down {
		v = 1
	}
	if err := u.write(evKey, code, v); err != nil {
		return err
	}
	return u.write(evSyn, synReport, 0)
}

func (u *uinputKeyboard) Close() {
	unix.Syscall(unix.SYS_IOCTL, uintptr(u.fd), uiDevDestroy, 0)
	unix.Close(u.fd)
}

// findRemoteKeyboard returns the evdev node of the remote's keyboard, matched by Bluetooth address.
func findRemoteKeyboard(addr string) (string, error) {
	nodes, err := filepath.Glob("/sys/class/input/event*")
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		uniq, err := os.ReadFile(filepath.Join(n, "device/uniq"))
		if err != nil || !strings.EqualFold(strings.TrimSpace(string(uniq)), addr) {
			continue
		}
		caps, err := os.ReadFile(filepath.Join(n, "device/capabilities/key"))
		if err == nil && hasBit(string(caps), keyUp) {
			return "/dev/input/" + filepath.Base(n), nil
		}
	}
	return "", errors.New("not found")
}

// hasBit tests a sysfs capability bitmap: hex longs, most significant first.
func hasBit(bitmap string, bit int) bool {
	words := strings.Fields(bitmap)
	i := len(words) - 1 - bit/64
	if i < 0 {
		return false
	}
	w, err := strconv.ParseUint(words[i], 16, 64)
	return err == nil && w>>(bit%64)&1 != 0
}

// grabKeys keeps the remote's keyboard grabbed whenever it exists and feeds its keys to the mapper,
// so the desktop only sees the mapped virtual keyboard. It runs until done is closed.
func grabKeys(addr string, km *keyMapper, done <-chan struct{}) {
	logged := false
	for {
		path, err := findRemoteKeyboard(addr)
		if err == nil {
			err = readGrabbed(path, km, done)
			km.releaseAll()
			logged = false
		}
		if err != nil && !logged {
			LOG.Debugf(bg, "remote keyboard %s: %v, retrying", addr, err)
			logged = true
		}
		select {
		case <-done:
			return
		case <-time.After(time.Second):
		}
	}
}

func readGrabbed(path string, km *keyMapper, done <-chan struct{}) error {
	// O_NONBLOCK lets os.NewFile register the fd with the runtime poller, so Close() unblocks Read()
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if err := unix.IoctlSetInt(fd, eviocgrab, 1); err != nil {
		return fmt.Errorf("EVIOCGRAB %s: %w", path, err)
	}
	LOG.Infof(bg, "remote keys grabbed (%s)", path)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-done:
			f.Close()
		case <-stop:
		}
	}()
	buf := make([]byte, eventSize*64)
	off := eventSize - 8
	for {
		n, err := f.Read(buf)
		if err != nil {
			select {
			case <-done:
			default:
				LOG.Infof(bg, "remote keys released: %v", err)
			}
			return nil
		}
		for i := 0; i+eventSize <= n; i += eventSize {
			e := buf[i+off:]
			if binary.NativeEndian.Uint16(e) == evKey {
				km.event(binary.NativeEndian.Uint16(e[2:]), int32(binary.NativeEndian.Uint32(e[4:])))
			}
		}
	}
}
