//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/whoisnian/glb/logger"
)

func TestMain(m *testing.M) {
	LOG = logger.New(logger.NewNanoHandler(io.Discard, logger.Options{}))
	os.Exit(m.Run())
}

type fakeKeyboard struct{ log []string }

func (f *fakeKeyboard) key(code uint16, down bool) error {
	f.log = append(f.log, fmt.Sprintf("%d:%v", code, down))
	return nil
}

func defaultMap(t *testing.T, override string) map[uint16]*keyAction {
	t.Helper()
	m := map[uint16]*keyAction{}
	if err := parseKeymap(m, defaultKeymap); err != nil {
		t.Fatal(err)
	}
	if err := parseKeymap(m, override); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDefaultKeymap(t *testing.T) {
	m := defaultMap(t, "")
	for _, tc := range []struct {
		button string
		keys   []uint16
		cmd    string
	}{
		{"up", []uint16{103}, ""},
		{"ok", []uint16{28}, ""},
		{"back", []uint16{1}, ""},
		{"mute", []uint16{28}, ""},
		{"volumeup", []uint16{115}, ""},
		{"youtube", []uint16{63}, ""},
		{"netflix", []uint16{56, 62}, ""},
		{"input", []uint16{164}, ""},
		{"home", nil, "xdg-open https://www.google.com"},
		{"power", nil, "loginctl lock-session"},
	} {
		a := m[remoteButtons[tc.button]]
		if a == nil {
			t.Errorf("%s: unmapped", tc.button)
			continue
		}
		if !slices.Equal(a.keys, tc.keys) || strings.Join(a.cmd, " ") != tc.cmd {
			t.Errorf("%s: keys %v cmd %q, want %v %q", tc.button, a.keys, a.cmd, tc.keys, tc.cmd)
		}
	}
	if len(m) != len(remoteButtons) {
		t.Errorf("%d buttons mapped, want all %d", len(m), len(remoteButtons))
	}
}

func TestKeymapOverride(t *testing.T) {
	m := defaultMap(t, " Netflix = ctrl+w , power=none,ok=353")
	if a := m[remoteButtons["netflix"]]; !slices.Equal(a.keys, []uint16{29, 17}) {
		t.Errorf("netflix = %v, want ctrl+w", a.keys)
	}
	if _, ok := m[remoteButtons["power"]]; ok {
		t.Error("power still mapped after none")
	}
	if a := m[remoteButtons["ok"]]; !slices.Equal(a.keys, []uint16{353}) {
		t.Errorf("ok = %v, want code 353", a.keys)
	}
	for _, bad := range []string{"ok", "star=enter", "ok=nokey", "ok=exec:", "ok=768", "ok=ctrl+"} {
		if err := parseKeymap(map[uint16]*keyAction{}, bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestKeyMapper(t *testing.T) {
	kb := &fakeKeyboard{}
	km := newKeyMapper(defaultMap(t, ""), kb)
	var ran []string
	km.run = func(cmd []string) { ran = append(ran, strings.Join(cmd, " ")) }

	netflix := remoteButtons["netflix"]
	km.event(netflix, 1)
	km.event(netflix, 2) // kernel autorepeat: the compositor repeats on its own
	km.event(netflix, 0)
	km.event(remoteButtons["power"], 1)
	km.event(remoteButtons["power"], 0)
	km.event(999, 1) // not a remote button
	km.event(remoteButtons["up"], 1)
	km.releaseAll() // the remote disconnected while up was held
	km.event(remoteButtons["up"], 0)

	want := []string{"56:true", "62:true", "62:false", "56:false", "103:true", "103:false"}
	if !slices.Equal(kb.log, want) {
		t.Errorf("keys = %v, want %v", kb.log, want)
	}
	if !slices.Equal(ran, []string{"loginctl lock-session"}) {
		t.Errorf("commands = %v", ran)
	}
}

func TestHasBit(t *testing.T) {
	keyboard := "733eff 0 0 483ffff17aff32d bfd4444600000000 3ff 130ff38b17c007 ffff7bfad9415fff febeffdfffefffff fffffffffffffffe"
	mouse := "1f0000 0 0 0 0"
	if !hasBit(keyboard, keyUp) || !hasBit(keyboard, 353) || !hasBit(keyboard, 588) {
		t.Error("keyboard bitmap: KEY_UP, KEY_SELECT or KEY_CAMERA_ACCESS_DISABLE missing")
	}
	if hasBit(mouse, keyUp) || !hasBit(mouse, 0x110) {
		t.Error("mouse bitmap: wrong KEY_UP or BTN_LEFT")
	}
}
