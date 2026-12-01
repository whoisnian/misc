//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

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

func defaultMap(t *testing.T, override string) keymap {
	t.Helper()
	m := keymap{}
	if err := parseKeymap(m, defaultKeymap); err != nil {
		t.Fatal(err)
	}
	if err := parseKeymap(m, override); err != nil {
		t.Fatal(err)
	}
	return m
}

func describe(a *keyAction) string {
	switch {
	case a == nil:
		return "-"
	case a.cmd != nil:
		return "exec " + strings.Join(a.cmd, " ")
	}
	return fmt.Sprint(a.keys)
}

func TestDefaultKeymap(t *testing.T) {
	m := defaultMap(t, "")
	for _, tc := range []struct {
		button, tap, long string
		repeat            bool
	}{
		{"up", "[103]", "-", true},
		{"right", "[106]", "-", true},
		{"ok", "[28]", "[29 28]", false},
		{"back", "[1]", "-", false},
		{"home", "exec qdbus6 org.kde.kglobalaccel /component/kwin org.kde.kglobalaccel.Component.invokeShortcut Overview", "-", false},
		{"mute", "[28]", "-", false},
		{"volumeup", "[115]", "-", true},
		{"volumedown", "[114]", "-", true},
		{"youtube", "[63]", "-", false},
		{"netflix", "[56 62]", "-", false},
		{"power", "[14]", "-", true},
		{"input", "[164]", "-", false},
	} {
		b := m[remoteButtons[tc.button]]
		if b == nil {
			t.Errorf("%s: unmapped", tc.button)
			continue
		}
		if describe(b.tap) != tc.tap || describe(b.long) != tc.long || b.repeat != tc.repeat {
			t.Errorf("%s: tap %s long %s repeat %v, want %s %s %v",
				tc.button, describe(b.tap), describe(b.long), b.repeat, tc.tap, tc.long, tc.repeat)
		}
	}
	if len(m) != len(remoteButtons) {
		t.Errorf("%d buttons mapped, want all %d", len(m), len(remoteButtons))
	}
}

func TestKeymapOverride(t *testing.T) {
	m := defaultMap(t, " Netflix = ctrl+w , power=none,power.long=none, ok.long=none, back.long=f5, up.long=pageup")
	if b := m[remoteButtons["netflix"]]; describe(b.tap) != "[29 17]" {
		t.Errorf("netflix = %s, want ctrl+w", describe(b.tap))
	}
	if _, ok := m[remoteButtons["power"]]; ok {
		t.Error("power still mapped after none")
	}
	if b := m[remoteButtons["ok"]]; b.long != nil || describe(b.tap) != "[28]" {
		t.Errorf("ok: tap %s long %s, want enter only", describe(b.tap), describe(b.long))
	}
	if b := m[remoteButtons["back"]]; describe(b.long) != "[63]" {
		t.Errorf("back.long = %s", describe(b.long))
	}
	if b := m[remoteButtons["up"]]; b.repeat || describe(b.long) != "[104]" {
		t.Errorf("up: long %s repeat %v, want pageup without repeat", describe(b.long), b.repeat)
	}
	// the README example
	readme := defaultMap(t, "netflix=ctrl+w,ok.long=none,power=exec:loginctl lock-session,power.long=none")
	if b := readme[remoteButtons["power"]]; b.repeat || describe(b.tap) != "exec loginctl lock-session" {
		t.Errorf("README power: tap %s repeat %v", describe(b.tap), b.repeat)
	}
	for _, bad := range []string{"ok", "star=enter", "ok.short=enter", "ok=nokey", "ok=exec:", "ok=768",
		"ok=ctrl+", "ok=repeat", "home.long=repeat", "power=exec:true"} {
		if err := parseKeymap(defaultMap(t, ""), bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// manualTimers lets a test fire long-press timers by hand.
type manualTimers struct{ fns []func() }

func (m *manualTimers) after(d time.Duration, f func()) func() {
	i := len(m.fns)
	m.fns = append(m.fns, f)
	return func() { m.fns[i] = nil }
}

func (m *manualTimers) fireLast() {
	if f := m.fns[len(m.fns)-1]; f != nil {
		f()
	}
}

func TestKeyMapper(t *testing.T) {
	kb := &fakeKeyboard{}
	timers := &manualTimers{}
	km := newKeyMapper(defaultMap(t, ""), kb)
	km.after = timers.after
	var ran []string
	km.run = func(cmd []string) { ran = append(ran, cmd[len(cmd)-1]) }
	check := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(kb.log, want) {
			t.Errorf("%s: keys = %v, want %v", what, kb.log, want)
		}
		kb.log = nil
	}
	ok, up, netflix, home := remoteButtons["ok"], remoteButtons["up"], remoteButtons["netflix"], remoteButtons["home"]

	km.event(ok, 1)
	check("ok pressed: undecided")
	km.event(ok, 0)
	check("ok tapped", "28:true", "28:false")

	km.event(ok, 1)
	timers.fireLast()
	check("ok held", "29:true", "28:true", "28:false", "29:false")
	km.event(ok, 2)
	km.event(ok, 0)
	check("ok released after long press")

	// a timer that fires after its press was released must not act
	km.event(ok, 1)
	fn := timers.fns[len(timers.fns)-1]
	km.event(ok, 0)
	check("ok tapped again", "28:true", "28:false")
	fn()
	check("stale timer")

	km.event(up, 1)
	km.event(up, 2) // kernel autorepeat: the compositor repeats on its own
	check("up held", "103:true")
	km.event(up, 0)
	check("up released", "103:false")

	km.event(netflix, 1)
	check("netflix: fires on press", "56:true", "62:true", "62:false", "56:false")
	km.event(netflix, 0)
	check("netflix released")

	km.event(home, 1)
	km.event(home, 0)
	km.event(999, 1) // not a remote button
	if !slices.Equal(ran, []string{"Overview"}) {
		t.Errorf("commands = %v", ran)
	}

	km.event(up, 1)
	km.event(ok, 1)
	km.releaseAll() // the remote disconnected mid-press
	timers.fireLast()
	km.event(up, 0)
	km.event(ok, 0)
	check("disconnect", "103:true", "103:false")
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
