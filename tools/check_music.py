"""Check a six-second 440/2050/940 Hz music ROM across bank switches and a loop."""
import math
import sys
import tempfile
from array import array
from pathlib import Path
from sameboy_check import run


def check(core, rom, dmg):
    frames = 720
    samples = array("h")
    with tempfile.TemporaryDirectory() as work:
        run(core, rom, frames, Path(work) / "frames.txt", dmg=dmg,
            capture_audio=samples.frombytes)
    # SameBoy exports one stereo pair per two dots. Boot and partially
    # flushed audio batches make the total length a poor rate estimate.
    mono = [sum(samples[i:i+128]) for i in range(0,len(samples)-127,128)]
    rate = 2097152 / 64
    window = int(rate / 5)
    tones = (440, 2050, 940)
    hits = []
    for pos in range(0, len(mono) - window, window):
        chunk = mono[pos:pos + window]
        energy = sum(x*x for x in chunk)
        label, best = 0, 0.1
        for hz in tones:
            factor = 2 * math.cos(2 * math.pi * hz / rate)
            u = v = 0
            for x in chunk:
                u, v = x + factor*u - v, u
            power = 2*(u*u + v*v - factor*u*v) / max(1, energy*window)
            if power > best:
                label, best = hz, power
        hits.append(label)
    print("Detected tones per 200 ms:", hits)
    for start in range(len(hits)-33):
        if all(hits[start+10*k:start+10*k+9].count(hz) >= (7 if k < 3 else 3)
               for k, hz in enumerate((*tones, tones[0]))):
            return
    raise SystemExit("Expected three two-second tones and restart")


if __name__ == "__main__":
    check(sys.argv[1], sys.argv[2], "--dmg" in sys.argv[3:])
