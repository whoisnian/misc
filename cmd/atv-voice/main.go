//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/whoisnian/glb/ansi"
	"github.com/whoisnian/glb/config"
	"github.com/whoisnian/glb/logger"
)

var CFG struct {
	Debug  bool    `flag:"d,false,Enable debug output"`
	Device string  `flag:"device,,Bluetooth address of the remote (default: the paired device exposing the voice service)"`
	Source string  `flag:"source,atv_remote_mic,Name of the PipeWire virtual microphone"`
	Gain   float64 `flag:"gain,12,Microphone gain in dB"`
	Scene  string  `flag:"scene,,vinput scene for post-processing (default: the active one)"`
	Keys   string  `flag:"|keys||Button mappings over the defaults, e.g. 'netflix=ctrl+w,power=none' (see README)"`
	NoKeys bool    `flag:"nokeys,false,Leave the remote's buttons to the desktop instead of mapping them"`
}

var (
	LOG *logger.Logger
	bg  = context.Background()
)

func setupConfigAndLogger() {
	if _, err := config.FromCommandLine(&CFG); err != nil {
		panic(err)
	}
	level := logger.LevelInfo
	if CFG.Debug {
		level = logger.LevelDebug
	}
	LOG = logger.New(logger.NewNanoHandler(os.Stderr, logger.Options{
		Level:     level,
		Colorful:  ansi.IsSupported(os.Stderr.Fd()),
		AddSource: CFG.Debug,
	}))
}

func main() {
	setupConfigAndLogger()
	LOG.Debugf(bg, "use config: %+v", CFG)
	if err := run(); err != nil {
		LOG.Fatalf(bg, "%v", err)
	}
}

// live is the actuator wired to the real remote, virtual microphone and vinput.
type live struct {
	rem *remote
	src *pipeSource
	vi  *vinput
}

func (l *live) micOpen() {
	LOG.Debugf(bg, "MIC_OPEN")
	if err := l.rem.write(cmdMicOpen()); err != nil {
		LOG.Errorf(bg, "%v", err)
	}
}

func (l *live) micClose(sess byte) {
	LOG.Debugf(bg, "MIC_CLOSE session %d", sess)
	if err := l.rem.write(cmdMicClose(sess)); err != nil {
		LOG.Errorf(bg, "%v", err)
	}
}

func (l *live) startRecording()   { l.vi.start() }
func (l *live) stopRecording()    { l.vi.stop() }
func (l *live) audio(pcm []int16) { l.src.write(pcm) }

// startKeys grabs the remote's buttons and maps them onto a virtual keyboard until stop is called.
func startKeys(rem *remote) (stop func(), err error) {
	m := map[uint16]*keyAction{}
	if err := parseKeymap(m, defaultKeymap); err != nil {
		panic(err)
	}
	if err := parseKeymap(m, CFG.Keys); err != nil {
		return nil, err
	}
	kb, err := newUinputKeyboard(rem.name+" Mapped Keys", targetKeys(m))
	if err != nil {
		return nil, fmt.Errorf("%w (needs write access to /dev/uinput, or run with -nokeys)", err)
	}
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		grabKeys(rem.addr, newKeyMapper(m, kb), done)
		close(finished)
	}()
	return func() {
		close(done)
		<-finished
		kb.Close()
	}, nil
}

// run returns errors instead of exiting so the virtual microphone and capture device get restored.
func run() error {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	sys, err := dbus.SystemBus()
	if err != nil {
		return fmt.Errorf("connect system bus: %w", err)
	}
	ses, err := dbus.SessionBus()
	if err != nil {
		return fmt.Errorf("connect session bus: %w", err)
	}
	rem, err := findRemote(sys, CFG.Device)
	if err != nil {
		return err
	}
	LOG.Infof(bg, "remote %s (%s)", rem.name, rem.addr)
	signals := make(chan *dbus.Signal, 512)
	if err := rem.subscribe(signals); err != nil {
		return err
	}

	if !CFG.NoKeys {
		stop, err := startKeys(rem)
		if err != nil {
			return err
		}
		defer stop()
	}

	src, err := openSource(CFG.Source)
	if err != nil {
		return err
	}
	defer src.Close()
	vi, err := newVinput(ses, CFG.Source, CFG.Scene)
	if err != nil {
		return err
	}
	defer vi.Close()

	sess := newSession(&live{rem: rem, src: src, vi: vi}, CFG.Gain, func(format string, args ...any) {
		LOG.Infof(bg, format, args...)
	})

	active := false
	activate := func() {
		ok, err := rem.ready()
		if err != nil {
			LOG.Warnf(bg, "%v", err)
		}
		if !ok {
			return
		}
		if err := rem.start(); err != nil {
			LOG.Warnf(bg, "%v", err)
			return
		}
		active = true
		LOG.Infof(bg, "ready: hold the voice key to talk, or tap it for hands-free and press again to stop")
	}
	if activate(); !active {
		LOG.Infof(bg, "waiting for the remote to connect, press any key on it")
	}

	timer := time.NewTimer(time.Hour)
	for {
		if d := sess.deadline; d.IsZero() {
			timer.Stop()
		} else {
			timer.Reset(time.Until(d))
		}
		select {
		case <-sigCh:
			sess.disconnected(time.Now())
			LOG.Infof(bg, "exiting")
			return nil
		case <-timer.C:
			sess.timer(time.Now())
		case sig := <-signals:
			iface, props, ok := valueChange(sig)
			if !ok {
				continue
			}
			now := time.Now()
			switch {
			case iface == ifaceGattChr && active && (sig.Path == rem.rx || sig.Path == rem.ctl):
				b, ok := props["Value"].Value().([]byte)
				if !ok {
					continue
				}
				if sig.Path == rem.rx {
					sess.audio(now, b)
				} else {
					LOG.Debugf(bg, "control % x (%s)", b, sess.state)
					sess.control(now, b)
				}
			case iface == ifaceDevice && sig.Path == rem.dev:
				if c, ok := props["Connected"].Value().(bool); ok && !c && active {
					active = false
					sess.disconnected(now)
					LOG.Infof(bg, "remote disconnected, waiting for it to come back")
				}
				if r, ok := props["ServicesResolved"].Value().(bool); ok && r && !active {
					activate()
				}
			}
		}
	}
}
