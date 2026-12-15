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

func TestDetailSlot(t *testing.T) {
	var cur probeMap
	// The old ring pointer would evict 272 and 273. Preserve the active
	// range, and never leave a gap between initialized and newly loaded tiles.
	for i := range 160 {
		cur[i] = [2]byte{byte(16 + i), 8}
	}
	if pos := detailSlot(&cur, 512, 80); pos != 432 {
		t.Fatal(pos)
	}
	if pos := detailSlot(&cur, 300, 80); pos > 300 {
		t.Fatal(pos)
	}
	if pos := detailSlot(&cur, 272, 96); pos != 272 {
		t.Fatal(pos)
	}
	if detailLimit(68, 4, 50000, 500000) <= 68 || detailLimit(68, 4, -50000, 500000) != 68 || detailLimit(68, 4, 50000, 100) != 68 {
		t.Fatal("unexpected detail allocation")
	}
}

// TestSceneDetail evaluates identical source indices in both exports.
// Rank by the previous encode alone, before inspecting any improvements.
func TestSceneDetail(t *testing.T) {
	src, dir := os.Getenv("MEDIABOY_CLIP"), os.Getenv("MEDIABOY_SCENES")
	if src == "" || dir == "" {
		t.Skip("set MEDIABOY_CLIP and MEDIABOY_SCENES")
	}
	size, err := ffmpeg.ProbeFrameSize(src)
	if err != nil {
		t.Fatal(err)
	}
	r := imaging.AutoGBCropRect(image.Rectangle{Max: size})
	for _, tag := range []string{"focus", "wide", "compact"} {
		t.Run(tag, func(t *testing.T) {
			fps, h := 24, 90
			filter := "scale=160:90:flags=area"
			if tag == "focus" {
				h = 144
				filter = fmt.Sprintf("crop=%d:%d:%d:%d:exact=1,scale=160:144:flags=area", r.Dx(), r.Dy(), r.Min.X, r.Min.Y)
			}
			if tag == "compact" {
				fps = 15
			}
			visual := os.Getenv("MEDIABOY_VISUAL") != ""
			prefixNew := "Scene_"
			if visual {
				prefixNew = "Visual_"
			}
			base := "Audio_"
			if os.Getenv("MEDIABOY_HYBRID") != "" {
				base, prefixNew = "Visual_", "Hybrid_"
			}
			if os.Getenv("MEDIABOY_V3_COMPARE") != "" {
				base, prefixNew = "V2_", "V3_"
			}
			seq := make([][]simFrame, 2)
			for i, prefix := range []string{base, prefixNew} {
				rom, err := os.ReadFile(filepath.Join(dir, prefix+tag+".gbc"))
				if err != nil {
					t.Fatal(err)
				}
				seq[i] = probeDecode(t, rom, nil)
			}
			if len(seq[0]) != len(seq[1]) {
				t.Fatalf("frame count %d -> %d", len(seq[0]), len(seq[1]))
			}
			n := len(seq[0])
			sourceCount := n
			if visual && tag == "focus" {
				rom, err := os.ReadFile(filepath.Join(dir, "Visual_gb50.gbc"))
				if err != nil {
					t.Fatal(err)
				}
				gb, _, _ := simulateGBVP3(t, rom)
				timeline := simTimeline(gb)
				sources := sourceTimeline(n, float64(fps))
				if len(timeline) == 0 || len(timeline) > len(sources) {
					t.Fatalf("unexpected GBVP3 duration %d vs %d", len(timeline), len(sources))
				}
				n = sources[len(timeline)-1] + 1
				sources = sources[:len(timeline)]
				matched := make([]simFrame, n)
				for k, i := range sources {
					if k == 0 || i != sources[k-1] {
						matched[i] = gb[timeline[k]]
					}
				}
				seq = append(seq, matched)
			}
			stride := 160 * h * 4
			raw, err := exec.Command("ffmpeg", "-v", "error", "-i", src, "-vf", fmt.Sprintf("fps=%d,%s", fps, filter), "-f", "rawvideo", "-pix_fmt", "rgba", "-").Output()
			if err != nil || len(raw) != stride*sourceCount {
				t.Fatalf("source %d vs %d frames: %v", len(raw)/stride, sourceCount, err)
			}
			scores := make([][3]float64, n)
			seams := make([][3]float64, n)
			rank := make([]int, n)
			var avg, low, chroma, drift, edge [3]float64
			var still int
			y0 := (144 - h) / 2
			for i := range n {
				rank[i] = i
				var a, b [144][160]float64
				for y := range h {
					for x := range 160 {
						p := i*stride + 4*(160*y+x)
						a[y][x] = .299*float64(raw[p]) + .587*float64(raw[p+1]) + .114*float64(raw[p+2])
					}
				}
				for j := range seq {
					f := &seq[j][i]
					sum, samples := 0, 0
					// Measure excess RGB steps across tile boundaries only where
					// the original is smooth. Include the hardware scroll phase.
					check := func(x, y, dx, dy int) {
						p := i*stride + 4*(160*y+x)
						q := p - 4*(160*dy+dx)
						a, b := simPixel(f, x, y+y0), simPixel(f, x-dx, y+y0-dy)
						err := 0
						for c := range 3 {
							d := int(raw[p+c]) - int(raw[q+c])
							if abs8(d) > 16 {
								return
							}
							err += abs8(a[c] - b[c] - d)
						}
						sum += err
						samples += 3
					}
					for y := range h {
						for x := range 160 {
							if x > 0 && (x+int(f.fx[0]))%8 == 0 {
								check(x, y, 1, 0)
							}
							if y > 0 && (y+y0+int(f.fx[1]))%8 == 0 {
								check(x, y, 0, 1)
							}
							v := simPixel(f, x, y+y0)
							p := i*stride + 4*(160*y+x)
							dr, dg, db := v[0]-int(raw[p]), v[1]-int(raw[p+1]), v[2]-int(raw[p+2])
							chroma[j] += float64(abs8(dr-dg) + abs8(db-dg))
							if i > 0 && abs8(int(raw[p])-int(raw[p-stride]))+abs8(int(raw[p+1])-int(raw[p+1-stride]))+abs8(int(raw[p+2])-int(raw[p+2-stride])) <= 6 {
								if j == 0 {
									still++
								}
								prev := simPixel(&seq[j][i-1], x, y+y0)
								for c := range 3 {
									drift[j] += float64(abs8(v[c] - prev[c]))
								}
							}
							b[y][x] = .299*float64(v[0]) + .587*float64(v[1]) + .114*float64(v[2])
						}
					}
					for y := 1; y < h; y++ {
						for x := 1; x < 160; x++ {
							e := b[y][x] - a[y][x]
							edge[j] += math.Abs(e-b[y][x-1]+a[y][x-1]) + math.Abs(e-b[y-1][x]+a[y-1][x])
						}
					}
					ss, k := ssimRows(&a, &b, h)
					seams[i][j] = float64(sum) / float64(max(1, samples))
					scores[i][j] = ss / float64(k)
					avg[j] += scores[i][j] / float64(n)
				}
			}
			sort.SliceStable(rank, func(i, j int) bool { return scores[rank[i]][0] < scores[rank[j]][0] })
			cut := max(1, n/10)
			improved := 0
			for _, i := range rank[:cut] {
				if scores[i][1] > scores[i][0] {
					improved++
				} else if scores[i][1] < scores[i][0] {
					t.Logf("worst decile regression #%d %.3fs %.5f -> %.5f", i, float64(i)/float64(fps), scores[i][0], scores[i][1])
				}
				for j := range seq {
					low[j] += scores[i][j] / float64(cut)
				}
			}
			t.Logf("%d frames %.5f -> %.5f, worst decile %.5f -> %.5f (%d/%d improved)", n, avg[0], avg[1], low[0], low[1], improved, cut)
			for j := range seq {
				t.Logf("column %d SSIM %.5f low %.5f stationary RGB drift %.3f chroma MAE %.3f gradient MAE %.3f", j+2, avg[j], low[j], drift[j]/float64(max(1, still)*3), chroma[j]/float64(2*n*h*160), edge[j]/float64(2*n*(h-1)*159))
			}
			worst := append([]int(nil), rank...)
			sort.SliceStable(worst, func(i, j int) bool { return scores[worst[i]][1] < scores[worst[j]][1] })
			var grid [2]float64
			for _, i := range rank[:cut] {
				for j := range grid {
					grid[j] += seams[i][j] / float64(cut)
				}
			}
			t.Logf("minimum %.5f (#%d) -> %.5f (#%d), smooth seam RGB error on old worst decile %.3f -> %.3f", scores[rank[0]][0], rank[0], scores[worst[0]][1], worst[0], grid[0], grid[1])
			rows := min(8, n)
			for _, suffix := range []string{"", "_sample", "_worst", "_remaining"} {
				board := image.NewRGBA(image.Rect(0, 0, 160*(len(seq)+1), rows*h))
				for row := range rows {
					i := row * n / rows
					for k := i + 1; k < (row+1)*n/rows; k++ {
						if scores[k][0] < scores[i][0] {
							i = k
						}
					}
					if suffix == "_worst" || suffix == "_remaining" {
						i = rank[row]
						if suffix == "_remaining" {
							i = worst[row]
						}
						t.Logf("%s #%d %.3fs SSIM %.5f -> %.5f seams %.2f -> %.2f", suffix, i, float64(i)/float64(fps), scores[i][0], scores[i][1], seams[i][0], seams[i][1])
					} else if suffix != "" {
						i = (row*n + n/3) / rows
					} else {
						t.Logf("%.2fs %.4f -> %.4f", float64(i)/float64(fps), scores[i][0], scores[i][1])
					}
					for y := range h {
						copy(board.Pix[(row*h+y)*board.Stride:][:640], raw[i*stride+y*640:][:640])
						for j := range seq {
							for x := range 160 {
								v := simPixel(&seq[j][i], x, y+y0)
								board.SetRGBA((j+1)*160+x, row*h+y, color.RGBA{byte(v[0]), byte(v[1]), byte(v[2]), 255})
							}
						}
					}
				}
				out, err := os.Create(filepath.Join(dir, prefixNew+tag+suffix+".png"))
				if err != nil {
					t.Fatal(err)
				}
				defer out.Close()
				if err := png.Encode(out, board); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
