"""Measure Native ROM alternatives without modifying the input. Python 3.10+."""
import argparse
import struct
import zlib
from collections import Counter
from dataclasses import dataclass
from pathlib import Path

BANK = 16384


@dataclass
class Frame:
    ticks: int
    palette: bytes
    commands: bytes
    changed: int
    tiles: bytes

    def size(self):
        return 66 + len(self.commands) + (3 + len(self.tiles) if self.tiles else 0)


def parse(data):
    if data[0x134:0x13d] != b'MB NATIVE':
        raise ValueError('expected an MB NATIVE ROM')
    frames = []
    p = BANK
    while data[p]:
        if data[p] == 255:
            p += BANK - p % BANK
        start = p
        ticks = data[p]
        if ticks % 2 or not ticks:
            raise ValueError(f'bad duration at {start:#x}')
        pal = data[p+1:p+65]
        p += 65
        changed = 0
        while data[p] not in (0, 64):
            op = data[p]
            if op < 128:
                changed += op & 63
            p += 1 + (0 if op >= 128 else 2 if op >= 64 else 2 * op)
        commands = data[start+65:p]
        tiles = b''
        if data[p]:
            n = data[p+1]
            if not 1 <= n <= 96:
                raise ValueError('bad tile count')
            tiles = data[p+4:p+4+16*n]
            p += 4 + 16 * n
        else:
            p += 1
        frame = Frame(ticks, pal, commands, changed, tiles)
        if p - start != frame.size() or start // BANK != p // BANK or changed > 360:
            raise ValueError(f'bad frame at {start:#x}')
        frames.append(frame)
    return frames, p + 1


def read_audio(data, count):
    if not data[0x1ff0]:
        return 0, [], b''
    bank, addr = struct.unpack_from('<HH', data, 0x1ff1)
    start = p = (bank - 1) * BANK + addr
    blocks, raw = [], bytearray()
    for _ in range(count):
        if not data[0x1ff5]:
            raw.extend(data[p:p+16])
            p += 16
            continue
        mask = data[p]
        blocks.append(17 - mask.bit_count())
        p += 1
        for bit in range(8):
            if mask & (1 << bit):
                code = data[p]
                raw.extend((data[4096+code], data[4352+code]))
                p += 1
            else:
                raw.extend(data[p:p+2])
                p += 2
        if p % BANK >= BANK - 16:
            p += BANK - p % BANK
    if len(raw) != count * 16:
        raise ValueError('truncated audio')
    return start, blocks, bytes(raw)


def audio_layout(end, blocks, raw_size):
    start = (end + 15) & ~15
    if not blocks:
        return start, start + raw_size
    packed = p = start + (16 if start % BANK == BANK - 16 else 0)
    for n in blocks:
        if p % BANK >= BANK - 16:
            p += BANK - p % BANK
        p += n
    if p >= start + raw_size:
        return start, start + raw_size
    return packed, p


def layout(sizes):
    pos = BANK
    for size in sizes:
        if pos % BANK + size + 1 > BANK:
            pos += BANK - pos % BANK
        pos += size
    return pos + 1


def rows(data):
    return [v for v, in struct.iter_unpack('<H', data)]


def dictionary(data):
    return {v: i for i, (v, _) in enumerate(Counter(rows(data)).most_common(256))}


def encode_rows(data, codes):
    buf = bytearray()
    for i in range(0, len(data), 16):
        mask = len(buf)
        buf.append(0)
        for j, v in enumerate(rows(data[i:i+16])):
            if v in codes:
                buf[mask] |= 1 << j
                buf.append(codes[v])
            else:
                buf.extend((v & 255, v >> 8))
    return buf


def decode_rows(buf, table):
    out = bytearray()
    p = 0
    while p < len(buf):
        mask = buf[p]
        p += 1
        for bit in range(8):
            if mask & (1 << bit):
                v = table[buf[p]]
                out.extend((v & 255, v >> 8))
                p += 1
            else:
                out.extend(buf[p:p+2])
                p += 2
    return out


def pb16_size(data):
    # One flag bit per byte, repeat at distance two. Reset per packet.
    return len(data) // 8 + sum(a != b for a, b in zip(data, b'\0\0' + data))


def xor_planes(tile):
    out = bytearray(tile)
    for i in range(1, 16, 2):
        out[i] ^= out[i-1]
    return out


def pb_tile(tile):
    out = bytearray(2)
    for i, v in enumerate(tile):
        if v != (tile[i-2] if i >= 2 else 0):
            out[i // 8] |= 1 << (i % 8)
            out.append(v)
    return out


def hybrid(data, codes, table, modes):
    # A two-bit selector per tile. The two PB variants reset at tile starts.
    count = len(data) // 16
    prefix = (count + 3) // 4
    buf = bytearray(prefix)
    for i in range(count):
        tile = data[16*i:16*i+16]
        options = [tile, encode_rows(tile, codes), pb_tile(tile), pb_tile(xor_planes(tile))]
        mode = min(range(4), key=lambda k: len(options[k]))
        modes[mode] += 1
        buf[i // 4] |= mode << (2 * (i % 4))
        buf.extend(options[mode])

    # Decode using only the frame's tile count, ROM table and packed bytes.
    p = prefix
    decoded = bytearray()
    for i in range(count):
        mode = buf[i // 4] >> (2 * (i % 4)) & 3
        if mode == 0:
            decoded.extend(buf[p:p+16])
            p += 16
        elif mode == 1:
            end = p + 17 - buf[p].bit_count()
            decoded.extend(decode_rows(buf[p:end], table))
            p = end
        else:
            mask = buf[p] | buf[p+1] << 8
            p += 2
            tile = bytearray(16)
            for j in range(16):
                if mask & (1 << j):
                    tile[j] = buf[p]
                    p += 1
                elif j >= 2:
                    tile[j] = tile[j-2]
            decoded.extend(tile if mode == 2 else xor_planes(tile))
    if decoded != data or p != len(buf):
        raise ValueError('hybrid round trip failed')
    return max(0, len(data) - len(buf))


def mono_size(data):
    # One flag per tile. Two indices in one byte plus eight 1bpp rows.
    size = (len(data) // 16 + 7) // 8
    for i in range(0, len(data), 16):
        lo = int.from_bytes(data[i:i+16:2], 'little')
        hi = int.from_bytes(data[i+1:i+16:2], 'little')
        full = (1 << 64) - 1
        binary = lo in (0, full) or hi in (0, full) or lo ^ hi in (0, full)
        size += 9 if binary else 16
    return size


def palette_delta(prev, palette, tolerance=0):
    # First frame is always absolute, including on loop restart.
    if prev is None:
        return 0, palette
    mask = 0
    payload = bytearray()
    for i, (a, b) in enumerate(zip(struct.unpack('<32H', prev),
                                   struct.unpack('<32H', palette))):
        if any(abs((a >> bit & 31) - (b >> bit & 31)) > tolerance
               for bit in (0, 5, 10)):
            mask |= 1 << i
            payload.extend(palette[2*i:2*i+2])
    if len(payload) + 4 >= 64:
        return 0, palette
    out = bytearray(prev)
    p = 0
    for i in range(32):
        if mask & (1 << i):
            out[2*i:2*i+2] = payload[p:p+2]
            p += 2
    for a, b in zip(struct.unpack('<32H', out), struct.unpack('<32H', palette)):
        if any(abs((a >> bit & 31) - (b >> bit & 31)) > tolerance for bit in (0, 5, 10)):
            raise ValueError('palette drift')
    return 60 - len(payload), bytes(out)


def bitmap_saving(frame, current):
    # Reconstruct the visible map, then try a 360-bit mask in raster order.
    old = current.copy()
    commands = frame.commands
    i = p = 0
    while p < len(commands):
        op = commands[p]
        p += 1
        if op >= 128:
            i += op - 128
            continue
        for _ in range(op & 63):
            if i % 32 >= 20 or i >= 576:
                raise ValueError('write outside visible map')
            current[i // 32 * 20 + i % 32] = commands[p:p+2]
            if op < 64:
                p += 2
            i += 1
        if op >= 64:
            p += 2
    # None on entry forces the first frame to reset all 360 cells on loop.
    mask = bytearray(45)
    pairs = bytearray()
    for i, pair in enumerate(current):
        if pair != old[i]:
            mask[i // 8] |= 1 << (i % 8)
            pairs.extend(pair)
    p = 0
    for i in range(360):
        if mask[i // 8] & (1 << (i % 8)):
            old[i] = pairs[p:p+2]
            p += 2
    if current != old or None in current:
        raise ValueError('bitmap round trip failed')
    return max(0, len(commands) - 1 - len(mask) - len(pairs))


def near_audio(raw):
    # Map a quartet to one of 256 common quartets only for SSE <= 1.
    codes = dictionary(raw)
    near = set()
    for v in codes:
        for shift in range(0, 16, 4):
            digit = v >> shift & 15
            if digit:
                near.add(v - (1 << shift))
            if digit < 15:
                near.add(v + (1 << shift))
    near.difference_update(codes)
    words = rows(raw)
    blocks = [17 - sum(w in codes or w in near for w in words[i:i+8])
              for i in range(0, len(words), 8)]
    return blocks, sum(w in near for w in words)


def hybrid_report(data):
    """Count actual v2 payloads, including interleaved masks and mode bytes."""
    p = BANK
    ticks = frames = 0
    sizes = Counter()
    modes = Counter()
    while data[p]:
        if data[p] == 255:
            pad = BANK - p % BANK
            sizes['bank tails'] += pad
            p += pad
        start = p
        frames += 1
        ticks += data[p] & 254
        delta = data[p] & 1
        p += 1
        if data[0x1ff6] == 3:
            extra = 31 + (78 if data[p] or data[p+1] else 0)
            p += extra
            sizes['effects'] += extra
        palette_start = p
        if delta:
            for _ in range(4):
                p += 1 + 2 * data[p].bit_count()
        else:
            p += 64
        sizes['palettes'] += p - palette_start
        mark = p
        while data[p] not in (0, 64):
            op = data[p]
            p += 1
            if op == 128:
                for _ in range(45):
                    p += 1 + 2 * data[p].bit_count()
            elif op < 128:
                p += 2 if op > 64 else 2 * op
        sizes['maps'] += p - mark
        sizes['headers'] += 2
        if data[p] == 0:
            p += 1
        else:
            count = data[p+1]
            sizes['headers'] += 3
            p += 4
            mark = p
            flags = 0
            for i in range(count & 127):
                if count >= 128 and i % 4 == 0:
                    flags = data[p]
                    p += 1
                mode = flags & 3
                modes[mode] += 1
                flags >>= 2
                if mode == 0:
                    p += 16
                elif mode == 1:
                    p += 17 - data[p].bit_count()
                else:
                    for _ in range(2):
                        p += 1 + data[p].bit_count()
            sizes['tiles'] += p - mark
        if start // BANK != p // BANK:
            raise ValueError(f'frame crossed bank at {start:#x}')
    assert BANK + sum(sizes.values()) == p
    start, blocks, raw = read_audio(data, ticks * 4)
    end = p + 1
    if raw:
        aligned, end = audio_layout(end, blocks, len(raw))
        assert start == aligned and end <= len(data)
        sizes['CH3'] = end - start
    print(f'Native v{data[0x1ff6]} frames={frames} used={end} cartridge={len(data)}')
    print(dict(sizes), 'tile counts by mode', dict(modes))


def report(path):
    data = path.read_bytes()
    if data[0x134:0x13d] == b'MB NATIVE' and data[0x1ff6] in (2, 3):
        print(path.name)
        return hybrid_report(data)
    frames, end = parse(data)
    start, blocks, raw = read_audio(data, 4 * sum(f.ticks for f in frames))
    sizes = [f.size() for f in frames]
    assert layout(sizes) == end
    if raw:
        actual_start, used = audio_layout(end, blocks, len(raw))
        assert start == actual_start and used <= len(data)
    else:
        used = end
    tiles = b''.join(f.tiles for f in frames)
    maps = sum(len(f.commands) for f in frames)
    print(f'\n{path.name}  frames={len(frames)}  used={used}  cartridge={len(data)}')
    print(f'ROM0={BANK}  tiles={len(tiles)}  maps={maps}  palettes={64*len(frames)}'
          f'  headers/end={sum(sizes)-maps-len(tiles)-64*len(frames)+1}'
          f'  bank_tails={end-BANK-sum(sizes)-1}  align={start-end if raw else 0}'
          f'  audio={used-start if raw else 0}  raw_CH3={len(raw)}')

    def compare(name, saved, sound=blocks):
        pos = layout(n - x for n, x in zip(sizes, saved, strict=True))
        total = audio_layout(pos, sound, len(raw))[1] if raw else pos
        print(f'{name:20}  used={total:8}  saved={used-total:7}  '
              f'({(used-total)/used:6.2%})  video_payload_saved={sum(saved)}')

    # Each standalone alternative uses one free flag bit for raw fallback.
    codes = dictionary(tiles)
    table = list(codes)
    variants = {k: [] for k in ('rows256', 'PB16', '1bpp', 'deflate_tiles',
                                 'palette_delta', 'map_bitmap', 'combined',
                                 'hybrid', 'hybrid_combined', 'hybrid_near_palette')}
    modes = Counter()
    last = approx = None
    current = [None] * 360
    for f in frames:
        t = f.tiles
        coded = encode_rows(t, codes)
        if decode_rows(coded, table) != t:
            raise ValueError('row codec round trip failed')
        r = max(0, len(t) - len(coded))
        pb = max(0, len(t) - pb16_size(t))
        binary = max(0, len(t) - mono_size(t))
        c = zlib.compressobj(9, wbits=-15)
        compressed = c.compress(t) + c.flush()
        delta, last = palette_delta(last, f.palette)
        near_delta, approx = palette_delta(approx, f.palette, 1)
        bitmap = bitmap_saving(f, current)
        # Bit 7 of tile count, bit 0 of duration, reserved map opcode $80.
        h = hybrid(t, codes, table, modes)
        for key, value in zip(variants, (r, pb, binary, max(0, len(t)-len(compressed)),
                                         delta, bitmap,
                                         r + delta + bitmap, h,
                                         h + delta + bitmap, h + near_delta + bitmap), strict=True):
            variants[key].append(value)
    for key, saved in variants.items():
        compare(key, saved)
    print('Hybrid mode counts before frame fallback (raw, rows, PB, XOR):',
          [modes[k] for k in range(4)])
    if raw:
        near, changed = near_audio(raw)
        compare('CH3 near', [0]*len(frames), near)
        print(f'CH3 samples modified by one level: {changed}/{2*len(raw)}'
              f' ({changed/(2*len(raw)):.2%})')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('rom', type=Path, nargs='+')
    for path in parser.parse_args().rom:
        report(path)
