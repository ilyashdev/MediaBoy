package video

import (
	"math"
	"sync"
)

var (
	cgbDisplayOnce sync.Once
	cgbDisplayLUT  [32768][3]uint8
	cgbInverseLUT  [64 * 64 * 64]uint16
)

func rgbTo555(c [3]int) uint16 {
	return uint16(c[0]>>3) | uint16(c[1]>>3)<<5 | uint16(c[2]>>3)<<10
}

func from555(v uint16) [3]int {
	r := int(v&31)*8 + int(v&31)/4
	g := int((v>>5)&31)*8 + int((v>>5)&31)/4
	b := int((v>>10)&31)*8 + int((v>>10)&31)/4
	return [3]int{r, g, b}
}

func initCGBDisplay() {
	cgbDisplayOnce.Do(func() {
		for v := range 32768 {
			r := math.Pow(float64(v&31)/31.0, 2.2)
			g := math.Pow(float64((v>>5)&31)/31.0, 2.2)
			b := math.Pow(float64((v>>10)&31)/31.0, 2.2)
			dr := (26*r + 4*g + 2*b) / 32.0
			dg := (24*g + 8*b) / 32.0
			db := (6*r + 4*g + 22*b) / 32.0
			cgbDisplayLUT[v] = [3]uint8{
				uint8(min(255, max(0, int(math.Round(255.0*math.Pow(dr, 1.0/2.2)))))),
				uint8(min(255, max(0, int(math.Round(255.0*math.Pow(dg, 1.0/2.2)))))),
				uint8(min(255, max(0, int(math.Round(255.0*math.Pow(db, 1.0/2.2)))))),
			}
		}
		for r6 := range 64 {
			r8 := r6*4 + 2
			rl := math.Pow(float64(r8)/255.0, 2.2)
			for g6 := range 64 {
				g8 := g6*4 + 2
				gl := math.Pow(float64(g8)/255.0, 2.2)
				for b6 := range 64 {
					b8 := b6*4 + 2
					bl := math.Pow(float64(b8)/255.0, 2.2)
					// Approximate inverse of the linear CGB color matrix.
					eb := min(1, max(0, (32.0*bl-6.0*rl-4.0*gl)/22.0))
					eg := min(1, max(0, (32.0*gl-8.0*eb)/24.0))
					er := min(1, max(0, (32.0*rl-4.0*eg-2.0*eb)/26.0))
					cr := min(31, max(0, int(math.Round(31.0*math.Pow(er, 1.0/2.2)))))
					cg := min(31, max(0, int(math.Round(31.0*math.Pow(eg, 1.0/2.2)))))
					cb := min(31, max(0, int(math.Round(31.0*math.Pow(eb, 1.0/2.2)))))
					best, bestErr := uint16(cr|cg<<5|cb<<10), 1<<30
					for dr := -2; dr <= 2; dr++ {
						rr := cr + dr
						if rr < 0 || rr > 31 {
							continue
						}
						for dg := -2; dg <= 2; dg++ {
							gg := cg + dg
							if gg < 0 || gg > 31 {
								continue
							}
							for db := -2; db <= 2; db++ {
								bb := cb + db
								if bb < 0 || bb > 31 {
									continue
								}
								cand := uint16(rr | gg<<5 | bb<<10)
								d := cgbDisplayLUT[cand]
								e := nativeError(r8-int(d[0]), g8-int(d[1]), b8-int(d[2]))
								if e < bestErr {
									best, bestErr = cand, e
								}
							}
						}
					}
					cgbInverseLUT[(r6<<12)|(g6<<6)|b6] = best
				}
			}
		}
	})
}

func cgbDisplayColor(c [3]int) [3]int {
	initCGBDisplay()
	d := cgbDisplayLUT[rgbTo555(c)]
	return [3]int{int(d[0]), int(d[1]), int(d[2])}
}

func cgbSnapColor(r, g, b int) [3]int {
	initCGBDisplay()
	r = min(255, max(0, r))
	g = min(255, max(0, g))
	b = min(255, max(0, b))
	seed := cgbInverseLUT[((r>>2)<<12)|((g>>2)<<6)|(b>>2)]
	cr, cg, cb := int(seed&31), int((seed>>5)&31), int((seed>>10)&31)
	best, bestErr := seed, 1<<30
	for dr := -1; dr <= 1; dr++ {
		rr := cr + dr
		if rr < 0 || rr > 31 {
			continue
		}
		for dg := -1; dg <= 1; dg++ {
			gg := cg + dg
			if gg < 0 || gg > 31 {
				continue
			}
			for db := -1; db <= 1; db++ {
				bb := cb + db
				if bb < 0 || bb > 31 {
					continue
				}
				cand := uint16(rr | gg<<5 | bb<<10)
				d := cgbDisplayLUT[cand]
				e := nativeError(r-int(d[0]), g-int(d[1]), b-int(d[2]))
				if e < bestErr {
					best, bestErr = cand, e
				}
			}
		}
	}
	return from555(best)
}

func snapChannelColor(r, g, b int, lcd bool) [3]int {
	if lcd {
		return cgbSnapColor(r, g, b)
	}
	return [3]int{int(gbvp3Snap[r]), int(gbvp3Snap[g]), int(gbvp3Snap[b])}
}

func evalPalette(pal [32][3]int, lcd bool) [32][3]int {
	if !lcd {
		return pal
	}
	for i, c := range pal {
		pal[i] = cgbDisplayColor(c)
	}
	return pal
}
