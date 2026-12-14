sark Chrome extension
=====================

Lets your sark server use Chrome on this PC, only in its own orange "sark"
tab group and only when you allow it.

Install (Windows, macOS or Linux; Chrome 116 or newer):
 1. Unzip this folder somewhere it can stay (for example Documents\sark-chrome-extension).
 2. Open chrome://extensions and turn on "Developer mode" (top right).
 3. Click "Load unpacked" and choose the sark-chrome-extension folder
    (the one that contains manifest.json).
 4. Pin the sark icon (puzzle piece -> pin).

Pair:
 1. In the sark panel open Settings -> Browser -> "Pair a device". It shows a
    code that works once, for 10 minutes.
 2. Click the sark icon in Chrome, enter the panel address (the one you open
    the panel with, e.g. https://your-server:8686), the code and a name for
    this PC, then Pair.

Use: in a chat pick "My PC" in the browser chip, or just tell sark
"use my PC Chrome". Stop any time with the Stop button in the popup, the
"Allow sark on this PC" switch, or by closing Chrome's "started debugging
this browser" bar.

What it can and cannot do:
 - It opens and controls only tabs in the "sark" tab group (or a tab you
   move there with "Share this tab").
 - Only http:// and https:// pages; never chrome:// pages, other extensions,
   local files or sites on the blocked list (Settings -> Browser).
 - It cannot read cookies, saved passwords or browser storage: the extension
   refuses every DevTools command outside a short fixed list (policy.js).
 - It uses this PC's own internet connection; the panel's exit proxy does not
   apply here.

Persian guide: docs/chrome-extension-fa.md in the sark repository.
