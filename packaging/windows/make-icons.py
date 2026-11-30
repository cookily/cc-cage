# Draws the Windows icons of Cage lite (user, 2026-12-01: plate C, tray T3).
#   python -I packaging/windows/make-icons.py
#
# packaging/windows/Cage.ico            the app icon: the crab behind two bars on
#                                       a rounded cream plate (desktop, Start,
#                                       taskbar, Explorer, installer)
# desktop/windows/Resources/tray-*.ico  the tray icon: the crab alone; grey when
#                                       stopped; an orange, red or blue dot at the
#                                       bottom right while busy, on an error, or
#                                       when a newer release is out
# Every size is drawn on its own pixel grid (16-32 by hand, larger from the
# 100-unit grid of ui/src/cage-logo.jsx); only the plate's outline and the
# dots are antialiased. The eyes are always dark. Needs Pillow.
import os
from PIL import Image, ImageChops, ImageDraw

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
APP_SIZES = [16, 20, 24, 32, 40, 48, 64, 96, 128, 256]
TRAY_SIZES = [16, 20, 24, 32, 40, 48]

ORANGE = (240, 112, 64, 255)
GREY_CRAB = (150, 150, 156, 255)
EYE = (40, 40, 40, 255)
INK = (28, 28, 31, 255)
PLATE_TOP, PLATE_BOTTOM = (252, 250, 245), (240, 235, 225)
PLATE_EDGE = (0, 0, 0, 46)
DOTS = {"busy": (255, 166, 0, 255), "error": (232, 64, 52, 255), "update": (51, 156, 255, 255)}

# Hand-placed crab, eyes and bars for the small app icon sizes.
SMALL = {
    16: dict(body=(3, 6, 10, 4), claws=[(2, 7, 1, 2), (13, 7, 1, 2)], legs=[(4, 10, 1, 2), (6, 10, 1, 2), (9, 10, 1, 2), (11, 10, 1, 2)],
             eyes=[(6, 7, 1, 1), (9, 7, 1, 1)], bars=[(5, 2, 1, 12), (10, 2, 1, 12)]),
    20: dict(body=(4, 7, 12, 5), claws=[(2, 9, 2, 2), (16, 9, 2, 2)], legs=[(5, 12, 1, 3), (7, 12, 2, 3), (11, 12, 2, 3), (14, 12, 1, 3)],
             eyes=[(8, 8, 1, 2), (11, 8, 1, 2)], bars=[(6, 3, 1, 14), (13, 3, 1, 14)]),
    24: dict(body=(5, 8, 14, 6), claws=[(3, 10, 2, 3), (19, 10, 2, 3)], legs=[(6, 14, 1, 3), (9, 14, 2, 3), (13, 14, 2, 3), (17, 14, 1, 3)],
             eyes=[(9, 9, 2, 2), (13, 9, 2, 2)], bars=[(7, 3, 2, 18), (15, 3, 2, 18)]),
    32: dict(body=(7, 11, 18, 8), claws=[(4, 14, 3, 3), (25, 14, 3, 3)], legs=[(8, 19, 2, 4), (12, 19, 2, 4), (18, 19, 2, 4), (22, 19, 2, 4)],
             eyes=[(12, 12, 2, 3), (18, 12, 2, 3)], bars=[(9, 4, 2, 24), (21, 4, 2, 24)]),
}
CRAB = [(20.5, 29.5, 59.2, 37), (12.5, 47.5, 8.5, 10), (79.2, 47.5, 8.3, 10),
        (24.8, 66, 4.6, 9), (36.5, 66, 5.8, 9), (57.3, 66, 5.9, 9), (70.6, 66, 4.6, 9)]
EYES = [(36.5, 37.2, 5.6, 10.3), (58, 37.2, 5.6, 10.3)]


def rects(img, boxes, color):
    d = ImageDraw.Draw(img)
    for x, y, w, h in boxes:
        if w > 0 and h > 0:
            d.rectangle((x, y, x + w - 1, y + h - 1), fill=color)


def snapper(k, ox, oy):
    def snap(x, y, w, h):
        x0, y0 = round(ox + x * k), round(oy + y * k)
        return (x0, y0, max(1, round(ox + (x + w) * k) - x0), max(1, round(oy + (y + h) * k) - y0))
    return snap


def app_parts(size):
    if size in SMALL:
        s = SMALL[size]
        return [s["body"]] + s["claws"] + s["legs"], s["eyes"], s["bars"]
    pad = size * 0.16
    k = (size - 2 * pad) / 76
    snap = snapper(k, pad - 12 * k, pad - 11 * k)
    return [snap(*r) for r in CRAB], [snap(*r) for r in EYES], [snap(29, 11, 5.8, 76), snap(65.2, 11, 5.8, 76)]


def supersampled(size, draw):
    ss = 8
    big = Image.new("L", (size * ss, size * ss), 0)
    draw(ImageDraw.Draw(big), ss)
    return big.resize((size, size), Image.LANCZOS)


def plate(size):
    inset = 0 if size <= 32 else round(size / 32)
    radius = max(3, round(size * 0.22))

    def box(d, ss, shrink=0):
        lo, hi = (inset + shrink) * ss, (size - inset - shrink) * ss - 1
        d.rounded_rectangle((lo, lo, hi, hi), max(1, (radius - shrink) * ss), fill=255)

    mask = supersampled(size, box)
    img = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    grad = Image.new("RGBA", (size, size))
    for y in range(size):
        t = y / max(1, size - 1)
        ImageDraw.Draw(grad).line((0, y, size, y), fill=tuple(round(PLATE_TOP[i] + (PLATE_BOTTOM[i] - PLATE_TOP[i]) * t) for i in range(3)) + (255,))
    img.paste(grad, (0, 0), mask)
    # A hairline inside the edge, so the plate holds its shape on light backgrounds.
    inner = supersampled(size, lambda d, ss: box(d, ss, shrink=1))
    edge = Image.new("RGBA", (size, size), PLATE_EDGE[:3] + (0,))
    edge.putalpha(ImageChops.subtract(mask, inner).point(lambda a: a * PLATE_EDGE[3] // 255))
    img.alpha_composite(edge)
    return img


def app(size):
    img = plate(size)
    crab, eyes, bars = app_parts(size)
    rects(img, crab, ORANGE)
    rects(img, eyes, EYE)
    rects(img, bars, INK)
    return img


def tray(size, state):
    k = size / 75.5
    snap = snapper(k, -12.3 * k, (size - 45.5 * k) / 2 - 29.5 * k)
    img = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    rects(img, [snap(*r) for r in CRAB], GREY_CRAB if state == "stopped" else ORANGE)
    rects(img, [snap(*r) for r in EYES], EYE)
    if state in DOTS:
        r = size * 0.2
        gap = 1.2 if size < 24 else 1.8
        c = size - r - (0.3 if size < 24 else 0.8)
        disc = lambda radius: supersampled(size, lambda d, ss: d.ellipse(((c - radius) * ss, (c - radius) * ss, (c + radius) * ss, (c + radius) * ss), fill=255))
        img.putalpha(ImageChops.subtract(img.getchannel("A"), disc(r + gap)))
        dot = Image.new("RGBA", img.size, DOTS[state][:3] + (0,))
        dot.putalpha(disc(r))
        img.alpha_composite(dot)
    return img


def save_ico(path, images):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    largest = images[-1]
    largest.save(path, format="ICO", sizes=[im.size for im in images], append_images=images[:-1])
    print(path, [im.width for im in images])


save_ico(os.path.join(ROOT, "packaging", "windows", "Cage.ico"), [app(s) for s in APP_SIZES])
for state in ("running", "stopped", "busy", "error", "update"):
    save_ico(os.path.join(ROOT, "desktop", "windows", "Resources", f"tray-{state}.ico"), [tray(s, state) for s in TRAY_SIZES])
