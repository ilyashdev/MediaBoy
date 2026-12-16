package video

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"

	"MediaBoy/internal/ffmpeg"
	"MediaBoy/internal/imaging"
)

func auditPalette(f *simFrame, y int) [32][3]int {
	if f.raster == nil {
		return f.palette[min(1, y/64)]
	}
	p := f.palette[0]
	for _, w := range f.raster {
		if y >= 16+int(w[0]&120) {
			g := int(w[0] & 7)
			for j := range 4 {
				p[g*4+j] = color555(w[1+2*j:])
			}
		}
	}
	return p
}

// Counterfactuals for one frame, keeping the actual palette split, scroll
// and sprites. First allow arbitrary patterns with the assigned palette,
// then allow any one of the eight palettes per cell. The lower bounds are
// diagnostic: arbitrary patterns would exceed the player's upload limit.
func paletteBounds(f *simFrame, raw []byte) (actual, fixed, best, pool int64, ideal *image.RGBA) {
	ideal = image.NewRGBA(image.Rect(0, 0, 160, 144))
	sx, sy := int(f.fx[0]), int(f.fx[1])
	for y0 := -sy; y0 < 144; y0 += 8 {
		for x0 := -sx; x0 < 160; x0 += 8 {
			var costs [8]int
			var indices [8][64]int
			for y := max(0, y0); y < min(y0+8, 144); y++ {
				pal := auditPalette(f, y)
				for x := max(0, x0); x < min(x0+8, 160); x++ {
					p := 4 * (y*160 + x)
					src := [3]int{int(raw[p]), int(raw[p+1]), int(raw[p+2])}
					c := simPixel(f, x, y)
					err := dist3(c, src)
					actual += int64(err)
					id := int(f.fields[0][y][x])
					if id >= 32 {
						fixed += int64(err)
						best += int64(err)
						pool += int64(err)
						continue
					}
					low := 1 << 30
					for g := range 8 {
						score, win := 1<<30, 0
						for j := 4 * g; j < 4*g+4; j++ {
							if e := dist3(src, pal[j]); e < score {
								score, win = e, j
							}
						}
						indices[g][(y-y0)*8+x-x0] = win
						costs[g] += score
						if g == id/4 {
							fixed += int64(score)
						}
						low = min(low, score)
					}
					pool += int64(low)
				}
			}
			g := 0
			for i := range costs {
				if costs[i] < costs[g] {
					g = i
				}
			}
			best += int64(costs[g])
			for y := max(0, y0); y < min(y0+8, 144); y++ {
				for x := max(0, x0); x < min(x0+8, 160); x++ {
					c := auditPalette(f, y)[indices[g][(y-y0)*8+x-x0]]
					if f.fields[0][y][x] >= 32 {
						c = simPixel(f, x, y)
					}
					ideal.SetRGBA(x, y, color.RGBA{byte(c[0]), byte(c[1]), byte(c[2]), 255})
				}
			}
		}
	}
	return
}

// Hypothetical prefetch: give the largest residuals 16 or 32 extra
// patterns without evictions. Keep the actual palette, split and sprites.
// This estimates opportunity only, not the cost of staging those tiles.
func prefetchPotential(f *simFrame, raw []byte, ideal *image.RGBA) (float64, float64, float64) {
	var gain [21 * 19]int
	var src, shown, target [144][160]float64
	cell := func(x, y int) int { return (y+int(f.fx[1]))/8*21 + (x+int(f.fx[0]))/8 }
	for y := range 144 {
		for x := range 160 {
			p := 4 * (y*160 + x)
			a := [3]int{int(raw[p]), int(raw[p+1]), int(raw[p+2])}
			b := simPixel(f, x, y)
			c := rgbAt(ideal, x, y)
			gain[cell(x, y)] += dist3(a, b) - dist3(a, c)
			l := func(v [3]int) float64 { return .299*float64(v[0]) + .587*float64(v[1]) + .114*float64(v[2]) }
			src[y][x], shown[y][x], target[y][x] = l(a), l(b), l(c)
		}
	}
	order := make([]int, len(gain))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return gain[order[i]] > gain[order[j]] })
	var rank [21 * 19]int
	for i, k := range order {
		rank[k] = i
	}
	score := func(n int) float64 {
		for y := range 144 {
			for x := range 160 {
				if rank[cell(x, y)] < n {
					shown[y][x] = target[y][x]
				}
			}
		}
		s, k := ssim8(&src, &shown)
		return s / float64(k)
	}
	return score(16), score(32), score(len(rank))
}

type auditFrame struct {
	rgbError                                   int64
	distinct                                   int
	index, tiles, end, edges, still            int
	ssim, seams, inner, drift, missing, chroma float64
}

func auditNativeFrame(seq []simFrame, data []byte, m *auditFrame) {
	const size = 160 * 144 * 4
	i := m.index
	f := &seq[i]
	var a, b [144][160]float64
	var count [2]int
	var sum [2]int
	var lost, drift, chroma int
	var seen [32768]bool
	for y := range 144 {
		for x := range 160 {
			p := i*size + 4*(y*160+x)
			c := simPixel(f, x, y)
			a[y][x] = .299*float64(data[p]) + .587*float64(data[p+1]) + .114*float64(data[p+2])
			b[y][x] = .299*float64(c[0]) + .587*float64(c[1]) + .114*float64(c[2])
			dr, dg, db := c[0]-int(data[p]), c[1]-int(data[p+1]), c[2]-int(data[p+2])
			m.rgbError += int64(dr*dr + dg*dg + db*db)
			id := (c[0] >> 3) | ((c[1] >> 3) << 5) | ((c[2] >> 3) << 10)
			if !seen[id] {
				m.distinct++
				seen[id] = true
			}
			chroma += abs8(dr-dg) + abs8(db-dg)
			if i > 0 && abs8(int(data[p])-int(data[p-size]))+abs8(int(data[p+1])-int(data[p+1-size]))+abs8(int(data[p+2])-int(data[p+2-size])) <= 6 {
				prev := simPixel(&seq[i-1], x, y)
				for j := range 3 {
					drift += abs8(c[j] - prev[j])
				}
				m.still++
			}
			for axis := range 2 {
				u, w := x-1+axis, y-axis
				if u < 0 || w < 0 {
					continue
				}
				delta := a[y][x] - a[w][u]
				if math.Abs(delta) >= 40 {
					m.edges++
					if (b[y][x]-b[w][u])*delta < delta*delta/2 {
						lost++
					}
				}
				q := i*size + 4*(w*160+u)
				left := simPixel(f, u, w)
				err := 0
				for j := range 3 {
					diff := int(data[p+j]) - int(data[q+j])
					if abs8(diff) > 16 {
						err = -1
						break
					}
					err += abs8(c[j] - left[j] - diff)
				}
				if err >= 0 {
					group := 0
					if axis == 0 && (x+int(f.fx[0]))%8 == 0 || axis == 1 && (y+int(f.fx[1]))%8 == 0 {
						group = 1
					}
					sum[group] += err
					count[group] += 3
				}
			}
		}
	}
	ss, n := ssim8(&a, &b)
	m.ssim = ss / float64(n)
	m.seams = float64(sum[1]) / float64(max(1, count[1]))
	m.inner = float64(sum[0]) / float64(max(1, count[0]))
	m.drift = float64(drift) / float64(max(1, 3*m.still))
	m.missing = float64(lost) / float64(max(1, m.edges))
	m.chroma = float64(chroma) / (2 * 160 * 144)
}

// TestNativeFullAudit compares a 24 fps center crop against actual ROM
// output. Set MEDIABOY_CLIP, MEDIABOY_V3_ROM and MEDIABOY_AUDIT_DIR.
func TestNativeFullAudit(t *testing.T) {
	path, src, dir := os.Getenv("MEDIABOY_V3_ROM"), os.Getenv("MEDIABOY_CLIP"), os.Getenv("MEDIABOY_AUDIT_DIR")
	if dir == "" || path == "" || src == "" {
		t.Skip("set audit inputs")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var metrics []auditFrame
	seq := probeDecodeTrace(t, rom, nil, func(end, tiles int) {
		metrics = append(metrics, auditFrame{index: len(metrics), tiles: tiles, end: end})
	})
	size, err := ffmpeg.ProbeFrameSize(src)
	if err != nil {
		t.Fatal(err)
	}
	r := imaging.AutoGBCropRect(image.Rectangle{Max: size})
	vf := fmt.Sprintf("fps=24,crop=%d:%d:%d:%d:exact=1,scale=160:144:flags=area", r.Dx(), r.Dy(), r.Min.X, r.Min.Y)
	data, err := exec.Command("ffmpeg", "-v", "error", "-i", src, "-vf", vf, "-f", "rawvideo", "-pix_fmt", "rgba", "-").Output()
	const stride = 160 * 144 * 4
	if err != nil || len(data) != stride*len(seq) {
		t.Fatalf("source %d vs %d: %v", len(data)/stride, len(seq), err)
	}
	parallelCells(len(seq), true, func(i int) { auditNativeFrame(seq, data, &metrics[i]) })
	logColorStats(t, metrics, "current")
	if baseline := os.Getenv("MEDIABOY_AUDIT_BASELINE"); baseline != "" {
		compareNativeTail(t, baseline, dir, data, seq, metrics)
	}
	out, err := os.Create(filepath.Join(dir, "frames.csv"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(out, "frame,seconds,ssim,tiles,end,scx,scy,seam,interior,edges,lost,still,drift,chroma")
	for i, m := range metrics {
		fmt.Fprintf(out, "%d,%.4f,%.6f,%d,%d,%d,%d,%.4f,%.4f,%d,%.5f,%d,%.4f,%.4f\n", i, float64(i)/24, m.ssim, m.tiles, m.end, seq[i].fx[0], seq[i].fx[1], m.seams, m.inner, m.edges, m.missing, m.still, m.drift, m.chroma)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	picks := map[int]bool{}
	for kind := range 6 {
		rank := append([]auditFrame(nil), metrics...)
		score := func(m auditFrame) float64 {
			switch kind {
			case 0, 1:
				return -m.ssim
			case 2:
				return m.seams - m.inner
			case 3:
				if m.edges >= 1000 {
					return m.missing
				}
			case 4:
				if m.still >= 8000 {
					return m.drift
				}
			case 5:
				return m.chroma
			}
			return -1
		}
		sort.SliceStable(rank, func(i, j int) bool { return score(rank[i]) > score(rank[j]) })
		var chosen []int
		for _, m := range rank {
			close := false
			for _, i := range chosen {
				if kind != 0 && abs8(m.index-i) < 48 {
					close = true
					break
				}
			}
			if close {
				continue
			}
			chosen = append(chosen, m.index)
			picks[m.index] = true
			if len(chosen) == 12 {
				break
			}
		}
		t.Log(kind, chosen)
	}
	out, err = os.Create(filepath.Join(dir, "bounds.csv"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(out, "frame,actual,fixed,best,pool,plus16,plus32,ideal")
	for i := range seq {
		if !picks[i] {
			continue
		}
		raw := data[i*stride : (i+1)*stride]
		actual, fixed, best, pool, ideal := paletteBounds(&seq[i], raw)
		if actual < fixed || fixed < best || best < pool {
			t.Fatal("invalid bounds", i)
		}
		s16, s32, idealSSIM := prefetchPotential(&seq[i], raw, ideal)
		fmt.Fprintf(out, "%d,%d,%d,%d,%d,%.6f,%.6f,%.6f\n", i, actual, fixed, best, pool, s16, s32, idealSSIM)
		board := image.NewRGBA(image.Rect(0, 0, 480, 144))
		for y := range 144 {
			copy(board.Pix[y*board.Stride:][:640], raw[y*640:][:640])
			copy(board.Pix[y*board.Stride+1280:][:640], ideal.Pix[y*640:][:640])
			for x := range 160 {
				c := simPixel(&seq[i], x, y)
				board.SetRGBA(160+x, y, color.RGBA{byte(c[0]), byte(c[1]), byte(c[2]), 255})
			}
		}
		file, err := os.Create(filepath.Join(dir, fmt.Sprintf("%d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(file, board); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// Keep the old selection fixed, but check for new outliers and regressions
// outside it too. Both ROMs must cover the exact same source timeline.
func compareNativeTail(t *testing.T, path, dir string, raw []byte, seq []simFrame, metrics []auditFrame) {
	t.Helper()
	rom, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var prior []auditFrame
	old := probeDecodeTrace(t, rom, nil, func(end, tiles int) {
		prior = append(prior, auditFrame{index: len(prior), end: end, tiles: tiles})
	})
	if len(old) != len(seq) {
		t.Fatalf("frame count changed %d -> %d", len(old), len(seq))
	}
	for i := range seq {
		if old[i].count != seq[i].count {
			t.Fatalf("timing changed at frame %d", i)
		}
	}
	parallelCells(len(old), true, func(i int) { auditNativeFrame(old, raw, &prior[i]) })
	logColorStats(t, prior, "baseline")
	file, err := os.Create(filepath.Join(dir, "comparison.csv"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(file, "frame,seconds,old_ssim,new_ssim,old_tiles,new_tiles,old_seam,new_seam,old_drift,new_drift,old_chroma,new_chroma,old_lost,new_lost")
	for i, a := range prior {
		b := metrics[i]
		fmt.Fprintf(file, "%d,%.4f,%.8f,%.8f,%d,%d,%.4f,%.4f,%.4f,%.4f,%.4f,%.4f,%.5f,%.5f\n", i, float64(i)/24, a.ssim, b.ssim, a.tiles, b.tiles, a.seams, b.seams, a.drift, b.drift, a.chroma, b.chroma, a.missing, b.missing)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	rows := max(1, len(seq)/100)
	for _, name := range []string{"before", "after", "regressions", "gains"} {
		score := func(i int) float64 {
			a, b := prior[i].ssim, metrics[i].ssim
			switch name {
			case "before":
				return a
			case "after":
				return b
			case "regressions":
				return b - a
			default:
				return a - b
			}
		}
		rank := make([]int, len(seq))
		for i := range rank {
			rank[i] = i
		}
		sort.SliceStable(rank, func(i, j int) bool { return score(rank[i]) < score(rank[j]) })
		improved := 0
		for _, i := range rank[:rows] {
			if metrics[i].ssim > prior[i].ssim {
				improved++
			}
		}
		t.Logf("%s: first #%d %.5f -> %.5f, %d/%d improved", name, rank[0], prior[rank[0]].ssim, metrics[rank[0]].ssim, improved, rows)
		for _, i := range rank[:min(len(rank), max(12, rows))] {
			board := image.NewRGBA(image.Rect(0, 0, 480, 144))
			for y := range 144 {
				start := (i*144 + y) * 640
				copy(board.Pix[y*board.Stride:][:640], raw[start:start+640])
				for j, f := range []*simFrame{&old[i], &seq[i]} {
					for x := range 160 {
						c := simPixel(f, x, y)
						board.SetRGBA(160*(j+1)+x, y, color.RGBA{byte(c[0]), byte(c[1]), byte(c[2]), 255})
					}
				}
			}
			out, err := os.Create(filepath.Join(dir, fmt.Sprintf("compare-%d.png", i)))
			if err != nil {
				t.Fatal(err)
			}
			if err := png.Encode(out, board); err != nil {
				t.Fatal(err)
			}
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func logColorStats(t *testing.T, metrics []auditFrame, label string) {
	var rgb int64
	var count, peak int
	for _, m := range metrics {
		rgb += m.rgbError
		count += m.distinct
		peak = max(peak, m.distinct)
	}
	t.Logf("%s RGB SSE %d, distinct visible colors %.3f, peak %d", label, rgb, float64(count)/float64(len(metrics)), peak)
}
