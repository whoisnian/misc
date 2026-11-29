//go:build linux

package main

import (
	"encoding/binary"
	"time"
)

// Timings measured on a G9N9N-compatible remote (Jieli firmware, HID version 0x011B):
//   - holding the voice key: AUDIO_START at once, first audio ~0.32–0.36 s later, ~60 packets/s of
//     128 bytes; after release the audio stops at once but AUDIO_STOP only follows ~0.8–1.0 s later
//   - a quick tap: no audio at all, AUDIO_STOP ~1.3 s after the press
//   - MIC_OPEN sent at the press yields no audio; sent 0.45 s after it, audio starts ~1.62 s after the
//     press, ~0.13 s earlier than when waiting for the delayed AUDIO_STOP
//   - pressing again while the host holds the mic open: a new hold-to-talk AUDIO_START, and its own
//     delayed AUDIO_STOP ~2 s later
//   - a MIC_OPEN stream is cut silently after ~60 s
const (
	tapDetect    = 450 * time.Millisecond // no audio this long after a press: it was a quick tap
	holdGap      = 200 * time.Millisecond // no audio this long while held: the key was released
	handsFreeGap = 500 * time.Millisecond // no audio this long after MIC_OPEN: the stream ended
	openTimeout  = 3 * time.Second        // MIC_OPEN got no audio in time
)

type sessionState int

const (
	stateIdle      sessionState = iota
	statePressed                // voice key pressed, no audio yet
	stateHolding                // hold-to-talk audio flowing
	stateOpening                // quick tap seen, MIC_OPEN sent, waiting for audio
	stateHandsFree              // MIC_OPEN audio flowing until the next press
)

var stateNames = [...]string{"idle", "pressed", "holding", "opening", "hands-free"}

func (s sessionState) String() string { return stateNames[s] }

// actuator is what a session drives; the real one talks to the remote, PipeWire and vinput.
type actuator interface {
	micOpen()
	micClose(sess byte)
	startRecording() // returns once vinput listens, audio arriving meanwhile queues up
	stopRecording()
	audio(pcm []int16)
}

// session turns ATVV control and audio notifications into one vinput recording per utterance:
// hold the voice key to talk, or tap it once for hands-free and press again to stop. vinput only
// starts with the first audio, so its recording indicator tells when to speak.
type session struct {
	act  actuator
	logf func(format string, args ...any)

	state    sessionState
	sess     byte // remote session id from the last AUDIO_START
	pressAt  time.Time
	firstAt  time.Time
	lastAt   time.Time
	pkts     int
	samples  int
	deadline time.Time // zero: no timer

	dec  adpcmDecoder
	cond *conditioner
	pcm  []int16
}

func newSession(act actuator, gainDB float64, logf func(string, ...any)) *session {
	return &session{act: act, logf: logf, cond: newConditioner(gainDB)}
}

func (s *session) control(now time.Time, b []byte) {
	if len(b) == 0 {
		return
	}
	switch b[0] {
	case ctlAudioStart:
		var interaction, sess byte
		if len(b) > 1 {
			interaction = b[1]
		}
		if len(b) > 3 {
			sess = b[3]
		}
		s.sess = sess
		if interaction != interactionHoldToTalk {
			return // the answer to our MIC_OPEN
		}
		switch s.state {
		case stateIdle:
			s.begin(now)
		case stateOpening, stateHandsFree:
			s.act.micClose(sess)
			s.finish(now, "pressed again")
		}
	case ctlAudioStop:
		switch s.state {
		case stateIdle:
			// the late AUDIO_STOP of a press that already ended, e.g. the one that stopped hands-free
		case statePressed:
			// firmwares that report a tap promptly; the Jieli one only gets here via the timer
			s.open(now)
		case stateOpening:
			// the delayed AUDIO_STOP of the tap itself, the MIC_OPEN stream is on its way
		case stateHolding:
			// the gap timer normally ends a hold well before this; while audio is still flowing it is
			// the late AUDIO_STOP of the previous press
			if now.Sub(s.lastAt) >= holdGap/2 {
				s.finish(now, "released")
			}
		case stateHandsFree:
			s.finish(now, "stopped by the remote")
		}
	case ctlAudioSync:
		if len(b) >= 7 {
			s.dec.sync(int16(binary.BigEndian.Uint16(b[4:6])), int(b[6]))
		}
	case ctlCapsResp:
		s.logf("remote caps: %s", describeCaps(b))
	case ctlMicOpenError:
		s.logf("MIC_OPEN refused: % x", b)
		if s.state == stateOpening {
			s.finish(now, "MIC_OPEN refused")
		}
	}
}

func (s *session) audio(now time.Time, b []byte) {
	switch s.state {
	case statePressed:
		s.state = stateHolding
		s.act.startRecording()
	case stateOpening:
		s.state = stateHandsFree
		s.act.startRecording()
	case stateHolding, stateHandsFree:
	default:
		return // leftovers of a closed stream
	}
	if s.pkts == 0 {
		s.firstAt = now
	}
	s.pkts++
	s.samples += 2 * len(b)
	s.lastAt = now
	s.pcm = s.dec.decode(s.pcm[:0], b)
	s.cond.process(s.pcm)
	s.act.audio(s.pcm)
	if s.state == stateHolding {
		s.deadline = now.Add(holdGap)
	} else {
		s.deadline = now.Add(handsFreeGap)
	}
}

func (s *session) timer(now time.Time) {
	if s.deadline.IsZero() || now.Before(s.deadline) {
		return
	}
	s.deadline = time.Time{}
	switch s.state {
	case statePressed:
		s.open(now)
	case stateHolding:
		s.finish(now, "released")
	case stateOpening:
		s.act.micClose(s.sess)
		s.finish(now, "no audio after MIC_OPEN")
	case stateHandsFree:
		s.act.micClose(s.sess)
		s.finish(now, "stream ended")
	}
}

// disconnected ends whatever is in progress when the remote goes away.
func (s *session) disconnected(now time.Time) {
	if s.state != stateIdle {
		s.finish(now, "remote disconnected")
	}
}

func (s *session) begin(now time.Time) {
	s.state = statePressed
	s.pressAt, s.firstAt, s.lastAt = now, time.Time{}, time.Time{}
	s.pkts, s.samples = 0, 0
	s.dec.reset()
	s.cond.reset()
	s.deadline = now.Add(tapDetect)
}

func (s *session) open(now time.Time) {
	s.state = stateOpening
	s.deadline = now.Add(openTimeout)
	s.act.micOpen()
}

func (s *session) finish(now time.Time, reason string) {
	mode := "hold"
	if s.state == stateOpening || s.state == stateHandsFree {
		mode = "hands-free"
	}
	if s.pkts == 0 {
		s.logf("%s session ended after %v: %s, no audio", mode, now.Sub(s.pressAt).Round(time.Millisecond), reason)
	} else {
		audio := time.Duration(s.samples) * time.Second / 16000
		s.logf("%s session ended after %v: %s, %d packets (%v of audio), first audio +%v",
			mode, now.Sub(s.pressAt).Round(time.Millisecond), reason, s.pkts, audio,
			s.firstAt.Sub(s.pressAt).Round(time.Millisecond))
	}
	if s.pkts > 0 {
		s.act.stopRecording()
	}
	s.state = stateIdle
	s.deadline = time.Time{}
}
