"""Compare two verified Native v3 or DMG ROMs with a center-cropped clip.

Requires NumPy, ffmpeg, ffprobe and SameBoy. Both ROMs must use the same
source, FPS and codec with no trimming. Start is the zero-based LCD enable
refresh (subtract the initial white refresh from the CGB check.py start).
"""
import argparse
import csv
from pathlib import Path
import subprocess

import numpy as np

from sameboy_check import run


def source(clip, fps):
    size = subprocess.check_output([
        "ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries",
        "stream=width,height", "-of", "csv=p=0", clip], text=True)
    w, h = map(int, size.strip().split(","))
    k = min(w // 160, h // 144)
    if k < 1:
        raise ValueError("use a source at least 160x144")
    vf = f"fps={fps},crop={160*k}:{144*k}:{(w-160*k)//2}:{(h-144*k)//2}:exact=1,scale=160:144:flags=area"
    data = subprocess.check_output(["ffmpeg", "-v", "error", "-i", clip, "-vf", vf,
                                    "-pix_fmt", "rgb24", "-f", "rawvideo", "-"])
    return np.frombuffer(data, np.uint8).reshape(-1, 144, 160, 3)


def measure(a, b, prev):
    x, y = [z @ [.299, .587, .114] for z in (a, b)]
    # Signed gradient residual at smooth source boundaries, in screen coordinates.
    # Includes natural edges within the smoothness threshold; does not infer SCX.
    seam = interior = edges = hits = ns = ni = 0
    for axis in (0, 1):
        dx, dy = [np.diff(t, axis=axis).swapaxes(0, axis) for t in (x, y)]
        border = np.arange(1, len(dx)+1)[:, None] % 8 == 0
        flat = np.abs(dx) <= 8
        residual = np.abs(dy-dx)
        seam += residual[flat & border].sum()
        interior += residual[flat & ~border].sum()
        ns += (flat & border).sum()
        ni += (flat & ~border).sum()
        edge = np.abs(dx) >= 48
        edges += edge.sum()
        hits += (edge & (dy*np.sign(dx) >= 24)).sum()
    chroma = np.abs((a-b)-(x-y)[:, :, None]).mean()
    static = delta = 0
    if prev is not None:
        mask = np.abs(a-prev[0]).sum(2) <= 6
        static = mask.sum()
        delta = np.abs(b-prev[1])[mask].sum()/3
    x, y = [z.reshape(18, 8, 20, 8).transpose(0, 2, 1, 3).reshape(-1, 64) for z in (x, y)]
    u, v = x.mean(1), y.mean(1)
    ssim = ((2*u*v+6.5025)*(2*((x*y).mean(1)-u*v)+58.5225) /
            ((u*u+v*v+6.5025)*(x.var(1)+y.var(1)+58.5225))).mean()
    return ssim, chroma, seam, ns, interior, ni, hits, edges, delta, static


def compare(args, video, rom, label):
    rate = (4194304 / 70224) / args.fps
    n = len(video)
    dmg = args.codec in ("dmg", "tvp-dmg")
    if rate < (3 if dmg else 2):
        raise ValueError("comparison requires one encoded picture per input frame")
    ticks = (np.arange(n)*round(n*rate)//n if dmg else
             np.floor(np.arange(n)*rate+0.5).astype(int))
    start = args.start if args.start is not None else (89 if dmg else 193)
    indices = set(ticks+start+1)
    frames = []

    def capture(i, rgb):
        if i in indices:
            frames.append(rgb)

    run(args.core, rom, max(indices).item()+1, args.out/(label+".crc"), dmg, capture)
    if len(frames) != n:
        raise RuntimeError("incomplete SameBoy capture")
    shown = np.array(frames, dtype=np.uint8).reshape(video.shape)
    if dmg:
        shown[:] = shown[:, :, :, 1:2].copy()
    rows = []
    prev = None
    for i in range(n):
        a, b = video[i].astype(float), shown[i].astype(float)
        rows.append(measure(a, b, prev))
        prev = a, b
    with (args.out/(label+".csv")).open("w", newline="") as out:
        writer = csv.writer(out)
        writer.writerow("frame,ssim,chroma_mae,seam_sum,seam_n,inside_sum,inside_n,hits,edges,static_sum,static_n".split(","))
        writer.writerows((i, *row) for i, row in enumerate(rows))
    z = np.array(rows)
    totals = z.sum(0)
    print(label, rom.name, n, "frames", "SSIM %.5f p1 %.5f" % (z[:, 0].mean(), np.percentile(z[:, 0], 1)),
          "chroma %.3f" % z[:, 1].mean() if not dmg else "",
          *(f"{name} {totals[j]/totals[j+1]:.5f}" if totals[j+1] else f"{name} n/a"
            for j, name in zip((2, 4, 6, 8), ("seam", "inside", "edge_recall", "static"))), flush=True)
    return shown, z[:, 0]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("clip", type=Path)
    parser.add_argument("before", type=Path)
    parser.add_argument("after", type=Path)
    parser.add_argument("--codec", choices=["dmg", "tvp-dmg", "tvp", "native3"], required=True)
    parser.add_argument("--fps", type=float, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--core", type=Path, default=Path("build/v3/sameboy_libretro.dll"))
    parser.add_argument("--start", type=int)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=True)
    video = source(args.clip, args.fps)
    old, a = compare(args, video, args.before, "before")
    new, b = compare(args, video, args.after, "after")
    picks = sorted(set([int(b.argmin()), int((b-a).argmin()), int((b-a).argmax()),
                        *np.linspace(0, len(b)-1, 5, dtype=int)]))
    print("Source | before | after, frames", *picks)
    sheet = np.concatenate([np.concatenate([v[i] for v in (video, old, new)], axis=1)
                            for i in picks])
    subprocess.run(["ffmpeg", "-y", "-v", "error", "-f", "rawvideo", "-pixel_format", "rgb24",
                    "-video_size", f"480x{len(sheet)}", "-i", "-", "-frames:v", "1",
                    args.out/"frames.png"], input=sheet.tobytes(), check=True)


if __name__ == "__main__":
    main()
