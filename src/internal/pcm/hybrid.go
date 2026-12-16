// Package pcm models the idle-DAC mixer and encodes hybrid sample groups.
package pcm

import (
	"math"
	"math/bits"
	"sort"
)

const Top = 42

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// Inverse mu-law with mu=3 at 16 points including both endpoints, rounded to the
// NR50+NR51 grid. Exact silence is represented by a zero DPCM step.
var MuLaw = func() (levels [16]int) {
	const mu = 3.0
	for i := range levels {
		y := float64(2*i)/15 - 1
		x := math.Copysign(math.Expm1(math.Abs(y)*math.Log1p(mu))/mu, y)
		levels[i] = int(math.Round((1 + x) * Top / 2))
	}
	return
}()

var Steps = [16]int{0, 1, -1, 2, -2, 3, -3, 4, 0, -4, 6, -6, 9, -9, 14, -14}

type Level struct{ NR50, NR51 byte }

var Levels = func() (t [Top + 1]Level) {
	type side struct{ vol, chans int }
	sides := map[int]side{0: {0, 0}}
	for c := 4; c >= 1; c-- {
		for v := 7; v >= 0; v-- {
			sides[(v+1)*c] = side{v, c}
		}
	}
	lefts := make([]int, 0, len(sides))
	for l := range sides {
		lefts = append(lefts, l)
	}
	sort.Ints(lefts)
	for lvl := range t {
		best := -1
		for _, l := range lefts {
			sl := sides[l]
			sr, ok := sides[lvl-l]
			if !ok || (best >= 0 && abs(l-(lvl-l)) >= abs(best-(lvl-best))) {
				continue
			}
			best = l
			t[lvl] = Level{
				NR50: byte(sl.vol<<4 | sr.vol),
				NR51: byte(((1<<sl.chans)-1)<<4 | (1<<sr.chans - 1)),
			}
		}
	}
	return t
}()

type Response [Top + 1][Top + 1]float64

// Mixer integrates the old routing under the new volume for the fraction
// of one sample between NR50 and NR51 writes. Pan Docs AUDVOL/AUDTERM.
func Mixer(skew float64) (out Response) {
	for from, prev := range Levels {
		left := bits.OnesCount8(prev.NR51 >> 4)
		right := bits.OnesCount8(prev.NR51 & 15)
		for to, next := range Levels {
			transient := left*(1+int(next.NR50>>4&7)) + right*(1+int(next.NR50&7))
			out[from][to] = float64(to) + skew*float64(transient-to)
		}
	}
	return
}

func aWeight(f float64) float64 {
	f2 := f * f
	ra := 12194.0 * 12194 * f2 * f2 /
		((f2 + 20.6*20.6) * math.Sqrt((f2+107.7*107.7)*(f2+737.9*737.9)) * (f2 + 12194.0*12194))
	return ra * 1.2589
}

func levinson(r []float64) []float64 {
	p := len(r) - 1
	a := make([]float64, p+1)
	a[0] = 1
	e := r[0]
	for i := 1; i <= p; i++ {
		acc := r[i]
		for j := 1; j < i; j++ {
			acc += a[j] * r[i-j]
		}
		k := -acc / e
		prev := append([]float64(nil), a...)
		for j := 1; j < i; j++ {
			a[j] = prev[j] + k*prev[i-j]
		}
		a[i] = k
		e *= 1 - k*k
	}
	return a[1:]
}

func ShapingFilter(rate float64) []float64 {
	const order, bins, shrink = 6, 2048, 0.9
	var r [order + 1]float64
	for b := range bins {
		f := (float64(b) + 0.5) / bins * rate / 2
		w := aWeight(f)
		w *= w
		for k := range r {
			r[k] += w * math.Cos(2*math.Pi*f*float64(k)/rate)
		}
	}
	a := levinson(r[:])
	g := 1.0
	for k := range a {
		g *= shrink
		a[k] *= g
	}
	return a
}

type shaper struct {
	h    []float64
	errs [6]float64
}

func (s *shaper) target(t float64) float64 {
	for k, c := range s.h {
		t += c * s.errs[k]
	}
	return t
}

func (s *shaper) put(q, u float64) {
	copy(s.errs[1:], s.errs[:])
	s.errs[0] = max(-1, min(1, q-u))
}

// Encoder is copied by value to score alternative paths for the same group.
type Encoder struct {
	sh    shaper
	level int
}

func NewEncoder(rate float64, level int) Encoder {
	return Encoder{level: level, sh: shaper{h: ShapingFilter(rate)}}
}

// Group encodes an even number of targets, high nibble first.
func (p *Encoder) Group(t []float64, dst []byte, absolute bool, response *Response) float64 {
	var total float64
	for i, v := range t {
		u := p.sh.target(v)
		best, bestCost := 0, math.MaxFloat64
		for n, d := range Steps {
			l := p.level + d
			if absolute {
				l = MuLaw[n]
			} else if n == 8 || l < 0 || l > Top {
				continue
			}
			e := response[p.level][l] - u
			cost := e * e
			if cost >= bestCost {
				continue
			}
			if !absolute && i+1 < len(t) {
				ahead := math.MaxFloat64
				for m, d2 := range Steps {
					if l2 := l + d2; m != 8 && l2 >= 0 && l2 <= Top {
						e2 := response[l][l2] - t[i+1]
						ahead = min(ahead, e2*e2)
					}
				}
				cost += ahead
			}
			if cost < bestCost {
				best, bestCost = n, cost
			}
		}
		// Prediction follows the integer ASM decoder. Only the distortion
		// and noise feedback use the time-averaged mixer output.
		previous := p.level
		if absolute {
			p.level = MuLaw[best]
		} else {
			p.level += Steps[best]
		}
		output := response[previous][p.level]
		p.sh.put(output, u)
		err := output - v
		total += err * err
		if i%2 == 0 {
			dst[i/2] = byte(best) << 4
		} else {
			dst[i/2] |= byte(best)
		}
	}
	return total
}

// Absolute also tries direct quantization when coarse mu-law steps
// overload the error feedback. Restore the filter for the next group.
func (p *Encoder) Absolute(t []float64, dst []byte, response *Response) float64 {
	direct := *p
	cost := p.Group(t, dst, true, response)
	direct.sh.h = nil
	var buf [16]byte
	alt := direct.Group(t, buf[:], true, response)
	if alt < cost {
		direct.sh.h = p.sh.h
		*p = direct
		copy(dst, buf[:len(t)/2])
		return alt
	}
	return cost
}
