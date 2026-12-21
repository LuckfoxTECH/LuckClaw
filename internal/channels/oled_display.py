import json
import select
import sys
import textwrap
import time
import unicodedata

from luma.core.interface.serial import i2c
from luma.core.render import canvas
from luma.oled.device import ssd1306, sh1106

bus = int(sys.argv[1])
address = int(sys.argv[2], 0)
driver = sys.argv[3].lower()
serial = i2c(port=bus, address=address)
device_type = sh1106 if driver == "sh1106" else ssd1306
device = device_type(serial, width=128, height=64)

def ascii_text(value):
    normalized = unicodedata.normalize("NFKD", value)
    return normalized.encode("ascii", "ignore").decode("ascii")

def render(title, body):
    lines = [ascii_text(title)[:20]]
    for paragraph in body.splitlines():
        lines.extend(textwrap.wrap(ascii_text(paragraph), width=20) or [""])
    with canvas(device) as draw:
        draw.rectangle(device.bounding_box, outline="white", fill="black")
        for index, line in enumerate(lines[:6]):
            draw.text((2, index * 10 + 1), line, fill="white")

def clear():
    with canvas(device) as draw:
        draw.rectangle(device.bounding_box, outline="black", fill="black")

expires_at = None
while True:
    timeout = None if expires_at is None else max(0, expires_at - time.monotonic())
    ready, _, _ = select.select([sys.stdin], [], [], timeout)
    if not ready:
        clear()
        expires_at = None
        continue
    line = sys.stdin.readline()
    if not line:
        break
    message = json.loads(line)
    render(message.get("title", ""), message.get("text", ""))
    expires_at = time.monotonic() + max(1, int(message.get("holdSeconds", 10)))
