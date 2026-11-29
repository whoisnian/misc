//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// pipeSource is a PipeWire virtual microphone fed through a FIFO (pipewire-pulse module-pipe-source).
// The module adapts to the slightly irregular packet timing of the remote, so the PCM is written
// as it arrives with no buffering or resampling of our own.
type pipeSource struct {
	name, path, module string
	fd                 int
	buf                []byte
	dropped            bool
}

const sourceDescription = "Voice Remote Mic"

func openSource(name string) (*pipeSource, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return nil, errors.New("XDG_RUNTIME_DIR is not set, run inside the desktop session")
	}
	p := &pipeSource{name: name, path: filepath.Join(dir, "atv-voice-"+name+".fifo"), fd: -1}
	if err := p.unloadStale(); err != nil {
		return nil, err
	}
	out, err := exec.Command("pactl", "load-module", "module-pipe-source",
		"source_name="+name, "file="+p.path, "format=s16le", "rate=16000", "channels=1",
		`source_properties="device.description='`+sourceDescription+`'"`,
	).Output()
	if err != nil {
		return nil, fmt.Errorf("pactl load-module module-pipe-source: %w", exitDetail(err))
	}
	p.module = strings.TrimSpace(string(out))
	// O_RDWR keeps the FIFO open even when PipeWire reopens its end; O_NONBLOCK so a stalled
	// graph drops audio instead of blocking the event loop
	if p.fd, err = unix.Open(p.path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err != nil {
		p.Close()
		return nil, fmt.Errorf("open %s: %w", p.path, err)
	}
	return p, nil
}

// unloadStale removes a source of the same name left behind by an earlier run that did not exit cleanly.
func (p *pipeSource) unloadStale() error {
	out, err := exec.Command("pactl", "list", "short", "modules").Output()
	if err != nil {
		return fmt.Errorf("pactl list short modules: %w", exitDetail(err))
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) == 3 && f[1] == "module-pipe-source" && strings.Contains(f[2]+" ", "source_name="+p.name+" ") {
			LOG.Infof(bg, "unloading stale source %s (module %s)", p.name, f[0])
			if _, err := exec.Command("pactl", "unload-module", f[0]).Output(); err != nil {
				return fmt.Errorf("pactl unload-module %s: %w", f[0], exitDetail(err))
			}
		}
	}
	return nil
}

func (p *pipeSource) write(pcm []int16) {
	p.buf = p.buf[:0]
	for _, v := range pcm {
		p.buf = binary.LittleEndian.AppendUint16(p.buf, uint16(v))
	}
	if _, err := unix.Write(p.fd, p.buf); err != nil {
		if !p.dropped {
			LOG.Warnf(bg, "virtual microphone: %v, dropping audio", err)
		}
		p.dropped = true
		return
	}
	p.dropped = false
}

func (p *pipeSource) Close() {
	if p.fd >= 0 {
		unix.Close(p.fd)
		p.fd = -1
	}
	if p.module != "" {
		if _, err := exec.Command("pactl", "unload-module", p.module).Output(); err != nil {
			LOG.Warnf(bg, "pactl unload-module %s: %v", p.module, exitDetail(err))
		}
		p.module = ""
	}
	os.Remove(p.path)
}

// exitDetail adds the stderr of a failed command to its error.
func exitDetail(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return err
}
