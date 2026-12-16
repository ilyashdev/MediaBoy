package music

import (
	"encoding/binary"
	"fmt"
	"math"
	"sort"

	"MediaBoy/internal/ffmpeg"
	"MediaBoy/internal/pcm"
)

// PCM playback. The player keeps every channel DAC on and every channel idle:
// an idle channel outputs digital 0, which its DAC turns into a constant
// "analog 1", and the mixer adds the channels NR51 routes to each side, scaled
// by NR50 (volume+1). Writing both registers per sample makes a side's level
// (volume+1) × (channels routed to it), so the speaker, which adds both sides,
// reaches every level from 0 to 50. Up to pcmTopLevel the two sides stay
// within 5 of each other, so headphones get nearly the same signal in both
// ears; above it they drift apart, so the stream stops there: 43 even levels
// where NR50 alone gives 8 per side.
//
// Plain PCM uses one byte per level. Hybrid has a mode byte and 15
// packed bytes per aligned block. Only headers can be end markers.
const (
	pcmTopLevel   = pcm.Top
	pcmNextBank   = 0xf0
	pcmEnd        = 0xff
	pcmBankData   = 0x4000 - 1
	blockBytes    = 16
	blockSamples  = 2 * (blockBytes - 1)
	blocksPerBank = 0x4000 / blockBytes
)

var dpcmSteps = pcm.Steps
var pcmLevels = func() (out [pcmTopLevel + 1]struct{ nr50, nr51 byte }) {
	for i, v := range pcm.Levels {
		out[i].nr50, out[i].nr51 = v.NR50, v.NR51
	}
	return
}()

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// PCM sample rates: the timer divides 262144 Hz (524288 Hz in double speed).
// The DMG's single-speed CPU has time for 8192 Hz at most.
var (
	PCMRatesCGB = []int{8192, 10923, 13107, 16384}
	PCMRatesDMG = []int{4096, 8192}
)

// DefaultPCMRate is the rate for a target when none was chosen.
func DefaultPCMRate(dmg bool) int {
	if dmg {
		return 8192
	}
	return 16384
}

// pcmTimer returns the TMA value for rate and the rate it really gives.
func pcmTimer(rate int, dmg bool) (tma, actual int) {
	base := 524288
	if dmg {
		base = 262144
	}
	div := max(1, min(255, int(math.Round(float64(base)/float64(rate)))))
	return 256 - div, base / div
}

// pcmRate is the rate actually played for the configured one: one of the
// target's rates (the default when the configured one is not), as the timer
// gives it.
func pcmRate(rate int, dmg bool) int {
	rates := PCMRatesCGB
	if dmg {
		rates = PCMRatesDMG
	}
	ok := false
	for _, r := range rates {
		ok = ok || r == rate
	}
	if !ok {
		rate = DefaultPCMRate(dmg)
	}
	_, actual := pcmTimer(rate, dmg)
	return actual
}

// decodeTrack decodes path at rate and conditions it for the levels.
func decodeTrack(path string, rate int, dmg bool) ([]float64, error) {
	raw, err := ffmpeg.DecodeMonoS16HQ(path, rate)
	if err != nil {
		return nil, err
	}
	if len(raw) < 2 {
		return nil, fmt.Errorf("no audio decoded from %s", path)
	}
	x := make([]float64, len(raw)/2)
	for i := range x {
		x[i] = float64(int16(binary.LittleEndian.Uint16(raw[2*i:]))) / 32768
	}
	// Bass is cut where the hardware loses it anyway, so it does not take
	// the levels' room: the GBC's output high-pass is around 700 Hz
	// (Pan Docs: charge factor 0.998943 per clock), the DMG's speaker is tiny.
	hp := 300.0
	if dmg {
		hp = 150
	}
	conditionPCM(x, float64(rate), hp)
	return x, nil
}

// pcmCapacity is how many samples of a track fit into banks banks, the
// ramps included.
func pcmCapacity(banks int, dpcm bool) int {
	if dpcm {
		return max(0, (banks*blocksPerBank-1)*blockSamples)
	}
	return max(0, banks*pcmBankData-1)
}

// pcmSamples is how many samples a track of n source samples plays.
func pcmSamples(n int, rate float64) int { return n + 2*int(pcmFade*rate) }

// encodeTrack turns conditioned x into whole banks of stream, cut (with a
// fade) to at most maxBanks. It returns the banks and the samples played.
func encodeTrack(x []float64, rate float64, dpcm bool, maxBanks int, dmg bool) ([][]byte, int) {
	if maxBanks < 1 {
		return nil, 0
	}
	if room := pcmCapacity(maxBanks, dpcm) - 2*int(pcmFade*rate); len(x) > room {
		x = x[:max(0, room)]
	}
	t := pcmTargets(x, rate)
	if !dpcm {
		return streamBanks(quantizePCM(t, rate), pcmNextBank, pcmEnd), len(t)
	}
	// INC H + LD A,(HL) + LDH (NR51),A take six machine cycles.
	// TAC=5 increments TIMA once per four machine cycles.
	tma, _ := pcmTimer(int(rate), dmg)
	response := pcm.Mixer(6.0 / float64(4*(256-tma)))
	n := (len(t) + blockSamples - 1) / blockSamples
	banks := make([][]byte, n/blocksPerBank+1)
	for i := range banks {
		banks[i] = make([]byte, 0x4000)
	}
	for len(t) < n*blockSamples {
		t = append(t, 0)
	}
	state := pcm.NewEncoder(rate, 0)
	for i := range n {
		group := t[i*blockSamples:][:blockSamples]
		block := banks[i/blocksPerBank][i%blocksPerBank*blockBytes:][:blockBytes]
		delta, absolute := state, state
		var alt [blockBytes - 1]byte
		cost := delta.Group(group, block[1:], false, &response)
		if absolute.Absolute(group, alt[:], &response) < cost {
			block[0] = 0x10
			copy(block[1:], alt[:])
			state = absolute
		} else {
			state = delta
		}
	}
	banks[n/blocksPerBank][n%blocksPerBank*blockBytes] = pcmEnd
	return banks, len(t)
}

// conditionPCM prepares x (in [-1, 1]) for 43 levels in place: a high-pass
// at hp Hz, a firm compressor, make-up gain that puts the loudest 1 % into a
// soft clip. With only 43 levels and the console's filter, loudness is what
// is heard: this is about 6 dB louder through a GBC than leaving the peaks
// alone, for a little clipping on the loudest moments.
func conditionPCM(x []float64, rate, hp float64) {
	highPass(x, rate, hp)

	// Feed-forward compressor: 4:1 above -26 dBFS, 5 ms attack, 120 ms release.
	const threshold, ratio = 0.05, 4.0
	att := math.Exp(-1 / (0.005 * rate))
	rel := math.Exp(-1 / (0.120 * rate))
	var env float64
	for i, v := range x {
		a := math.Abs(v)
		if a > env {
			env = att*env + (1-att)*a
		} else {
			env = rel*env + (1-rel)*a
		}
		if env > threshold {
			x[i] = v * math.Pow(env/threshold, 1/ratio-1)
		}
	}

	n := len(x)
	if n == 0 {
		return
	}
	abs := make([]float64, n)
	for i, v := range x {
		abs[i] = math.Abs(v)
	}
	sort.Float64s(abs)
	peak := abs[min(n-1, n*99/100)]
	if peak < 1e-4 {
		return
	}
	gain := 1.3 / peak
	for i, v := range x {
		x[i] = math.Tanh(v * gain)
	}
}

// highPass runs a 2nd-order Butterworth high-pass at fc over x in place.
func highPass(x []float64, rate, fc float64) {
	w := math.Tan(math.Pi * fc / rate)
	k := 1 / (1 + math.Sqrt2*w + w*w)
	b0, b1, b2 := k, -2*k, k
	a1, a2 := 2*(w*w-1)*k, (1-math.Sqrt2*w+w*w)*k
	var x1, x2, y1, y2 float64
	for i, v := range x {
		y := b0*v + b1*x1 + b2*x2 - a1*y1 - a2*y2
		x2, x1, y2, y1 = x1, v, y1, y
		x[i] = y
	}
}

// pcmFade is how long a track ramps in from silence and back out, so that
// starting and stopping make no click.
const pcmFade = 0.03

// pcmTargets is x in levels: a ramp up from level 0, the signal faded in and
// out over the same length, a ramp back down.
func pcmTargets(x []float64, rate float64) []float64 {
	ramp := int(pcmFade * rate)
	mid := pcmTopLevel / 2.0
	out := make([]float64, 0, len(x)+2*ramp)
	for i := range ramp {
		out = append(out, mid*(1-math.Cos(math.Pi*float64(i)/float64(ramp)))/2)
	}
	for i, v := range x {
		g := 1.0
		if d := min(i, len(x)-1-i); d < ramp {
			g = (1 - math.Cos(math.Pi*float64(d)/float64(ramp))) / 2
		}
		out = append(out, mid+v*g*mid)
	}
	for i := range ramp {
		out = append(out, mid*(1+math.Cos(math.Pi*float64(i+1)/float64(ramp)))/2)
	}
	return out
}

// shaper feeds the quantisation error back through a filter fitted to the
// ear's sensitivity at the rate (see shapingFilter), so the noise moves to
// where it is heard least.
type shaper struct{ h, errs []float64 }

func newShaper(rate float64) *shaper {
	h := pcm.ShapingFilter(rate)
	return &shaper{h, make([]float64, len(h))}
}

// target is t with the fed back error.
func (s *shaper) target(t float64) float64 {
	for k, c := range s.h {
		t += c * s.errs[k]
	}
	return t
}

// put records the error of level q against shaped target u.
func (s *shaper) put(q, u float64) {
	copy(s.errs[1:], s.errs)
	s.errs[0] = max(-1, min(1, q-u)) // an overload must not run away
}

func quantizePCM(t []float64, rate float64) []uint8 {
	sh := newShaper(rate)
	out := make([]uint8, len(t))
	for i, v := range t {
		u := sh.target(v)
		q := max(0, min(pcmTopLevel, math.Round(u)))
		sh.put(q, u)
		out[i] = uint8(q)
	}
	return out
}

// aWeight is the A-weighting gain at f Hz (linear, 1 at 1 kHz).
func aWeight(f float64) float64 {
	f2 := f * f
	ra := 12194.0 * 12194 * f2 * f2 /
		((f2 + 20.6*20.6) * math.Sqrt((f2+107.7*107.7)*(f2+737.9*737.9)) * (f2 + 12194.0*12194))
	return ra * 1.2589 // +2.0 dB
}

// streamBanks lays out a track's stream as whole banks.
func streamBanks(stream []byte, next, end byte) [][]byte {
	var banks [][]byte
	for len(stream) > pcmBankData {
		b := make([]byte, 0x4000)
		copy(b, stream[:pcmBankData])
		b[pcmBankData] = next
		banks = append(banks, b)
		stream = stream[pcmBankData:]
	}
	b := make([]byte, 0x4000)
	for i := range b {
		b[i] = 0xFF
	}
	copy(b, stream)
	b[len(stream)] = end
	return append(banks, b)
}

// PCMTrackBanks includes ramps, padded blocks and the final sentinel.
func PCMTrackBanks(seconds float64, rate int, dpcm bool) int {
	n := pcmSamples(int(math.Ceil(seconds*float64(rate))), float64(rate))
	if dpcm {
		return ((n+blockSamples-1)/blockSamples)/blocksPerBank + 1
	}
	return n/pcmBankData + 1
}
