# MediaBoy

<img src="logo.png" alt="MediaBoy" width="96" align="left" />

MediaBoy is a desktop app and CLI tool that turns photos, GIFs, videos and music into real
**Game Boy / Game Boy Color ROMs**. It wraps the [GBDK-2020](https://github.com/gbdk-2020/gbdk-2020)
toolchain for still images and music, and plays full-motion video on real hardware with
**TVP (Tile Video Player)** as the default engine for CGB and DMG, alongside the legacy
**GBVP3** player derived from [GBVideoPlayer2](https://github.com/LIJI32/GBVideoPlayer2).

![platform](https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-blue)
![license](https://img.shields.io/badge/license-MIT-green)

## Contents

- [Features](#features)
  - [TVP settings](#tvp-settings)
- [Getting the dependencies](#getting-the-dependencies)
- [Usage](#usage)
- [Command line](#command-line)
  - [Video contrast and sharpness](#video-contrast-and-sharpness)
- [Building from source](#building-from-source)
- [Project layout](#project-layout)
- [TVP: how tile video works](#tvp-how-tile-video-works)
- [GBVP3: how video works](#gbvp3-how-video-works)
- [Support the author](#support-the-author)
- [Development](#development)
- [License](#license)
- [Credits](#credits)

## Features

- **Image -> ROM**: crop, downscale and convert a photo to a CGB ROM. HiColor
  mode squeezes ~288 colours per frame via per-scanline palette swaps. The same
  ROM also runs on an original (non-colour) Game Boy, falling back to a grayscale
  copy of the picture. Press **START** to print on a Game Boy Printer; the image
  feeds out on screen in step with the print as it happens.
- **Image gallery**: bundle several pictures into one ROM with Left/Right switching.
  Each image carries its own grayscale copy used both for the original-GB fallback
  and for **START**-to-print on the Game Boy Printer, so any image in the gallery
  can be printed, repeatedly, on both GB and GBC.
- **GIF / Video -> ROM**: convert an animated GIF or any `ffmpeg`-readable video
  into a full-motion video ROM played by **TVP** (default for both GIF and
  video, CGB or DMG) or **GBVP3** (selectable via `-codec gbvp3` or the codec
  menu, see below). The encoder is native Go, multithreaded across CPU cores,
  no external tools needed. Includes audio (for video), fps presets
  (12/15/20/24/30/60, or custom/fractional rates like 12.5 in Video), quality
  in percent, a live estimate of the ROM and cartridge size before compiling,
  and a per-ROM size cap (1-8 MB) with trim / fit / split options, where fit
  holds the whole clip at the best quality the size allows.
- **TVP (Tile Video Player, GBC)**: default video engine for Game Boy Color with
  160x144 tile playback and selectable audio: **Hybrid DPCM / μ-law** (4-bit
  DPCM + μ-law on NR50+NR51, 43 levels at 9198 Hz, default) or **Standard CH3 Wave**
  (`-audio-codec ch3`, 4-bit Wave RAM at ~7645 Hz with dictionary compression
  and a higher video tile budget; also used automatically for GIFs and
  muted/silent videos for up to 127 video tiles/frame). Uses adaptive tile
  training, one-frame lookahead, dynamic mid-frame palette splits
  (`-raster auto|off|max`), up to 10 sprites, sub-tile scrolling, and
  single-refresh cadence (e.g. 2-3-2-3 for 24 fps).
- **TVP DMG (Game Boy, 4 shades)**: exports `.gb` ROMs with CH3 audio for the
  original Game Boy at up to 19.9 fps (higher rates are resampled to keep
  playback speed). Uses adaptive tone mapping, edge-aware dithering, shared VRAM
  caching, and row-delta map compression (`-codec tvp-dmg`, trim only).
- **Auto detail**: adapts contrast and sharpening per frame using the contrast
  and sharpness sliders as reference strengths, smoothing across similar frames
  and resetting on scene cuts (`-auto-detail`).
- **Music -> ROM**: a playlist player with cover art, title, track number,
  play/pause, elapsed time and a progress bar. PCM uses Hybrid 4-bit DPCM / μ-law
  compression (`-dpcm`, default on) over NR50 and NR51 for 43 output levels
  (instead of 8), noise-shaped, at up to 16384 Hz on CGB; tracks play one after
  another. MIDI and audio can also become chiptune.

### TVP settings

- **Quality** (`-quality`, 30-100%, default 75%): controls how aggressively the
  encoder reuses tiles from previous frames. Higher values keep more detail and
  reduce shimmer, at the cost of a larger ROM.
- **Extra colors** (`-raster auto|off|max`, default `auto`): swaps palette entries
  mid-frame on GBC. `auto` adds splits when ROM space allows, `off` keeps a
  single 32-color palette per frame for a smaller ROM and faster encoding, and
  `max` uses splits on every frame for richer colors.
- **Real screen colors** (`-lcd`): on GBC, adjusts colors for a real Game Boy
  Color LCD (leave off for standard emulators). On DMG, lifts dark midtones for
  a non-backlit Game Boy screen.
- **Smooth gradients** (`-ordered`, GBC): adds subtle ordered dithering on flat
  gradients to reduce banding, making fine detail slightly softer.
- **Softer color matching** (`-near-palette`, GBC): reuses colors within one
  RGB555 step between frames to save ROM space with minimal color shift.
- **Audio codec** (`-audio-codec hybrid|ch3`, GBC, default `hybrid`, aliases `dpcm`
  and `nr50+nr51`): `hybrid` uses 43-level 4-bit DPCM + μ-law at 9198 Hz (fixed
  size, up to 90 video tiles/frame). `ch3` uses standard CH3 Wave RAM at ~7645 Hz
  with dictionary compression (smaller audio, up to 127 video tiles/frame;
  automatically used for GIFs and muted/silent videos).
- **Compact audio** (`-near-audio`, GBC with `-audio-codec ch3`): allows 1-step
  rounding on 4-bit CH3 audio samples to compress audio further; may add faint hiss.

## Getting the dependencies

MediaBoy needs two external tools: the **GBDK-2020** toolchain (`lcc` + its
bundled SDCC C compiler) and **FFmpeg** (`ffmpeg`/`ffprobe`). No host C
compiler (gcc/clang) is needed to build ROMs — only to build MediaBoy itself
from source.

On startup MediaBoy checks for all of them (saved *GBDK Home*, the local
`deps/` folder, common install locations and `PATH`) and, if something is
missing, offers to install just the missing parts:

- **GBDK** is always installed locally into `deps/` next to the app (or
  `~/.config/MediaBoy/deps` when that folder is not writable). It is never
  installed system-wide.
- **ffmpeg** can be installed either **system-wide** with the OS package
  manager (apt / dnf / pacman / zypper via a password prompt, winget on
  Windows, Homebrew on macOS) or **locally** into `deps/`. An ffmpeg that is
  already on `PATH` is simply used.

The check can be reopened any time with **Dependencies** in the top-right
corner of the window, and turned off at startup from the same dialog.

## Usage

1. Pick a category in the toolbar (Image, Video, Music) and use its
   **Open…** / **Add Song…** button to load a file.
2. Adjust crop / settings; for video pick the frame rate, max ROM size and
   quality. Settings are grouped into collapsible sections — click a section
   header to fold it (the state is remembered between launches).
3. Click **Compile ROM**. The finished `.gb` / `.gbc` lands in the `out/` folder
   (build intermediates are cleaned up automatically). Use **Open output folder**
   to jump there.
4. Run the ROM in an emulator (BGB, SameBoy, Emulicious, …) or flash it to a
   cartridge.

## Command line

Every conversion also runs without the GUI. With no arguments MediaBoy opens
the window; with a command it converts and exits:

```bash
MediaBoy image photo.jpg                          # -> out/photo.gbc
MediaBoy gallery a.jpg b.png c.jpg -name trip     # -> out/trip.gbc
MediaBoy gif cat.gif -quality 60 -letterbox
MediaBoy gif cat.gif -codec gbvp3 -quality 60 -letterbox
MediaBoy video clip.mp4 -fps 24 -auto-detail -fit quality
MediaBoy video clip.mp4 -codec tvp -raster max -lcd -max-mb 4
MediaBoy video clip.mp4 -codec tvp -audio-codec ch3 -near-audio -max-mb 4
MediaBoy video clip.mp4 -codec tvp-dmg -fps 12.5 -max-mb 4
MediaBoy video clip.mp4 -codec gbvp3 -fps 15 -max-mb 4 -fit split -o roms
MediaBoy music *.mp3 -target gb -cover cover.png
MediaBoy deps -install local                      # fetch GBDK / ffmpeg
```

`MediaBoy help <command>` lists a command's options (crop, dithering,
quality, frame rate, ROM size, what to do when it doesn't fit, …). Options may
come before or after the files. Progress goes to stderr, the paths of the
written ROMs to stdout; the exit code is 0 on success, 1 when the conversion
failed and 2 for a wrong command line. GBDK is looked up the same way as in the
GUI (including the GBDK Home it saved), or given with `-gbdk DIR`.

On Windows the release ships `MediaBoy.com` next to `MediaBoy.exe`. The
`.exe` is a GUI program, which a terminal would not wait for; typing
`MediaBoy ...` in `cmd` or PowerShell runs the `.com` (it comes first in
`PATHEXT`), a small console program that runs the `.exe`, waits for it and
passes on its output and exit code. Keep both files in the same folder.
Built from source, it is `go build -o MediaBoy.com ./cmd/launcher`.

### Video contrast and sharpness

In the Video editor's Image tab, enable **Preview 160x144** to see the scaled
frame before video compression. Turn it off to edit the crop. Contrast (default
15) adjusts midtones with a fixed curve. Sharpness (default 55) enhances luma
edges after scaling. Both controls range from 0 to 100 (0 disables them). The
CLI options are `-contrast` and `-sharpness`.

## Building from source

Requirements: Go 1.26+, a C compiler (CGO is required by Fyne), and the
platform OpenGL/dev headers.

```bash
cd src
go build .      # produces the MediaBoy binary
go run .        # run without building
```

- **Windows**: MinGW-w64 (gcc).
- **Linux**: `sudo apt install gcc libgl1-mesa-dev xorg-dev libwayland-dev libxkbcommon-dev libgtk-3-dev`.
- **macOS**: Xcode command-line tools.

Prebuilt binaries for Windows, Linux and macOS are attached to each
[release](../../releases).

## Project layout

```
player/
  native_probe.asm        TVP CGB player source (rgbds)
  video3.asm              GBVP3 player source (rgbds)
src/
  main.go                 entry point
  cmd/launcher/           MediaBoy.com, the Windows console front end
  internal/
    core/                 shared types, config, color helpers
    imaging/              image ops, dithering, tilemaps, conversion pipeline
    ffmpeg/               ffmpeg/ffprobe wrappers (audio decode, probing)
    deps/                 GBDK + ffmpeg auto-download
    gbdk/                 GBDK C/asset export, compiler driver, vendored libs
    music/                music player ROM export (PCM + chiptune)
    pcm/                  idle-DAC mixer model and hybrid DPCM/μ-law encoder
    video/                TVP (CGB and DMG) and GBVP3 encoders, dmg.asm,
                          video import, and embedded player binaries
    ui/                   Fyne UI
    cli/                  command line (MediaBoy <command> ...)
```

## TVP: how tile video works

TVP (Tile Video Player) renders standard 8x8 background tiles instead of
rewriting SCY on every scanline, giving sharp edges on both Game Boy Color and
original Game Boy:

- **CGB tile cache.** The encoder trains a 272-tile dictionary for the clip and
  uses the remaining 240 VRAM slots as a dynamic cache updated over GDMA during
  VBlank and HBlank, with 4-mode tile compression (raw, row dictionary, plane,
  XOR-plane).
- **Mid-frame colors and sprites.** Up to 3 raster palette splits rewrite
  subpalettes mid-frame, up to 10 hardware sprites patch the worst remaining tiles,
  and sub-tile scrolling stabilizes camera pans.
- **DMG mode.** On original Game Boy, TVP alternates between two 128-tile VRAM
  pages, keeps a shared tile cache when frames last 4+ LCD refreshes, and
  compresses tilemap updates with 6-bit row-delta masks.
- **Audio.** GBC defaults to Hybrid DPCM / μ-law at 9198 Hz (or optional 4-bit CH3
  Wave RAM at ~7645 Hz with dictionary compression, also used for GIFs and
  muted/silent videos). DMG uses 4-bit CH3 PCM at about 7645 Hz.

To rebuild the embedded TVP players with [rgbds](https://rgbds.gbdev.io) 1.0:

```bash
rgbasm -D V3 -o native3.o player/native_probe.asm
rgblink -o src/internal/video/native3.bin native3.o

rgbasm -D V3 -D CH3 -o native3_ch3.o player/native_probe.asm
rgblink -o src/internal/video/native3_ch3.bin native3_ch3.o

rgbasm -o dmg.o src/internal/video/dmg.asm
rgblink -o src/internal/video/dmg.bin dmg.o
```

## GBVP3: how video works

GBVP3 keeps GBVideoPlayer2's rendering trick and timing: the player races the
LCD beam and rewrites the scroll register 20 times per scanline, so every
8-pixel strip picks one of 256 colour combinations from 32 colours per frame.
What GBVP3 changes is how the picture is stored:

- **Per-line memory.** Each of the 288 lines (two interlaced fields) has its
  own slot in WRAM, so a line is coded against what it showed in the previous
  frame (GBVP2 could only code against the line above). Freed CPU time allows
  up to 9 changed strips per line instead of 3.
- **Runs.** A block of unchanged lines costs 3 bytes; the player reads their
  "no change" ops from a table in ROM, with no cost per line on screen.
- **Palettes.** Colours are fitted with k-means and rounded to what the CGB can
  show; a frame keeps the previous palette when a new one is barely better,
  which saves 64 bytes and keeps unchanged lines exact.
- **Quality.** A strip is left as it was while it is no worse than the best
  match by more than the quality's tolerance. The scale goes down to 30 %.
- **Fitting.** "Fit by lowering the quality" encodes the clip once, steering
  the quality frame by frame against a plan from a measuring pass, so the
  whole clip fills the chosen ROM size at a nearly constant quality.
- **Estimate before compiling.** The Export tab encodes in the background
  after every change and shows the ROM and cartridge size; the encode is
  deterministic, so Compile then just writes that ROM.
- **Audio.** Mono, 4 bits per sample at 9198 Hz (one sample per scanline): the
  speaker sums the left and right master volumes, giving 15 levels. The encoder
  compresses the dynamics and noise-shapes the quantisation. Half the size of
  GBVP2's audio.

On a typical clip this fits about twice as much video into the same ROM as
GBVP2 (at the default quality, ~20 s instead of ~10 s in 1 MB, ~165 s instead
of ~80 s in 8 MB).

The encoder is `src/internal/video/gbvp3enc.go` (stream format at the top) and
`gbvp3audio.go`; the player is `player/video3.asm`. The built player ROM,
`src/internal/video/video3.gbc`, is checked in, so building MediaBoy needs no
Game Boy assembler. To change the player, rebuild it with
[rgbds](https://rgbds.gbdev.io) 1.0:

```bash
cd player
rgbasm -o video3.o video3.asm
rgblink -o ../src/internal/video/video3.gbc video3.o
```

`go test ./internal/video/` checks the stream against a simulation of the
player, including its per-line cycle budget.

## Support the author

If you liked this and find it useful, you can leave me a donation:
- USDT Ton: UQD4OjiKEpHUsM2ssZMzC21X3xwkMqRUNOyj66qigxg1Eb6M
- USDT Trc20: TWJPz26hsh2h55Lm3QHdtgUBWZYLhCTXcm

## Development

MediaBoy is developed partially with the help of AI agents.

## License

MediaBoy is released under the **MIT License** (see [`LICENSE`](LICENSE)).
It derives from GBVideoPlayer2 (MIT) and uses GBDK-2020 (GPLv2 with Linking Exception)
and FFmpeg (LGPL/GPL); full third-party notices are in
[`THIRD_PARTY.md`](THIRD_PARTY.md).

## Credits

- [GBDK-2020](https://github.com/gbdk-2020/gbdk-2020) — Game Boy Development Kit.
- [GBVideoPlayer2](https://github.com/LIJI32/GBVideoPlayer2) by Lior Halphon —
  the full-motion video technique and player GBVP3 is built on.
- [rgbds](https://rgbds.gbdev.io) — the assembler for the player.
- [FFmpeg](https://ffmpeg.org) — media decoding.
- [Fyne](https://fyne.io) — the GUI toolkit.
