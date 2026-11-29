//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"math"
)

// Android TV Voice over BLE (ATVV) GATT service, as implemented by Google voice remotes
const (
	uuidATVV    = "ab5e0001-5a21-4f05-bc7d-af01f617b664"
	uuidATVVTx  = "ab5e0002-5a21-4f05-bc7d-af01f617b664" // host → remote commands
	uuidATVVRx  = "ab5e0003-5a21-4f05-bc7d-af01f617b664" // remote → host audio
	uuidATVVCtl = "ab5e0004-5a21-4f05-bc7d-af01f617b664" // remote → host control
)

// remote → host control opcodes
const (
	ctlAudioStop    = 0x00
	ctlAudioStart   = 0x04
	ctlStartSearch  = 0x08
	ctlAudioSync    = 0x0a
	ctlCapsResp     = 0x0b
	ctlMicOpenError = 0x0c
)

// interaction byte of AUDIO_START: the physical voice key is held (hold-to-talk)
const interactionHoldToTalk = 0x03

// GET_CAPS v1.0: version 1.0, codecs ADPCM 8 kHz | 16 kHz, hold-to-talk interaction model
var cmdGetCaps = []byte{0x0a, 0x01, 0x00, 0x00, 0x03, 0x03}

func cmdMicOpen() []byte           { return []byte{0x0c, 0x00} }
func cmdMicClose(sess byte) []byte { return []byte{0x0d, sess} }

func describeCaps(b []byte) string {
	if len(b) < 7 || b[0] != ctlCapsResp {
		return fmt.Sprintf("% x", b)
	}
	return fmt.Sprintf("version %d.%d, codecs 0x%02x, interaction 0x%02x, frame %d",
		b[1], b[2], b[3], b[4], binary.BigEndian.Uint16(b[5:7]))
}

var adpcmSteps = [89]int32{
	7, 8, 9, 10, 11, 12, 13, 14, 16, 17, 19, 21, 23, 25, 28, 31, 34, 37, 41, 45, 50, 55, 60, 66, 73, 80, 88,
	97, 107, 118, 130, 143, 157, 173, 190, 209, 230, 253, 279, 307, 337, 371, 408, 449, 494, 544, 598, 658,
	724, 796, 876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066, 2272, 2499, 2749, 3024, 3327, 3660,
	4026, 4428, 4871, 5358, 5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899, 15289, 16818,
	18500, 20350, 22385, 24623, 27086, 29794, 32767,
}

var adpcmIndex = [8]int32{-1, -1, -1, -1, 2, 4, 6, 8}

// adpcmDecoder decodes the IMA/DVI ADPCM stream of the remote: high nibble first, and the predictor
// carries over between packets (there is no per-packet header).
type adpcmDecoder struct {
	pred, index int32
}

func (d *adpcmDecoder) reset() { d.pred, d.index = 0, 0 }
func (d *adpcmDecoder) sync(pred int16, idx int) {
	d.pred, d.index = int32(pred), min(max(int32(idx), 0), 88)
}

func (d *adpcmDecoder) nibble(n byte) int16 {
	step := adpcmSteps[d.index]
	diff := step >> 3
	if n&4 != 0 {
		diff += step
	}
	if n&2 != 0 {
		diff += step >> 1
	}
	if n&1 != 0 {
		diff += step >> 2
	}
	if n&8 != 0 {
		d.pred -= diff
	} else {
		d.pred += diff
	}
	d.pred = min(max(d.pred, math.MinInt16), math.MaxInt16)
	d.index = min(max(d.index+adpcmIndex[n&7], 0), 88)
	return int16(d.pred)
}

func (d *adpcmDecoder) decode(dst []int16, src []byte) []int16 {
	for _, b := range src {
		dst = append(dst, d.nibble(b>>4), d.nibble(b&0x0f))
	}
	return dst
}

// conditioner removes the large DC offset the remote's ADPCM stream starts with, then applies gain.
type conditioner struct {
	gain   float64
	px, py float64
}

func newConditioner(gainDB float64) *conditioner {
	return &conditioner{gain: math.Pow(10, gainDB/20)}
}

func (c *conditioner) reset() { c.px, c.py = 0, 0 }

func (c *conditioner) process(pcm []int16) {
	for i, v := range pcm {
		x := float64(v)
		c.py = 0.995 * (c.py + x - c.px) // one-pole DC blocker, ~13 Hz at 16 kHz
		c.px = x
		pcm[i] = int16(min(max(math.Round(c.py*c.gain), math.MinInt16), math.MaxInt16))
	}
}
