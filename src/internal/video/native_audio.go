package video

import (
	"math"
	"sort"

	"MediaBoy/internal/pcm"
)

// One block is 32 CH3 samples. A set mask bit replaces two bytes by
// one index into two parallel 256-byte tables in otherwise unused ROM0.
type waveStream struct {
	dpcm        bool
	raw, packed []byte
	ends        []int
	table       [512]byte
}

func makeWaveStream(raw []byte) *waveStream {
	return encodeWave(raw, false)
}
func encodeWave(raw []byte, near bool) *waveStream {
	w := &waveStream{raw: raw, ends: []int{0}}
	if len(raw) == 0 {
		return w
	}
	var freq [65536]int
	var keys []int
	for i := 0; i < len(raw); i += 2 {
		k := int(raw[i])<<8 | int(raw[i+1])
		if freq[k] == 0 {
			keys = append(keys, k)
		}
		freq[k]++
	}
	sort.SliceStable(keys, func(i, j int) bool { return freq[keys[i]] > freq[keys[j]] })
	var codes [65536]uint16
	for j, k := range keys[:min(256, len(keys))] {
		codes[k] = uint16(j + 1)
		w.table[j], w.table[j+256] = byte(k>>8), byte(k)
	}
	if near {
		// Extend each dictionary entry by one level in exactly one nibble.
		// Exact entries win, then the most frequent source quartet wins ties.
		for j, k := range keys[:min(256, len(keys))] {
			for shift := 0; shift < 16; shift += 4 {
				v := k >> shift & 15
				for _, d := range []int{-1, 1} {
					if v+d < 0 || v+d > 15 {
						continue
					}
					x := k + (d << shift)
					if codes[x] == 0 {
						codes[x] = uint16(j + 1)
					}
				}
			}
		}
	}
	for i := 0; i < len(raw); i += 16 {
		mask := len(w.packed)
		w.packed = append(w.packed, 0)
		for j := range 8 {
			a, b := raw[i+j*2], raw[i+j*2+1]
			if code := codes[int(a)<<8|int(b)]; code != 0 {
				w.packed[mask] |= 1 << j
				w.packed = append(w.packed, byte(code-1))
			} else {
				w.packed = append(w.packed, a, b)
			}
		}
		w.ends = append(w.ends, len(w.packed))
	}
	return w
}

// Blocks occupy 9..17 bytes. Advance the bank before starting one in
// its final 16 bytes, just as Wave does on the CGB. Use the same layout
// for the trim decision and the final write. Never expand a raw stream.
func (w *waveStream) layout(videoEnd, rawBytes int, dst []byte) int {
	if w.dpcm {
		start := videoEnd
		end := start + rawBytes
		if dst != nil {
			copy(dst[start:end], w.raw[:rawBytes])
			bank, addr := start/16384, start%16384+0x4000
			copy(dst[0x1ff0:], []byte{1, byte(bank), byte(bank >> 8), byte(addr), byte(addr >> 8), nativeHybridMode})
		}
		return end
	}
	rawStart := (videoEnd + 15) &^ 15
	rawEnd := rawStart + rawBytes
	count := rawBytes / 16
	start := rawStart
	if start%16384 >= 0x3ff0 {
		start += 16
	}
	end := start
	// A binary search per bank avoids rescanning the entire audio prefix.
	for i := 0; i < count && end < rawEnd; {
		room := 16384 - end%16384
		n := sort.Search(count-i, func(j int) bool { return w.ends[i+j]-w.ends[i] >= room-16 })
		if dst != nil {
			copy(dst[end:], w.packed[w.ends[i]:w.ends[i+n]])
		}
		i += n
		if i == count {
			end += w.ends[i] - w.ends[i-n]
		} else {
			end += room
		}
	}
	if end >= rawEnd {
		start, end = rawStart, rawEnd
		if dst != nil {
			copy(dst[start:], w.raw[:rawBytes])
		}
	} else if dst != nil {
		dst[0x1ff5] = 1
		copy(dst[0x1000:], w.table[:])
	}
	if dst != nil {
		bank, addr := start/16384, start%16384+0x4000
		copy(dst[0x1ff0:], []byte{1, byte(bank), byte(bank >> 8), byte(addr), byte(addr >> 8)})
	}
	return end
}

func butterworthBiquad(x []float64, fc float64, highPass bool) []float64 {
	w := math.Tan(math.Pi * fc / audioRate)
	k := 1 / (1 + math.Sqrt2*w + w*w)
	var b0, b1, b2 float64
	if highPass {
		b0, b1, b2 = k, -2*k, k
	} else {
		b0, b1, b2 = w*w*k, 2*w*w*k, w*w*k
	}
	a1, a2 := 2*(w*w-1)*k, (1-math.Sqrt2*w+w*w)*k
	out := make([]float64, len(x))
	var x1, x2, y1, y2 float64
	for i, v := range x {
		y := b0*v + b1*x1 + b2*x2 - a1*y1 - a2*y2
		x2, x1, y2, y1 = x1, v, y1, y
		out[i] = y
	}
	return out
}

func compressLookahead(x []float64, threshold, ratio, attSec, relSec float64) {
	n := len(x)
	att := math.Exp(-1 / (attSec * audioRate))
	rel := math.Exp(-1 / (relSec * audioRate))
	var env float64
	lookahead := min(n, audioRate/100)
	for i := 0; i < n+lookahead; i++ {
		a := 0.0
		if i < n {
			a = math.Abs(x[i])
		}
		if a > env {
			env = att*env + (1-att)*a
		} else {
			env = rel*env + (1-rel)*a
		}
		if i >= lookahead && env > threshold {
			x[i-lookahead] *= math.Pow(env/threshold, 1/ratio-1)
		}
	}
}

// nativeCondition prepares mono PCM in [-1, 1] using 60 Hz HPF,
// lookahead compression, and 99.5th-percentile make-up gain with a soft knee above 0.90.
func nativeCondition(pcm []byte) ([]float64, bool) {
	n := len(pcm) / 2
	if n == 0 {
		return nil, true
	}
	mono := make([]float64, n)
	for i := range mono {
		mono[i] = (float64(pcm[2*i])+float64(pcm[2*i+1]))/2/128 - 1
	}

	x := butterworthBiquad(mono, 60, true)
	compressLookahead(x, 0.10, 3.0, 0.005, 0.150)

	abs := make([]float64, n)
	for i, v := range x {
		abs[i] = math.Abs(v)
	}
	sort.Float64s(abs)
	// Sparse effects may occupy less than half a percent of a long clip.
	// Bound make-up gain by the actual peak even on mostly silent tracks.
	peak := max(abs[min(n-1, n*995/1000)], abs[n-1]/3)
	if abs[n-1] < 1e-4 {
		return x, true
	}
	gain := 0.94 / peak
	for i, v := range x {
		v *= gain
		if a := math.Abs(v); a > 0.9 {
			v = math.Copysign(0.9+0.1*math.Tanh((a-0.9)*10), v)
		}
		x[i] = v
	}
	return x, false
}

const (
	nativePCMTop             = 42
	nativeDPCMSamplesPerTick = 154
	nativeHybridMode         = 3
	nativeGroupSamples       = 22
	nativeAudioGroups        = nativeDPCMSamplesPerTick / nativeGroupSamples
	nativeDPCMBytesPerTick   = 1 + nativeDPCMSamplesPerTick/2
)

var nativeMuLaw = pcm.MuLaw
var nativeDPCMSteps = pcm.Steps
var nativePCMLevels = func() (out [nativePCMTop + 1]struct{ nr50, nr51 byte }) {
	for i, v := range pcm.Levels {
		out[i].nr50, out[i].nr51 = v.NR50, v.NR51
	}
	return
}()

type pcmResponse = pcm.Response

// AudioTick: INC H, LD A,[HL], LDH [NR51],A take 6 M-cycles in double speed.
var nativePCMTransition = pcm.Mixer(12.0 / 456)

type hybridPath struct {
	encoder pcm.Encoder
	cost    float64
	data    [nativeDPCMBytesPerTick]byte
}

func (p *hybridPath) encodeGroup(t []float64, group int, absolute bool, response *pcmResponse) {
	dst := p.data[1+group*(nativeGroupSamples/2):]
	if absolute {
		p.data[0] |= 0x80 >> group
		p.cost += p.encoder.Absolute(t, dst, response)
	} else {
		p.cost += p.encoder.Group(t, dst, false, response)
	}
}

// Keep one survivor per ending mode. Delay the decision until all seven
// groups have been scored, including the cost of predicting after a switch.
func encodeHybridTicks(t []float64, dst []byte, response *pcmResponse) {
	state := hybridPath{encoder: pcm.NewEncoder(audioRate, nativePCMTop/2)}
	for len(dst) > 0 {
		state.data = [nativeDPCMBytesPerTick]byte{1} // low sentinel for the ASM shift loop
		state.cost = 0
		paths := [2]hybridPath{state}
		count := 1
		for group := range nativeAudioGroups {
			var next [2]hybridPath
			for mode := range next {
				for prev := range count {
					candidate := paths[prev]
					candidate.encodeGroup(t[:nativeGroupSamples], group, mode == 1, response)
					if prev == 0 || candidate.cost < next[mode].cost {
						next[mode] = candidate
					}
				}
			}
			paths, count = next, 2
			t = t[nativeGroupSamples:]
		}
		state = paths[0]
		if paths[1].cost < state.cost {
			state = paths[1]
		}
		copy(dst, state.data[:])
		dst = dst[nativeDPCMBytesPerTick:]
	}
}

// A 4-bit delta can move at most 14 of the 42 levels per sample.
// Predict overload one block ahead and lower gain smoothly only around
// steep passages. A slow release avoids pumping between waveform peaks.
func limitDPCMSlope(x []float64) {
	const block = nativeDPCMSamplesPerTick
	const step = 14.0 / (nativePCMTop / 2.0)
	gain := 1.0
	for start := 0; start < len(x); start += block {
		end := min(start+block, len(x))
		peak := 0.0
		for i := start + 1; i < min(end+block+1, len(x)); i++ {
			peak = max(peak, math.Abs(x[i]-x[i-1]))
		}
		target := step / max(step, peak)
		if start == 0 {
			gain = target
		}
		target = min(target, gain+0.12*(1-gain))
		if peak <= step && target > 0.98 {
			target = 1
		}
		for i := start; i < end; i++ {
			x[i] *= gain + (target-gain)*float64(i-start+1)/float64(end-start)
		}
		gain = target
	}
}

func encodeNativeDPCM(pcm []byte, totalTicks int) *waveStream {
	src, silent := nativeCondition(pcm)
	totalSamples := totalTicks * nativeDPCMSamplesPerTick
	t := make([]float64, totalSamples)
	if !silent && len(src) > 0 {
		copy(t, src[:min(len(src), totalSamples)])
	}
	fadeIn := min(30, totalSamples/4)
	for i := range fadeIn {
		t[i] *= (1 - math.Cos(math.Pi*float64(i)/float64(fadeIn))) / 2
	}
	end := min(totalSamples, len(src))
	fadeOut := min(40, end/4)
	for i := range fadeOut {
		idx := end - 1 - i
		t[idx] *= (1 - math.Cos(math.Pi*float64(i)/float64(fadeOut))) / 2
	}
	// Score both modes against the same full-amplitude signal. Limiting
	// the slope here would attenuate transients before mu-law can encode them.
	mid := float64(nativePCMTop) / 2.0
	for i, v := range t {
		t[i] = mid + v*mid
	}
	packed := make([]byte, totalTicks*nativeDPCMBytesPerTick)
	encodeHybridTicks(t, packed, &nativePCMTransition)
	return &waveStream{dpcm: true, raw: packed}
}

// nativeResampleSlots resamples from audioRate (9198 Hz) to CH3 playback timestamps
// using a 16-tap Blackman-windowed sinc low-pass filter. When exactSlots is true,
// each sample matches the exact hardware CH3 period (275 on 39-line slots, 268 on 38-line slots).
func nativeResampleSlots(src []float64, outLen int, exactSlots bool) []float64 {
	out := make([]float64, outLen)
	if len(src) == 0 {
		return out
	}
	targetRate := 128 * gbFPSConst
	step := audioRate / targetRate
	fc := 0.92 * targetRate / audioRate
	slotStart := [4]float64{0, 39 * 456, 77 * 456, 116 * 456}
	slotStep := [4]float64{550, 536, 550, 536}
	for i := range out {
		pos := float64(i) * step
		if exactSlots {
			tk := i / 128
			sl := (i % 128) / 32
			k := i % 32
			tSec := (float64(tk)*70224.0 + slotStart[sl] + (float64(k)+0.5)*slotStep[sl]) / 4194304.0
			pos = tSec * audioRate
		}
		center := int(math.Floor(pos))
		var sum, wSum float64
		for k := center - 7; k <= center+8; k++ {
			d := pos - float64(k)
			win := 0.42 - 0.5*math.Cos(2*math.Pi*(d+8)/16) + 0.08*math.Cos(4*math.Pi*(d+8)/16)
			sinc := 1.0
			if math.Abs(d) >= 1e-9 {
				x := math.Pi * fc * d
				sinc = math.Sin(x) / x
			}
			w := win * sinc
			wSum += w
			if k < 0 {
				sum += src[0] * w
			} else if k < len(src) {
				sum += src[k] * w
			}
		}
		if wSum != 0 {
			out[i] = sum / wSum
		}
	}
	return out
}
