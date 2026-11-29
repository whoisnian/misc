//go:build linux

package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeActuator struct {
	calls   []string
	samples int
}

func (f *fakeActuator) micOpen() { f.calls = append(f.calls, "micOpen") }
func (f *fakeActuator) micClose(sess byte) {
	f.calls = append(f.calls, fmt.Sprintf("micClose %d", sess))
}
func (f *fakeActuator) startRecording()   { f.calls = append(f.calls, "start") }
func (f *fakeActuator) stopRecording()    { f.calls = append(f.calls, "stop") }
func (f *fakeActuator) audio(pcm []int16) { f.samples += len(pcm) }

// replay feeds a scripted timeline (ms offsets) to a session, firing its timer like the event loop.
type replay struct {
	t   *testing.T
	s   *session
	act *fakeActuator
	t0  time.Time
	now time.Time
}

func newReplay(t *testing.T) *replay {
	act := &fakeActuator{}
	t0 := time.Unix(1000, 0)
	return &replay{t: t, act: act, t0: t0, now: t0, s: newSession(act, 0, func(string, ...any) {})}
}

func (r *replay) advance(ms int) {
	to := r.t0.Add(time.Duration(ms) * time.Millisecond)
	for !r.s.deadline.IsZero() && !r.s.deadline.After(to) {
		r.now = r.s.deadline
		r.s.timer(r.now)
	}
	r.now = to
}

func (r *replay) ctl(ms int, hex string) {
	r.advance(ms)
	var b []byte
	for _, f := range strings.Fields(hex) {
		var v byte
		fmt.Sscanf(f, "%02x", &v)
		b = append(b, v)
	}
	r.s.control(r.now, b)
}

// packets delivers 128-byte audio packets every 16 ms in [from, to).
func (r *replay) packets(from, to int) {
	for ms := from; ms < to; ms += 16 {
		r.advance(ms)
		r.s.audio(r.now, make([]byte, 128))
	}
}

func (r *replay) expect(state sessionState, calls ...string) {
	r.t.Helper()
	if r.s.state != state {
		r.t.Errorf("state = %s, want %s", r.s.state, state)
	}
	if !slices.Equal(r.act.calls, calls) {
		r.t.Errorf("calls = %q, want %q", r.act.calls, calls)
	}
}

func TestHoldToTalk(t *testing.T) {
	r := newReplay(t)
	r.ctl(0, "04 03 02 09")
	r.expect(statePressed) // vinput starts with the first audio, not the press
	r.packets(316, 1668)
	r.expect(stateHolding, "start")
	r.advance(1660 + 199) // last packet at 1660
	r.expect(stateHolding, "start")
	r.advance(1660 + 200) // released: no audio for holdGap
	r.expect(stateIdle, "start", "stop")
	r.ctl(2700, "00 02") // the remote's own, late AUDIO_STOP
	r.expect(stateIdle, "start", "stop")
	if want := 85 * 256; r.act.samples != want {
		t.Errorf("samples = %d, want %d", r.act.samples, want)
	}
}

func TestTapHandsFree(t *testing.T) {
	r := newReplay(t)
	r.ctl(0, "04 03 02 0b")
	r.advance(450) // no audio after a press: a quick tap
	r.expect(stateOpening, "micOpen")
	r.ctl(540, "04 00 02 00") // answer to MIC_OPEN
	r.ctl(1305, "00 02")      // the tap's delayed AUDIO_STOP must not end the session
	r.expect(stateOpening, "micOpen")
	r.packets(1621, 4000)
	r.expect(stateHandsFree, "micOpen", "start") // vinput shows recording only now
	r.ctl(4050, "04 03 02 0c")                   // pressed again
	r.expect(stateIdle, "micOpen", "start", "micClose 12", "stop")
	r.packets(4060, 4120) // leftovers of the closed stream
	r.ctl(4140, "00 00")
	r.ctl(6100, "00 02")
	r.expect(stateIdle, "micOpen", "start", "micClose 12", "stop")
	if r.s.pkts != 149 {
		t.Errorf("pkts = %d, want 149", r.s.pkts)
	}
}

func TestHandsFreeStreamCut(t *testing.T) {
	r := newReplay(t)
	r.ctl(0, "04 03 02 01")
	r.advance(450)
	r.packets(1620, 62000) // the remote silently stops after ~60 s
	r.advance(62000 + int(handsFreeGap/time.Millisecond))
	r.expect(stateIdle, "micOpen", "start", "micClose 1", "stop")
}

func TestTapWithoutAudio(t *testing.T) {
	r := newReplay(t)
	r.ctl(0, "04 03 02 01")
	r.advance(450 + int(openTimeout/time.Millisecond))
	r.expect(stateIdle, "micOpen", "micClose 1") // vinput never started
}

func TestPromptTapStop(t *testing.T) {
	// firmwares that report AUDIO_STOP right after a tap get MIC_OPEN without waiting for the timer
	r := newReplay(t)
	r.ctl(0, "04 03 02 01")
	r.ctl(200, "00 02")
	r.expect(stateOpening, "micOpen")
}

func TestHoldThenNewPressRightAway(t *testing.T) {
	r := newReplay(t)
	r.ctl(0, "04 03 02 01")
	r.packets(316, 1000)
	r.advance(1300)
	r.ctl(1400, "04 03 02 02") // next utterance before the late AUDIO_STOP of the first
	r.packets(1716, 1950)
	r.ctl(1950, "00 02") // late stop of the first press, arriving while the second is held
	r.expect(stateHolding, "start", "stop", "start")
	r.packets(1956, 2500)
	r.advance(2700)
	r.expect(stateIdle, "start", "stop", "start", "stop")
}

func TestADPCMRoundTrip(t *testing.T) {
	// encode a 440 Hz tone with the reference IMA encoder, then check the decoder recovers it
	var enc adpcmDecoder // the encoder tracks the same state as the decoder
	in := make([]int16, 1600)
	for i := range in {
		in[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	var packed []byte
	for i := 0; i < len(in); i += 2 {
		hi, lo := imaEncode(&enc, in[i]), imaEncode(&enc, in[i+1])
		packed = append(packed, hi<<4|lo)
	}
	var dec adpcmDecoder
	out := dec.decode(nil, packed)
	var errSum, sigSum float64
	for i := 200; i < len(in); i++ { // skip the step size ramp-up
		d := float64(out[i]) - float64(in[i])
		errSum += d * d
		sigSum += float64(in[i]) * float64(in[i])
	}
	if snr := 10 * math.Log10(sigSum/errSum); snr < 20 {
		t.Errorf("SNR = %.1f dB, want >= 20", snr)
	}
}

func imaEncode(st *adpcmDecoder, sample int16) byte {
	step := adpcmSteps[st.index]
	diff := int32(sample) - st.pred
	var n byte
	if diff < 0 {
		n, diff = 8, -diff
	}
	if diff >= step {
		n |= 4
		diff -= step
	}
	if diff >= step>>1 {
		n |= 2
		diff -= step >> 1
	}
	if diff >= step>>2 {
		n |= 1
	}
	st.nibble(n) // advance the shared state exactly as the decoder will
	return n
}
