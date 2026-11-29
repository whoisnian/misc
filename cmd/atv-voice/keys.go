//go:build linux

package main

import (
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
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

// defaultKeymap applies before -keys, which only needs to list the buttons it changes.
const defaultKeymap = "up=up,down=down,left=left,right=right,ok=enter,back=esc," +
	"home=exec:xdg-open https://www.google.com,mute=enter,volumeup=volumeup,volumedown=volumedown," +
	"youtube=f5,netflix=alt+f4,power=exec:loginctl lock-session,input=playpause"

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

// keyAction is what one remote button does: press a key combination, run a command, or nothing.
type keyAction struct {
	keys []uint16 // modifiers first, pressed in order and released in reverse
	cmd  []string
	spec string
}

// parseKeymap applies "button=action,..." entries over m. An action is a key name or code, keys
// joined with "+" (e.g. "alt+f4"), "exec:<command> <args...>" (split at spaces, no shell), or "none".
func parseKeymap(m map[uint16]*keyAction, spec string) error {
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, act, ok := strings.Cut(entry, "=")
		name, act = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(act)
		code, known := remoteButtons[name]
		if !ok || !known {
			return fmt.Errorf("bad key mapping %q: want <button>=<action>, buttons: %s", entry, buttonList())
		}
		a := &keyAction{spec: act}
		switch {
		case act == "none":
			delete(m, code)
			continue
		case strings.HasPrefix(act, "exec:"):
			if a.cmd = strings.Fields(strings.TrimPrefix(act, "exec:")); len(a.cmd) == 0 {
				return fmt.Errorf("bad key mapping %q: empty command", entry)
			}
		default:
			for _, k := range strings.Split(strings.ToLower(act), "+") {
				c, ok := keyCodes[k]
				if !ok {
					n, err := strconv.ParseUint(k, 10, 16)
					if err != nil || n == 0 || n >= 0x300 {
						return fmt.Errorf("bad key mapping %q: unknown key %q", entry, k)
					}
					c = uint16(n)
				}
				a.keys = append(a.keys, c)
			}
		}
		m[code] = a
	}
	return nil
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
// Wayland compositors repeat held keys themselves.
type keyMapper struct {
	m    map[uint16]*keyAction
	out  keyEmitter
	run  func(cmd []string)
	held map[uint16]*keyAction // button → action whose keys are down
}

func newKeyMapper(m map[uint16]*keyAction, out keyEmitter) *keyMapper {
	return &keyMapper{m: m, out: out, run: runDetached, held: map[uint16]*keyAction{}}
}

func (k *keyMapper) event(code uint16, value int32) {
	a, ok := k.m[code]
	if !ok {
		LOG.Debugf(bg, "unmapped key %d", code)
		return
	}
	switch value {
	case 1:
		if _, ok := k.held[code]; ok {
			return
		}
		LOG.Debugf(bg, "key %d → %s", code, a.spec)
		if a.cmd != nil {
			k.run(a.cmd)
			return
		}
		for _, c := range a.keys {
			k.emit(c, true)
		}
		k.held[code] = a
	case 0:
		if a, ok := k.held[code]; ok {
			k.release(a)
			delete(k.held, code)
		}
	}
}

func (k *keyMapper) release(a *keyAction) {
	for i := len(a.keys) - 1; i >= 0; i-- {
		k.emit(a.keys[i], false)
	}
}

// releaseAll lifts every key still down, when the remote goes away mid-press.
func (k *keyMapper) releaseAll() {
	for code, a := range k.held {
		k.release(a)
		delete(k.held, code)
	}
}

func (k *keyMapper) emit(code uint16, down bool) {
	if err := k.out.key(code, down); err != nil {
		LOG.Warnf(bg, "virtual keyboard: %v", err)
	}
}

// targetKeys lists every key the virtual keyboard may send.
func targetKeys(m map[uint16]*keyAction) []uint16 {
	var keys []uint16
	for _, a := range m {
		keys = append(keys, a.keys...)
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
