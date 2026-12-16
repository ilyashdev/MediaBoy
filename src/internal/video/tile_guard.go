package video

import (
	"context"
	"image"
)

type tileScreen [144][160][3]int

// Compare all overlapping 8x8 windows touched by an edit. Coordinates
// are in screen space, so a nonzero scroll also affects the window set.
func localStructure(src image.Image, screen *tileScreen, x, y int) float64 {
	var sum float64
	for v := max(0, (y-4)&^3); v <= min(y+7, 136); v += 4 {
		for u := max(0, (x-4)&^3); u <= min(x+7, 152); u += 4 {
			var a, b, aa, bb, ab float64
			for j := v; j < v+8; j++ {
				for k := u; k < u+8; k++ {
					p, q := rgbAt(src, k, j), screen[j][k]
					l := float64(299*p[0]+587*p[1]+114*p[2]) / 1000
					r := float64(299*q[0]+587*q[1]+114*q[2]) / 1000
					a += l
					b += r
					aa += l * l
					bb += r * r
					ab += l * r
				}
			}
			const c1, c2 = 6.5025 * 64 * 64, 58.5225 * 63
			sum += (2*a*b + c1) * (2*(ab-a*b/64) + c2) / ((a*a + b*b + c1) * (aa + bb - (a*a+b*b)/64 + c2))
		}
	}
	return sum
}

func tileBoundary(src image.Image, screen *tileScreen, x, y int) int {
	total := 0
	edge := func(x, y, u, v int) {
		if u < 0 || v < 0 || u >= 160 || v >= 144 {
			return
		}
		a, b := rgbAt(src, x, y), rgbAt(src, u, v)
		cost := 0
		for k := range 3 {
			d := a[k] - b[k]
			if abs8(d) > 16 {
				return
			}
			cost += abs8(screen[y][x][k] - screen[v][u][k] - d)
		}
		total += cost
	}
	for j := range 8 {
		edge(x+j, y, x+j, y-1)
		edge(x+j, y+7, x+j, y+8)
		edge(x, y+j, x-1, y+j)
		edge(x+7, y+j, x+8, y+j)
	}
	return total
}

func tileDrift(src, other image.Image, screen, neighbor *tileScreen, x, y int) int {
	total := 0
	for v := y; v < y+8; v++ {
		for u := x; u < x+8; u++ {
			a, b := rgbAt(src, u, v), rgbAt(other, u, v)
			if abs8(a[0]-b[0])+abs8(a[1]-b[1])+abs8(a[2]-b[2]) > 6 {
				continue
			}
			for k := range 3 {
				total += abs8(screen[v][u][k] - neighbor[v][u][k])
			}
		}
	}
	return total
}

// Replay proposed edits in display order. The previous neighbor includes
// accepted changes, the next one is still the unmodified baseline.
func guardTileEdits(ctx context.Context, frames []image.Image, ref []nativeFrame, pics []cgbPicture, dict []probeTile, seq []sequenceFrame, lcd bool, edits []tileEdit) []tileEdit {
	if len(edits) == 0 {
		return nil
	}
	v := make([]probeVariant, 512*4)
	copy(v, probeVariants(dict))
	var screens [3]tileScreen
	render := func(i int) {
		p := &pics[i]
		copy(v[4*p.cursor:], probeVariants(p.tiles))
		s := &screens[i%3]
		*s = renderNativeScreen(&p.cells, v, &p.fx, p.writes, ref[i].palette[0])
		if lcd {
			for y := range s {
				for x, c := range s[y] {
					s[y][x] = cgbDisplayColor(c)
				}
			}
		}
	}
	render(0)
	dst := edits[:0]
	var tiles [512]probeTile
	copy(tiles[:], dict)
	for i, p := range pics {
		if ctx.Err() != nil {
			return nil
		}
		copy(tiles[p.cursor:], p.tiles)
		if i+1 < len(pics) {
			render(i + 1)
		}
		if len(edits) == 0 {
			break
		}
		if edits[0].frame != i {
			continue
		}
		s := &screens[i%3]
		rows := buildRowPalettesWrites(ref[i].palette[0], p.writes, image.Point{}, lcd)
		for len(edits) > 0 && edits[0].frame == i {
			e := edits[0]
			edits = edits[1:]
			x, y := e.index%32*8-int(p.fx.sx&7), e.index/32*8-int(p.fx.sy)
			quality := func() (int, int, float64) {
				drift := 0
				if i > 0 && !seq[i].cut {
					drift += tileDrift(frames[i], frames[i-1], s, &screens[(i+2)%3], x, y)
				}
				if i+1 < len(pics) && !seq[i+1].cut {
					drift += tileDrift(frames[i], frames[i+1], s, &screens[(i+1)%3], x, y)
				}
				return tileBoundary(frames[i], s, x, y), drift, localStructure(frames[i], s, x, y)
			}
			seam, drift, ssim := quality()
			var old [64][3]int
			tile := tiles[tileID(e.pair)]
			flip := []int{0, 7, 56, 63}[e.pair[1]>>5]
			for j := range old {
				px, py := x+j%8, y+j/8
				old[j] = s[py][px]
				s[py][px] = rows[py][int(e.pair[1]&7)*4+int(tile.pixel(j^flip))]
			}
			a, b, c := quality()
			if a <= seam && b <= drift && c >= ssim {
				dst = append(dst, e)
			} else {
				for j, rgb := range old {
					s[y+j/8][x+j%8] = rgb
				}
			}
		}
	}
	return dst
}
