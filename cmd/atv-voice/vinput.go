//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	vinputService = "org.fcitx.Vinput"
	vinputPath    = dbus.ObjectPath("/org/fcitx/Vinput")
	vinputIface   = "org.fcitx.Vinput.Service"
	// time for the last packets to pass the virtual microphone before vinput stops listening
	vinputTail = 150 * time.Millisecond
	// vinput reports recording at once but reads the microphone only 3–16 ms later; audio written
	// before that is drained by its idle stream and lost
	vinputSettle = 30 * time.Millisecond
)

// vinput drives fcitx5-vinput: while a remote session is recording, its capture device is switched
// to the virtual microphone and restored afterwards, so the keyboard trigger keeps the usual one.
// Calls run in order on a worker goroutine; only start waits for them, so the audio that arrives
// meanwhile stays queued until vinput listens.
type vinput struct {
	obj    dbus.BusObject
	source string
	scene  string
	jobs   chan func()
	done   chan struct{}
	prev   string // capture device to restore, "" when not switched
}

func newVinput(conn *dbus.Conn, source, scene string) (*vinput, error) {
	v := &vinput{
		obj:    conn.Object(vinputService, vinputPath),
		source: source,
		scene:  scene,
		jobs:   make(chan func(), 16),
		done:   make(chan struct{}),
	}
	dev, err := captureDevice()
	if err != nil {
		return nil, err
	}
	if dev == source {
		LOG.Warnf(bg, "vinput capture device was left on %s, resetting it to default", source)
		if err := useCaptureDevice("default"); err != nil {
			return nil, err
		}
	}
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(vinputIface), dbus.WithMatchMember("RecognitionResult")); err != nil {
		return nil, fmt.Errorf("watch vinput results: %w", err)
	}
	results := make(chan *dbus.Signal, 16)
	conn.Signal(results)
	go func() {
		for sig := range results {
			if sig.Name == vinputIface+".RecognitionResult" && len(sig.Body) == 1 {
				logResult(sig.Body[0])
			}
		}
	}()
	go func() {
		defer close(v.done)
		for job := range v.jobs {
			job()
		}
	}()
	return v, nil
}

func logResult(body any) {
	s, _ := body.(string)
	var r struct {
		CommitText string `json:"commit_text"`
	}
	if json.Unmarshal([]byte(s), &r) == nil && r.CommitText != "" {
		LOG.Infof(bg, "vinput: %q", r.CommitText)
	} else {
		LOG.Debugf(bg, "vinput result: %s", s)
	}
}

func (v *vinput) start() {
	done := make(chan struct{})
	defer func() { <-done }()
	v.jobs <- func() {
		defer close(done)
		dev, err := captureDevice()
		if err != nil {
			LOG.Errorf(bg, "%v", err)
		} else if dev != v.source {
			if err := useCaptureDevice(v.source); err != nil {
				LOG.Errorf(bg, "%v", err)
			} else {
				v.prev = dev
			}
		}
		if err := v.obj.Call(vinputIface+".StartRecording", 0).Err; err != nil {
			LOG.Errorf(bg, "vinput StartRecording: %v", err)
		}
		time.Sleep(vinputSettle)
	}
}

func (v *vinput) stop() {
	v.jobs <- func() {
		time.Sleep(vinputTail)
		if err := v.obj.Call(vinputIface+".StopRecording", 0, v.scene).Err; err != nil {
			LOG.Errorf(bg, "vinput StopRecording: %v", err)
		}
		v.restore()
	}
}

func (v *vinput) restore() {
	if v.prev == "" {
		return
	}
	if err := useCaptureDevice(v.prev); err != nil {
		LOG.Errorf(bg, "%v", err)
	}
	v.prev = ""
}

// Close finishes pending calls and puts the capture device back.
func (v *vinput) Close() {
	close(v.jobs)
	<-v.done
	v.restore()
}

// the capture device lives in vinput's config file, only reachable through its CLI
func captureDevice() (string, error) {
	out, err := exec.Command("vinput", "config", "get", "/global/capture_device").Output()
	if err != nil {
		return "", fmt.Errorf("vinput config get /global/capture_device: %w", exitDetail(err))
	}
	return strings.Trim(strings.TrimSpace(string(out)), `"`), nil
}

func useCaptureDevice(dev string) error {
	if _, err := exec.Command("vinput", "device", "use", dev).Output(); err != nil {
		return fmt.Errorf("vinput device use %s: %w", dev, exitDetail(err))
	}
	return nil
}
