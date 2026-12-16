"""Run a local SameBoy libretro core with no GUI. No ROM data leaves the process."""
import ctypes as C
import sys
import zlib
from pathlib import Path

ptr, uint, size, boolean = C.c_void_p, C.c_uint, C.c_size_t, C.c_bool


class Game(C.Structure):
    _fields_ = [('path', C.c_char_p), ('data', ptr), ('size', size), ('meta', C.c_char_p)]


class Variable(C.Structure):
    _fields_ = [('key', C.c_char_p), ('value', C.c_char_p)]


def run(library, rom, count, output, dmg=False, capture=None, capture_audio=None):
    core = C.CDLL(str(Path(library).resolve()))
    callbacks = []
    options = {}
    fmt = 0
    directory = str(Path(rom).resolve().parent).encode()
    samples = 0

    def install(name, fn, *signature):
        cb = C.CFUNCTYPE(*signature)(fn)
        callbacks.append(cb)
        getattr(core, 'retro_set_' + name)(cb)

    def env(cmd, data):
        nonlocal fmt
        if cmd == 10:
            fmt = C.cast(data, C.POINTER(uint))[0]
            return fmt == 1
        if cmd in (9, 31):
            C.cast(data, C.POINTER(C.c_char_p))[0] = directory
            return True
        if cmd == 15:
            var = C.cast(data, C.POINTER(Variable))[0]
            if var.key not in options:
                options[var.key] = None
                if dmg and var.key == b'sameboy_model':
                    options[var.key] = b'Game Boy (DMG-CPU B)'
                if b'color_correction' in var.key:
                    options[var.key] = b'disabled'
                if b'frame_blend' in var.key:
                    options[var.key] = b'disabled'
            if options[var.key]:
                var.value = options[var.key]
                return True
        if cmd == 17:
            C.cast(data, C.POINTER(boolean))[0] = False
            return True
        return False

    def audio(data, n):
        nonlocal samples
        samples += n
        if capture_audio is not None:
            capture_audio(C.string_at(data, n * 4))
        return n

    quantize = bytes(i >> 3 for i in range(256))
    frames = []
    def video(data, width, height, pitch):
        if not data:
            if frames:
                frames.append(frames[-1])
            return
        if fmt != 1 or (width, height) != (160, 144):
            return
        raw = C.string_at(data, pitch * height)
        rgb = bytearray(width * height * 3)
        for j in range(3):
            rgb[j::3] = raw[2-j::4] if pitch == 640 else b''.join(
                raw[i*pitch+2-j:i*pitch+640:4] for i in range(height))
        if capture is not None:
            capture(len(frames), rgb)
        frames.append(zlib.crc32(rgb[1::3] if dmg else rgb.translate(quantize)))

    install('environment', env, boolean, uint, ptr)
    install('video_refresh', video, None, ptr, uint, uint, size)
    install('input_poll', lambda: None, None)
    install('input_state', lambda *_: 0, C.c_int16, uint, uint, uint, uint)
    install('audio_sample', lambda *_: None, None, C.c_int16, C.c_int16)
    install('audio_sample_batch', audio, size, ptr, size)
    core.retro_init()
    src = Path(rom).read_bytes()
    buf = C.create_string_buffer(src)
    game = Game(str(Path(rom).resolve()).encode(), C.cast(buf, ptr), len(src), None)
    core.retro_load_game.restype = boolean
    if not core.retro_load_game(C.byref(game)):
        raise RuntimeError('core rejected ROM')
    for _ in range(count):
        core.retro_run()
    core.retro_unload_game()
    core.retro_deinit()
    print('frames', len(frames), 'unique', len(set(frames)), 'audio samples', samples,
          'format', fmt, 'options', options)
    if not frames:
        raise RuntimeError('no XRGB8888 frames')
    Path(output).write_text(''.join(f'{v:08x}\n' for v in frames), encoding='ascii')


if __name__ == '__main__':
    run(sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], '--dmg' in sys.argv[5:])
