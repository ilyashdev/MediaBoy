"""Run existing MediaBoy checks. Detailed logs stay under build/checks."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
SRC = ROOT / "src"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--suite", choices=["all", "video", "native", "dmg", "none"], default="all")
    parser.add_argument("--assemble", action="store_true", help="rebuild the chosen embedded player with RGBDS")
    parser.add_argument("--build", action="store_true", help="build the application and CLI")
    parser.add_argument("--codec", default="tvp", choices=["tvp", "native3", "dmg", "tvp-dmg"])
    parser.add_argument("--audio-codec", default="dpcm", choices=["dpcm", "ch3"])
    parser.add_argument("--clip", type=Path, help="encode a clip and verify the resulting ROM")
    parser.add_argument("--rom", type=Path, help="verify an existing ROM instead of encoding")
    parser.add_argument("--core", type=Path, default=ROOT / "build/v3/sameboy_libretro.dll")
    parser.add_argument("--refreshes", type=int, help="capture length for an existing ROM")
    parser.add_argument("--audit", action="store_true", help="run existing 24 fps center crop audit")
    parser.add_argument("--baseline", type=Path)
    parser.add_argument("--auto-detail", action="store_true")
    args = parser.parse_args()
    if args.suite == "none" and not (args.build or args.clip or args.rom):
        parser.error("select a suite, build, clip or ROM")
    if args.assemble and args.rom:
        parser.error("--assemble cannot update a previously built ROM")
    if args.refreshes is not None and args.refreshes < 1:
        parser.error("--refreshes must be positive")
    if args.baseline:
        args.audit = True
    if args.audit and (not args.clip or args.codec not in ("tvp", "native3")):
        parser.error("audit requires --clip and --codec tvp (or native3)")
    if args.rom and not args.clip and not args.refreshes:
        parser.error("provide --refreshes for the complete ROM plus boot and loop restart")
    if args.auto_detail and (args.rom or not args.clip):
        parser.error("--auto-detail applies when encoding a clip")
    for path in [args.clip, args.rom, args.baseline, args.core if args.clip or args.rom else None]:
        if path and not path.is_file():
            parser.error(f"not a file: {path}")
    base = ROOT / "build/checks"
    base.mkdir(parents=True, exist_ok=True)
    out = base / (args.codec + "-" + uuid.uuid4().hex[:10])
    out.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith("MEDIABOY_")}
    results = {"status": "running", "steps": [], "summary": [],
               "codec": args.codec, "suite": args.suite, "auto_detail": args.auto_detail}
    print(out.relative_to(ROOT), flush=True)

    def save():
        (out / "result.json").write_text(json.dumps(results, indent=2), encoding="utf-8")

    def run(name, *cmd, expected=()):
        start = time.monotonic()
        path = out / (name+".log")
        with path.open("wb") as log:
            rc = subprocess.run(cmd, cwd=SRC, env=env, stdout=log, stderr=subprocess.STDOUT).returncode
        data = path.read_text(encoding="utf-8", errors="replace")
        missing = [test for test in expected if f"--- PASS: {test} (" not in data]
        results["steps"].append(dict(name=name, seconds=round(time.monotonic()-start,1),
                                     exit=rc, missing=missing))
        save()
        if rc or missing:
            print("\n".join(data.splitlines()[-12:])[-1400:], file=sys.stderr)
            raise RuntimeError(f"{name} failed, see {path}" + (f" missing {missing}" if missing else ""))
        print(f"{name} OK ({results['steps'][-1]['seconds']}s)", flush=True)
        return data

    try:
        if args.assemble:
            dmg = args.codec in ("dmg", "tvp-dmg")
            player = ROOT / "player"
            folder = SRC / "internal/video"
            def rgbds(name):
                local = player / (name + ".exe")
                return local if os.name == "nt" and local.exists() else name
            if dmg:
                run("assemble", rgbds("rgbasm"), "-o", out / "player.o", folder / "dmg.asm")
                run("link", rgbds("rgblink"), "-o", out / "player.bin", out / "player.o")
                (folder / "dmg.bin").write_bytes((out / "player.bin").read_bytes())
            else:
                for suffix, defs in [("", ["-D", "V3"]), ("_ch3", ["-D", "V3", "-D", "CH3"])]:
                    run("assemble" + suffix, rgbds("rgbasm"), *defs, "-o", out / f"player{suffix}.o", player / "native_probe.asm")
                    run("link" + suffix, rgbds("rgblink"), "-o", out / f"player{suffix}.bin", out / f"player{suffix}.o")
                    (folder / f"native3{suffix}.bin").write_bytes((out / f"player{suffix}.bin").read_bytes())
        if args.suite != "none":
            cmd = ["go", "test", "-count=1", "./..." if args.suite == "all" else "./internal/video"]
            if args.suite in ("dmg","native"):
                cmd.extend(["-run", "^TestDMG" if args.suite=="dmg" else "^Test(Native|Hybrid|DMG)"])
            run("tests", *cmd)
        rom = args.rom.resolve() if args.rom else None
        exe = out / ("MediaBoy.exe" if os.name == "nt" else "MediaBoy")
        if args.build or (args.clip and not rom):
            run("build", "go","build","-o",exe,".")
            if os.name == "nt":
                run("launcher", "go","build","-o",out/"MediaBoy.com","./cmd/launcher")
        if args.clip:
            clip = args.clip.resolve()
            if not rom:
                audio_args = ["-audio-codec", args.audio_codec] if args.codec in ("tvp", "native3") else []
                data = run("encode", out/"MediaBoy.com" if os.name=="nt" else exe,
                           "video",clip,"-o",out,"-name","Video","-codec",args.codec,
                           "-fps","24","-quality","75","-max-mb","8","-scaling","bilinear",
                           *audio_args,
                           *(["-auto-detail"] if args.auto_detail else []))
                rom = out / ("Video.gb" if args.codec in ("dmg", "tvp-dmg") else "Video.gbc")
                results["summary"].extend(line for line in data.splitlines()
                                          if " frames, quality" in line or "Trimmed to " in line)
            if not args.refreshes:
                duration = run("duration","ffprobe","-v","error","-show_entries",
                               "format=duration","-of","csv=p=0",clip)
                args.refreshes = int(float(duration.strip())*60)+600
        if rom:
            results["rom"] = str(rom)
            dmg = args.codec in ("dmg", "tvp-dmg")
            display = out/"display.txt"
            run("sameboy",sys.executable,ROOT/"tools/sameboy_check.py",args.core.resolve(),rom,
                str(args.refreshes),display,*(["--dmg"] if dmg else []))
            if dmg:
                env.update(MEDIABOY_DMG_ROM=str(rom), MEDIABOY_DMG_DISPLAY=str(display))
                tests = ["TestDMGExport"]
            else:
                env.update(MEDIABOY_V3_ROM=str(rom), MEDIABOY_SAMEBOY=str(display))
                tests = ["TestNative3Export"]
            if args.audit:
                tests.append("TestNativeFullAudit")
                env.update(MEDIABOY_CLIP=str(clip), MEDIABOY_AUDIT_DIR=str(out/"audit"))
                if args.baseline:
                    env["MEDIABOY_AUDIT_BASELINE"]=str(args.baseline.resolve())
            data = run("verify","go","test","-v","-count=1","./internal/video","-run",
                       "^("+"|".join(tests)+")$",expected=tests)
            results["summary"].extend(re.sub(r"^.*?\.go:\d+: ", "", s.strip())
                                      for s in data.splitlines() if re.search(
                                      r"matched \d+|ROM end|average .*tiles|RGB SSE|peak HDMA|frames by raster",s))
        results["status"]="ok"
        print("\n".join(results["summary"]))
    except (OSError, ValueError, RuntimeError) as err:
        results.update(status="failed",error=str(err))
        print(err,file=sys.stderr)
        return 1
    finally:
        save()
    return 0


if __name__ == "__main__":
    sys.exit(main())
