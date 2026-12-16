package video

import (
	"bytes"
	"math"
	"testing"
)

func TestWaveLayout(t *testing.T) {
	// All unique pairs force raw mode. A repeated half alternating with
	// literals exercises both decoding paths and irregular bank endings.
	raw := make([]byte, 65536)
	for i := range len(raw) / 2 {
		raw[2*i], raw[2*i+1] = byte(i), byte(i>>8)
	}
	for _, packed := range []bool{false, true} {
		if packed {
			for i := 0; i < len(raw); i += 32 {
				clear(raw[i : i+16])
			}
		}
		w := makeWaveStream(raw)
		for _, start := range []int{16384, 32736, 32752, 32767, 255*16384 + 8191} {
			end := w.layout(start, len(raw), nil)
			rom := make([]byte, end)
			if w.layout(start, len(raw), rom) != end || end > ((start+15)&^15)+len(raw) {
				t.Fatal("wrong size")
			}
			if (rom[0x1ff5] != 0) != packed {
				t.Fatal("wrong mode")
			}
			pos := (int(rom[0x1ff1])+256*int(rom[0x1ff2])-1)*16384 + int(rom[0x1ff3]) + 256*int(rom[0x1ff4])
			if pos < start {
				t.Fatal("overlap")
			}
			var got [16]byte
			for i := 0; i < len(raw); i += 16 {
				pos = unpackWave(rom, pos, got[:])
				if !bytes.Equal(got[:], raw[i:i+16]) {
					t.Fatalf("offset %d block %d", start, i/16)
				}
			}
		}
	}
}

func TestNative3PCMTables(t *testing.T) {
	for i, lvl := range nativePCMLevels {
		if player3[0x1000+i] != lvl.nr50 || player3[0x1100+i] != lvl.nr51 {
			t.Fatalf("level %d got (%02x,%02x) want (%02x,%02x)", i, player3[0x1000+i], player3[0x1100+i], lvl.nr50, lvl.nr51)
		}
	}
	for i, step := range nativeDPCMSteps {
		if int(player3[0x1090+i]) != nativeMuLaw[i] {
			t.Fatalf("mu-law code %d got %d want %d", i, player3[0x1090+i], nativeMuLaw[i])
		}
		if int8(player3[0x1080+i]) != int8(step) {
			t.Fatalf("step %d got %d want %d", i, int8(player3[0x1080+i]), step)
		}
	}
}

// Decode independently of the encoder's path selection. Legacy mode 2
// has no mask and always uses relative levels.
func decodedNativeLevel(data []byte, sample, previous int, hybrid bool) int {
	pos := sample / 2
	absolute := false
	if hybrid {
		tick := sample / nativeDPCMSamplesPerTick
		group := sample % nativeDPCMSamplesPerTick / nativeGroupSamples
		absolute = data[tick*nativeDPCMBytesPerTick]&(0x80>>group) != 0
		pos += tick + 1
	}
	code := data[pos] >> (4 * (1 - sample%2)) & 15
	if absolute {
		return nativeMuLaw[code]
	}
	return previous + nativeDPCMSteps[code]
}

func TestNativeMixerCorrection(t *testing.T) {
	// Read both registers from the embedded player independently of the LUT.
	mix := func(volume, routing byte) int {
		sum := 0
		for channel := range 8 {
			if routing&(1<<channel) != 0 {
				sum += 1 + int(volume>>(channel/4*4)&7)
			}
		}
		return sum
	}
	var ideal, measured pcmResponse
	for from := range ideal {
		for to := range ideal[from] {
			vol := player3[0x1000+to]
			a := mix(vol, player3[0x1100+from])
			b := mix(vol, player3[0x1100+to])
			ideal[from][to] = float64(to)
			measured[from][to] = float64(6*a+222*b) / 228
			if b != to || math.Abs(measured[from][to]-nativePCMTransition[from][to]) > 1e-12 {
				t.Fatalf("mixer mismatch %d -> %d", from, to)
			}
		}
	}
	const ticks = 60
	target := make([]float64, ticks*nativeDPCMSamplesPerTick)
	errorPower := func(response *pcmResponse) float64 {
		data := make([]byte, ticks*nativeDPCMBytesPerTick)
		encodeHybridTicks(target, data, response)
		prev := nativePCMTop / 2
		var sum float64
		for i, want := range target {
			next := decodedNativeLevel(data, i, prev, true)
			d := measured[prev][next] - want
			sum += d * d
			prev = next
		}
		return sum / float64(len(target))
	}
	var before, after float64
	for _, amp := range []float64{4, 18} {
		for _, hz := range []float64{220, 440, 1000, 2200} {
			for i := range target {
				target[i] = 21 + amp*math.Sin(2*math.Pi*hz*float64(i)/audioRate)
			}
			a, b := errorPower(&ideal), errorPower(&nativePCMTransition)
			t.Logf("%.0f Hz amplitude %.0f: RMS %.5f -> %.5f (%+.3f dB SNR)", hz, amp, math.Sqrt(a), math.Sqrt(b), 10*math.Log10(a/b))
			before += a
			after += b
		}
	}
	t.Logf("combined SNR change %+.3f dB", 10*math.Log10(before/after))
	if !(after < before) {
		t.Error("mixer correction did not reduce total error power")
	}
}

func TestNativeDPCMAudioQuality(t *testing.T) {
	for _, hz := range []float64{220, 440, 1000, 2200} {
		pcm := make([]byte, 2*audioRate)
		for i := range audioRate {
			v := byte(math.Round(128 + 85*math.Sin(2*math.Pi*hz*float64(i)/audioRate)))
			pcm[2*i], pcm[2*i+1] = v, v
		}
		ticks := (audioRate + nativeDPCMSamplesPerTick - 1) / nativeDPCMSamplesPerTick
		w := encodeNativeDPCM(pcm, ticks)
		lvl := nativePCMTop / 2
		levels := make([]int, 0, ticks*nativeDPCMSamplesPerTick)
		for i := range ticks * nativeDPCMSamplesPerTick {
			lvl = decodedNativeLevel(w.raw, i, lvl, true)
			levels = append(levels, lvl)
		}
		var s2, c2, sc, sy, cy, yy float64
		for i := audioRate / 4; i < audioRate-100; i++ {
			ph := 2 * math.Pi * hz * float64(i) / audioRate
			s, c := math.Sin(ph), math.Cos(ph)
			y := float64(levels[i]) - 21
			s2 += s * s
			c2 += c * c
			sc += s * c
			sy += s * y
			cy += c * y
			yy += y * y
		}
		det := s2*c2 - sc*sc
		a := (sy*c2 - cy*sc) / det
		b := (cy*s2 - sy*sc) / det
		sig := a*sy + b*cy
		db := 10 * math.Log10(sig/(yy-sig))
		if math.IsNaN(db) || (hz <= 1000 && db < 20) || (hz > 1000 && db < 11) {
			t.Errorf("%.0f Hz DPCM SNR %.2f dB", hz, db)
		}
		t.Logf("%.0f Hz DPCM %.2f dB", hz, db)
	}
}

func TestNativeCH3AudioQuality(t *testing.T) {
	for _, hz := range []float64{220, 440, 1000, 2200} {
		pcm := make([]byte, 2*audioRate)
		for i := range audioRate {
			v := byte(math.Round(128 + 85*math.Sin(2*math.Pi*hz*float64(i)/audioRate)))
			pcm[2*i], pcm[2*i+1] = v, v
		}
		nBytes := 60 * 64
		packed := nativePCM(pcm, nBytes)
		samples := make([]int, 0, 2*nBytes)
		for i := 0; i < nBytes; i += 16 {
			var block [32]int
			for j := range 16 {
				b := packed[i+j]
				block[2*j] = int(b >> 4)
				block[2*j+1] = int(b & 0x0f)
			}
			for j := range 32 {
				samples = append(samples, block[(j+1)%32])
			}
		}
		targetRate := 128 * gbFPSConst
		var s2, c2, sc, sy, cy, yy float64
		for i := len(samples) / 4; i < len(samples)-32; i++ {
			ph := 2 * math.Pi * hz * float64(i) / targetRate
			s, c := math.Sin(ph), math.Cos(ph)
			y := float64(samples[i]) - 7.5
			s2 += s * s
			c2 += c * c
			sc += s * c
			sy += s * y
			cy += c * y
			yy += y * y
		}
		det := s2*c2 - sc*sc
		a := (sy*c2 - cy*sc) / det
		b := (cy*s2 - sy*sc) / det
		sig := a*sy + b*cy
		db := 10 * math.Log10(sig/(yy-sig))
		if math.IsNaN(db) || db < 15 {
			t.Errorf("%.0f Hz CH3 SNR %.2f dB (< 15 dB)", hz, db)
		}
		t.Logf("%.0f Hz CH3 %.2f dB", hz, db)
	}
}

func TestLimitDPCMSlopeAndTruncatedFade(t *testing.T) {
	const maxStep = 14.0 / (nativePCMTop / 2.0)
	// Gentle wave stays below maxStep and should remain unchanged.
	gentle := make([]float64, 4*nativeDPCMSamplesPerTick)
	for i := range gentle {
		gentle[i] = 0.4 * math.Sin(2*math.Pi*220*float64(i)/audioRate)
	}
	gentleOrig := append([]float64(nil), gentle...)
	limitDPCMSlope(gentle)
	for i := range gentle {
		if math.Abs(gentle[i]-gentleOrig[i]) > 1e-9 {
			t.Fatalf("gentle wave modified at %d: got %v want %v", i, gentle[i], gentleOrig[i])
		}
	}

	// Steep step transition must be bounded by maxStep.
	steep := make([]float64, 4*nativeDPCMSamplesPerTick)
	for i := range steep {
		if (i/4)%2 == 0 {
			steep[i] = -0.95
		} else {
			steep[i] = 0.95
		}
	}
	limitDPCMSlope(steep)
	for i := 1; i < len(steep); i++ {
		if diff := math.Abs(steep[i] - steep[i-1]); diff > maxStep+1e-6 {
			t.Fatalf("slope exceeded maxStep at %d: %v > %v", i, diff, maxStep)
		}
	}

	// Truncated fade: len(src) > totalSamples and len(src) < totalSamples.
	pcm := make([]byte, 2*audioRate)
	for i := range audioRate {
		v := byte(math.Round(128 + 100*math.Sin(2*math.Pi*440*float64(i)/audioRate)))
		pcm[2*i], pcm[2*i+1] = v, v
	}
	decodeLast := func(w *waveStream) int {
		lvl := nativePCMTop / 2
		for i := range len(w.raw) / nativeDPCMBytesPerTick * nativeDPCMSamplesPerTick {
			lvl = decodedNativeLevel(w.raw, i, lvl, true)
		}
		return lvl
	}
	shortW := encodeNativeDPCM(pcm, 20) // 20*154 = 3080 < 9198
	if last := decodeLast(shortW); abs8(last-nativePCMTop/2) > 2 {
		t.Fatalf("truncated DPCM did not fade to mid-level: got %d", last)
	}
	longW := encodeNativeDPCM(pcm[:2*3000], 30) // 3000 < 30*154
	if last := decodeLast(longW); abs8(last-nativePCMTop/2) > 2 {
		t.Fatalf("short-source DPCM did not fade to mid-level: got %d", last)
	}
}
