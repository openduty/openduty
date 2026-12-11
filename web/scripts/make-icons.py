#!/usr/bin/env python3
"""Draws the app icons in web/public (standard library only): a white bell on the brand blue.

  icon-192.png, icon-512.png      rounded square on a transparent corner ("any" purpose)
  icon-maskable-512.png           full-bleed, glyph inside the 80% safe zone, for Android masks
  apple-touch-icon.png            180px full-bleed (iOS rounds the corners itself)

Run from web/:  python3 scripts/make-icons.py
"""
import math, os, struct, zlib

BLUE = (0x2F, 0x5C, 0xFF)
WHITE = (255, 255, 255)
SS = 4  # supersampling per axis


def bell(x, y):
    """True inside the bell glyph, in a unit box centred on 0 (x right, y down), about 0.9 tall."""
    if x * x + (y + 0.06) ** 2 <= 0.25 ** 2 and y <= 0.0:          # dome
        return True
    if 0.0 <= y <= 0.24 and abs(x) <= 0.25 + (y / 0.24) * 0.13:    # flared body
        return True
    if 0.24 <= y <= 0.30 and abs(x) <= 0.42:                        # lip
        return True
    if x * x + (y - 0.37) ** 2 <= 0.075 ** 2:                       # clapper
        return True
    if x * x + (y + 0.33) ** 2 <= 0.05 ** 2:                        # top nub
        return True
    return False


def rounded(x, y, r):
    """Inside a rounded square spanning [-0.5, 0.5]."""
    ax, ay = abs(x) - (0.5 - r), abs(y) - (0.5 - r)
    if ax <= 0 or ay <= 0:
        return abs(x) <= 0.5 and abs(y) <= 0.5
    return ax * ax + ay * ay <= r * r


def render(size, glyph_scale, corner):
    rows = []
    for py in range(size):
        row = bytearray()
        for px in range(size):
            bg = fg = 0
            for sy in range(SS):
                for sx in range(SS):
                    x = (px + (sx + 0.5) / SS) / size - 0.5
                    y = (py + (sy + 0.5) / SS) / size - 0.5
                    if corner is None or rounded(x, y, corner):
                        bg += 1
                        if bell(x / glyph_scale, y / glyph_scale):
                            fg += 1
            n = SS * SS
            a = bg / n
            if bg == 0:
                row += bytes((0, 0, 0, 0))
                continue
            mix = fg / bg
            r = round(BLUE[0] * (1 - mix) + WHITE[0] * mix)
            g = round(BLUE[1] * (1 - mix) + WHITE[1] * mix)
            b = round(BLUE[2] * (1 - mix) + WHITE[2] * mix)
            row += bytes((r, g, b, round(255 * a)))
        rows.append(b"\x00" + bytes(row))
    return rows


def png(path, size, glyph_scale, corner):
    raw = b"".join(render(size, glyph_scale, corner))
    def chunk(t, d):
        c = struct.pack(">I", len(d)) + t + d
        return c + struct.pack(">I", zlib.crc32(t + d) & 0xFFFFFFFF)
    data = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0)) \
        + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b"")
    with open(path, "wb") as f:
        f.write(data)
    print(path, len(data), "bytes")


out = os.path.join(os.path.dirname(__file__), "..", "public")
png(os.path.join(out, "icon-192.png"), 192, 0.82, 0.22)
png(os.path.join(out, "icon-512.png"), 512, 0.82, 0.22)
png(os.path.join(out, "icon-maskable-512.png"), 512, 0.56, None)
png(os.path.join(out, "apple-touch-icon.png"), 180, 0.7, None)
