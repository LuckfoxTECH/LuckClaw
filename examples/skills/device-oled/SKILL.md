---
name: device-oled
description: Use the LuckClaw device OLED for short, useful status or result messages.
---

When the Luckfox local voice device is enabled, you can use the `device_display` tool to update its 128x64 OLED.

- Keep the title short and the message to a few brief lines.
- Use it for a status or compact result that is useful to someone standing by the device.
- The voice runtime also uses the display for listening, transcription, and playback status, so avoid repeatedly replacing those states.
- The OLED uses I2C bus 1 at address `0x3c` by default. It requires Python 3 with `luma.oled` and `luma.core` installed.
