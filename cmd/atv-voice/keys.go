//go:build linux

package main

import (
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// remoteButtons maps button names to the evdev codes the kernel reports for them (G9N9N, HID report 2).
var remoteButtons = map[string]uint16{
	"up":         103, // KEY_UP, consumer 0x42
	"down":       108, // KEY_DOWN, 0x43
	"left":       105, // KEY_LEFT, 0x44
	"right":      106, // KEY_RIGHT, 0x45
	"ok":         353, // KEY_SELECT, 0x41
	"back":       158, // KEY_BACK, 0x224
	"home":       172, // KEY_HOMEPAGE, 0x223
	"mute":       113, // KEY_MUTE, 0xe2
	"volumeup":   115, // KEY_VOLUMEUP, 0xe9
	"volumedown": 114, // KEY_VOLUMEDOWN, 0xea
	"youtube":    588, // KEY_CAMERA_ACCESS_DISABLE, 0x77
	"netflix":    589, // KEY_CAMERA_ACCESS_TOGGLE, 0x78
	"power":      152, // KEY_COFFEE, 0x19e
	"input":      426, // KEY_DATABASE, 0x189
}

// longPress is how long a button with a long-press action must be held, as in remote-buddy.
const longPress = 550 * time.Millisecond

// defaultKeymap applies before -keys, which only needs to list the buttons it changes.
const defaultKeymap = "up=up,up.long=repeat,down=down,down.long=repeat," +
	"left=left,left.long=repeat,right=right,right.long=repeat," +
	"ok=enter,ok.long=ctrl+enter,back=esc," +
	"home=exec:qdbus6 org.kde.kglobalaccel /component/kwin org.kde.kglobalaccel.Component.invokeShortcut Overview," +
	"mute=enter,volumeup=volumeup,volumeup.long=repeat,volumedown=volumedown,volumedown.long=repeat," +
	"youtube=f5,netflix=alt+f4,power=backspace,power.long=repeat,input=playpause"

// keyCodes are the key names usable as targets, besides plain evdev codes.
var keyCodes = map[string]uint16{
	"esc": 1, "1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10, "0": 11,
	"minus": 12, "equal": 13, "backspace": 14, "tab": 15,
	"q": 16, "w": 17, "e": 18, "r": 19, "t": 20, "y": 21, "u": 22, "i": 23, "o": 24, "p": 25,
	"leftbrace": 26, "rightbrace": 27, "enter": 28, "ctrl": 29,
	"a": 30, "s": 31, "d": 32, "f": 33, "g": 34, "h": 35, "j": 36, "k": 37, "l": 38,
	"semicolon": 39, "apostrophe": 40, "grave": 41, "shift": 42, "backslash": 43,
	"z": 44, "x": 45, "c": 46, "v": 47, "b": 48, "n": 49, "m": 50,
	"comma": 51, "dot": 52, "slash": 53, "rightshift": 54, "alt": 56, "space": 57, "capslock": 58,
	"f1": 59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64, "f7": 65, "f8": 66, "f9": 67, "f10": 68,
	"f11": 87, "f12": 88, "rightctrl": 97, "print": 99, "rightalt": 100,
	"home": 102, "up": 103, "pageup": 104, "left": 105, "right": 106, "end": 107, "down": 108,
	"pagedown": 109, "insert": 110, "delete": 111, "mute": 113, "volumedown": 114, "volumeup": 115,
	"pause": 119, "meta": 125, "rightmeta": 126, "menu": 139,
	"screenlock": 152, "browserback": 158, "browserforward": 159,
	"nextsong": 163, "playpause": 164, "previoussong": 165, "stopcd": 166,
	"homepage": 172, "refresh": 173,
}

// keyAction presses a key combination or runs a command.
type keyAction struct {
	keys []uint16 // modifiers first, pressed in order and released in reverse
	cmd  []string
	spec string
}

// buttonMap is what one remote button does, like the single click and long press columns of
// remote-buddy: without a long-press action the tap fires as soon as the button goes down.
type buttonMap struct {
	tap    *keyAction // nil: nothing
	long   *keyAction // nil: no long-press action
	repeat bool       // long press keeps the tap keys down, so the compositor repeats them
}

type keymap map[uint16]*buttonMap

// parseKeymap applies "<button>=<action>" and "<button>.long=<action>" entries over m. An action is
// a key name or evdev code, keys joined with "+" (e.g. "alt+f4"), "exec:<command> <args...>" (split
// at spaces, no shell) or "none"; a long press may also be "repeat".
func parseKeymap(m keymap, spec string) error {
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, act, ok := strings.Cut(entry, "=")
		name, act = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(act)
		name, long := strings.CutSuffix(name, ".long")
		code, known := remoteButtons[name]
		if !ok || !known {
			return fmt.Errorf("bad key mapping %q: want <button>[.long]=<action>, buttons: %s", entry, buttonList())
		}
		b := m[code]
		if b == nil {
			b = &buttonMap{}
			m[code] = b
		}
		if long && act == "repeat" {
			b.long, b.repeat = nil, true
			continue
		}
		a, err := parseAction(act)
		if err != nil {
			return fmt.Errorf("bad key mapping %q: %w", entry, err)
		}
		if long {
			b.long, b.repeat = a, false
		} else {
			b.tap = a
		}
	}
	for name, code := range remoteButtons {
		b := m[code]
		switch {
		case b == nil:
		case b.repeat && (b.tap == nil || b.tap.keys == nil):
			return fmt.Errorf("%s.long=repeat needs keys for %s, set %s.long=none", name, name, name)
		case b.tap == nil && b.long == nil && !b.repeat:
			delete(m, code)
		}
	}
	return nil
}

func parseAction(act string) (*keyAction, error) {
	a := &keyAction{spec: act}
	switch {
	case act == "none":
		return nil, nil
	case strings.HasPrefix(act, "exec:"):
		if a.cmd = strings.Fields(strings.TrimPrefix(act, "exec:")); len(a.cmd) == 0 {
			return nil, fmt.Errorf("empty command")
		}
		return a, nil
	}
	for _, k := range strings.Split(strings.ToLower(act), "+") {
		c, ok := keyCodes[k]
		if !ok {
			n, err := strconv.ParseUint(k, 10, 16)
			if err != nil || n == 0 || n >= 0x300 {
				return nil, fmt.Errorf("unknown key %q", k)
			}
			c = uint16(n)
		}
		a.keys = append(a.keys, c)
	}
	return a, nil
}

func buttonList() string {
	names := make([]string, 0, len(remoteButtons))
	for n := range remoteButtons {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

// keyEmitter is the virtual keyboard the mapped keys go to.
type keyEmitter interface {
	key(code uint16, down bool) error
}

// keyMapper turns remote button presses into actions. Kernel autorepeat (value 2) is dropped:
// Wayland compositors repeat held keys themselves, with the desktop's repeat settings.
type keyMapper struct {
	mu      sync.Mutex
	m       keymap
	out     keyEmitter
	run     func(cmd []string)
	after   func(d time.Duration, f func()) (cancel func())
	held    map[uint16]*keyAction // button → tap keys kept down for repeat
	pending map[uint16]*pendingPress
}

// pendingPress is a press of a button with a long-press action, until it is released or long enough.
type pendingPress struct {
	cancel func()
}

func newKeyMapper(m keymap, out keyEmitter) *keyMapper {
	return &keyMapper{
		m:   m,
		out: out,
		run: runDetached,
		after: func(d time.Duration, f func()) func() {
			t := time.AfterFunc(d, f)
			return func() { t.Stop() }
		},
		held:    map[uint16]*keyAction{},
		pending: map[uint16]*pendingPress{},
	}
}

func (k *keyMapper) event(code uint16, value int32) {
	k.mu.Lock()
	defer k.mu.Unlock()
	b, ok := k.m[code]
	if !ok {
		LOG.Debugf(bg, "unmapped key %d", code)
		return
	}
	switch value {
	case 1:
		if _, ok := k.held[code]; ok {
			return
		}
		if _, ok := k.pending[code]; ok {
			return
		}
		switch {
		case b.repeat:
			LOG.Debugf(bg, "key %d → %s, held", code, b.tap.spec)
			for _, c := range b.tap.keys {
				k.emit(c, true)
			}
			k.held[code] = b.tap
		case b.long != nil:
			p := &pendingPress{}
			p.cancel = k.after(longPress, func() {
				k.mu.Lock()
				defer k.mu.Unlock()
				if k.pending[code] != p {
					return // released, or a newer press, while this timer was firing
				}
				delete(k.pending, code)
				LOG.Debugf(bg, "key %d long press", code)
				k.fire(b.long)
			})
			k.pending[code] = p
		default:
			LOG.Debugf(bg, "key %d", code)
			k.fire(b.tap)
		}
	case 0:
		if a, ok := k.held[code]; ok {
			k.release(a)
			delete(k.held, code)
		}
		if p, ok := k.pending[code]; ok {
			p.cancel()
			delete(k.pending, code)
			k.fire(b.tap)
		}
	}
}

// fire performs a whole action at once: a command, or its keys pressed and released.
func (k *keyMapper) fire(a *keyAction) {
	if a == nil {
		return
	}
	LOG.Debugf(bg, "→ %s", a.spec)
	if a.cmd != nil {
		k.run(a.cmd)
		return
	}
	for _, c := range a.keys {
		k.emit(c, true)
	}
	k.release(a)
}

func (k *keyMapper) release(a *keyAction) {
	for i := len(a.keys) - 1; i >= 0; i-- {
		k.emit(a.keys[i], false)
	}
}

// releaseAll lifts every key still down and forgets undecided presses, when the remote goes away.
func (k *keyMapper) releaseAll() {
	k.mu.Lock()
	defer k.mu.Unlock()
	for code, a := range k.held {
		k.release(a)
		delete(k.held, code)
	}
	for code, p := range k.pending {
		p.cancel()
		delete(k.pending, code)
	}
}

func (k *keyMapper) emit(code uint16, down bool) {
	if err := k.out.key(code, down); err != nil {
		LOG.Warnf(bg, "virtual keyboard: %v", err)
	}
}

// targetKeys lists every key the virtual keyboard may send.
func targetKeys(m keymap) []uint16 {
	var keys []uint16
	for _, b := range m {
		for _, a := range []*keyAction{b.tap, b.long} {
			if a != nil {
				keys = append(keys, a.keys...)
			}
		}
	}
	return keys
}

func runDetached(cmd []string) {
	c := exec.Command(cmd[0], cmd[1:]...)
	if err := c.Start(); err != nil {
		LOG.Warnf(bg, "run %s: %v", strings.Join(cmd, " "), err)
		return
	}
	go c.Wait()
}
