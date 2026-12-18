# Changelog

## v0.4.3 — 2026-12-18

Fewer tokens everywhere, and every control is a number you can see.

### Changed (numbers instead of presets)
- Settings > Context and the ◎ chat dialog: the *summary strength* words (light / medium / deep) are gone. Now: **summarize when a request reaches N tokens** (default 24,000; -1 = never; never above 90% of the model's window), **context budget** in tokens, **newest tool results sent whole** and **older tool results cut to N characters**, **largest tool result** (default 30,000 chars), **browser page snapshots sent whole** (default 1), and for the background requests **memory review characters per message / per reply / max output** and **summary max output**. Each characters field shows its token estimate. Old saved words still work (off = never).
- Settings > General: the *Auto-summarization* select was removed (it is a number in Settings > Context).

### Added
- **Auto-continue nudge**: when a model stops mid-task with "now I'll …", "حالا … می‌کنم", a trailing ":" or an empty reply, sark adds a short hidden message (~30 tokens) and continues; max 2 per task by default. Mode off / auto / always, max per task, and rules per provider or model prefix (Settings > Context). Each nudge shows in the chat as a small line, in Behind the scenes, and as its own part in the inspector.
- **Browser token trimming**: in each request only the newest page snapshot (number adjustable) is sent whole; older ones become `[older snapshot of URL removed, N chars]` (the saved chat is unchanged). After click/type/select/press only the **changed lines** of the page are sent (with their refs) when at most 60% of the page changed and the URL is the same; otherwise the whole page. Settings > Browser: action snapshot max chars (20,000), browser_snapshot max chars (40,000), change-list threshold %. The inspector shows a "Not sent (saved ~N tokens)" part. Screenshots are still only attached when the agent asks (unless "after every action" is picked).
- **Settings > Context: "What a new chat message sends"** — each part and its tokens, updating as you edit.
- **Persona bot**: numeric caps — public example lines (8,000 chars), private conversations (12,000), your own lines (4,000), earlier messages per person (10; was 30), max output tokens (1,500) — each with its token estimate. **What is sent**: the exact system prompt for a stranger and for you, section by section with tokens, plus the full text. **Suggested style lines**: a model (the bot's or one you pick) picks short lines from your own chat with the bot (and optionally your lines in the private conversations); lines with numbers, @, links or known names are dropped; each shows the line it came from; Keep adds it to the public example lines. Button or automatic every N of your messages. People list shows tokens per message and the last reply's in/out.
- **Usage that adds up**: every model call is recorded. The line under a reply is now the **sum of every request of its turn** ("3 requests · in … · out …": tool steps, load_tools rounds, nudges). Summary and memory review are listed as background requests. Click the header tokens/cost to see the breakdown (replies, tool steps, after nudges, summary, memory review, other) — the lines plus the background entries equal the header exactly (test).
- **Behind the scenes**: each model request shows tokens in / out / cached and its cost; tool results show their size in tokens; a running total at the top and a subtotal per page. Memory review and summary requests appear there with what they sent.
- **Show cost as** (Settings > General): Toman (default; USD when the rate is unknown), USD, both, or tokens only. Applies to the header and the reply lines.
- Size caps and visibility for background requests: memory review and summary record sent size, caps and usage in Behind the scenes.

### Fixed
- Phones: jumping to a chat page no longer leaves the first bubble under the page pill.

## v0.4.2 — 2026-12-18

### Fixed
- Release CI: `TestLocalSession` failed when the runner's Chromium did not open its DevTools port within 15 s. Sark now waits up to 45 s, notices at once if Chromium exits, and includes Chromium's own error output in the message. The test skips (with that output) instead of failing when the machine's Chromium cannot start.

## v0.4.1 — 2026-12-18

See and control what is sent to the model in every message, and page through the whole behind-the-scenes log.

### Added (paging)
- **Behind the scenes** opens on the newest page and loads older/newer pages as you scroll (at most 5 pages kept on screen), with a "Page N of M" bar, record count and first / previous / page box / next / last. Records are numbered.
- Reply inspector: **⟨/⟩ Behind the scenes of this reply** jumps to that turn's first record.
- Long chats open on the last 60 messages and load older pages on scroll up, with a "Page N of M" bar.
- API: `GET /api/traces?page=N&size=M` (0 = last page) and `msg_id=ID`; `GET /api/chats/{id}?page_size=N`; `GET /api/chats/{id}/messages?page=N&size=M`. The old `after=` form still works.
- Setting `trace_max_kb` (Settings > General): size limit per behind-the-scenes record — no limit (default), 16 MB, 4 MB, 512 KB, 128 KB. Before, every record was cut at 512 KB. Cut records are labelled.

### Added
- **Tokens and cost under each reply**: `in 1,234 · out 210 · $0.0004 · 118 Toman` (Toman from the USD→Toman rate; the cost is left out when the model's price is unknown). Settings > General: *Show tokens and cost under each message* (on by default).
- **Context inspector**: click that line to see what the request contained — system prompt core, notes for loaded tools, AGENTS.md, memories (which ones), key notes, custom and project instructions, tool definitions (by group), summary, earlier messages (how many), tool results, the current message and images — each with an estimated token count and its full text, next to the provider's exact input count, plus the raw request JSON with keys hidden. Kept per request (last 200 per chat, ~400 KB cap each; deleted with the chat).
- **Context dialog** (◎ in the chat header) with defaults in **Settings > Context**, and an estimate of the next message's tokens:
  - Tools: *on demand* (default) / all / none / picked groups. On demand sends a small `load_tools` tool that lists the groups (files, shell, web, browser, servers, admin, pc, memory, github); the model loads what it needs and uses it in the same turn. Groups are also preloaded from words in the message (English and Persian: فایل, سرور, مرورگر, دیجیکالا, …) and for project chats (files, shell, GitHub). Loaded groups stay for the chat (switchable; *Unload* in the dialog).
  - Memories: off / *relevant only* (default; word overlap with the message, top 5, adjustable) / all.
  - History: *lean* (default: rolling key notes + the last 2 exchanges, adjustable) / full with summary. In lean mode the model ends replies with a hidden `<keynotes>` block; sark strips it from the reply and keeps up to 20 notes per chat, editable in the dialog. No extra model call.
  - Summary strength per chat, context budget per chat (default 32k when the model's window is larger), switches for custom instructions, project instructions and AGENTS.md, and a *compact* system prompt for small models.
- Settings > Memory: suggested notes wait for approval (*Suggest notes — I approve them*, the new default; or automatic, or off), each note shows the user's words it came from and links to its chat; an optional cheaper model for the memory review.
- Sync: per-chat context settings and key notes travel with the chat; Settings > Context and the cost-line switch with the settings.
- Persian guide: `docs/context-fa.md`.

### Changed
- A plain "سلام" in a new chat now sends about 0.5k tokens (was everything: every tool definition, every memory, the full system prompt). The system prompt core is shorter, and the notes about servers, GitHub, the web, the browser, PCs and memory are only sent when those tools are loaded.
- Memories are sent as *background notes about the user — not tasks*, so weak models no longer act on them.
- The memory review keeps only facts the user stated, each with a quote of the user's words (checked against the chat; notes without a matching quote are dropped); never one-off requests, formatting of a single text, or what the agent did.

## v0.4.0 — 2026-12-18

The Windows app: one program on the PC that works like the online panel and stays in sync with it.

### Added
- **Sync between sark desktop and the online panel** (desktop: *Settings > Online server > Sync*, on by default after pairing; checkboxes for chats / settings / providers, **Also sync API keys** off by default; status with last sync, items waiting, errors, and **Sync now**). The online panel shows each PC's last sync and its online-model use in *Settings > Browser & PCs*.
  - **Chats and messages both ways**: stable uuids; messages append-only; chat title / model / provider / project / cost cap last-writer-wins by `updated_at` (ms); cost and token totals take the larger side; deletes are tombstones (a deleted chat never comes back). Projects sync without their local folder or SSH server.
  - **Settings**: agent style, summarization, cost cap, steps, output tokens, default model and backups, custom instructions, context budget, memory switches, pricing table (manual prices), USD→Toman rate, and the model table (active models). On a new pairing the online panel's settings win the first sync.
  - **Providers** without keys by default; with the opt-in their keys too (sent over the WSS link, stored encrypted on each side with its own key). On the PC a server provider without a key becomes an **Online server** provider (kind `online`, `server:<uuid>`); the server's `pc_node` provider for this PC maps to the PC's own LM Studio provider (no duplicate either way); the PC's LM Studio provider never goes online.
  - Never synced: admin password, sessions, pairing tokens, `desktop.key`, exit-proxy secrets, Telegram/persona bot tokens and settings, allowed folders, approval modes, browser settings, GitHub token, SSH servers, memories.
  - Mechanism: SQLite triggers record every change in `sync_changes` (per-kind sequence numbers) and deletes in `sync_tombstones`, so every write path syncs; the PC pulls then pushes per-kind batches (≤ 200 items / ~4 MB), applies them in one transaction, idempotently, tags applied changes with their origin (no echo), and saves its cursors after each batch (resumes after a dropped link). The first sync after pairing is a full one with progress. Existing databases upgrade in place (uuids backfilled, every row queued once).
- **Online models on Windows**: the online panel's providers appear in the desktop's model picker next to LM Studio. Model lists and streamed chat go through the node link to the server, which calls the model with its own key (keys never leave the server unless you opt in) and prices the call with its own table; the cost is shown in the desktop chat and counted per PC online. Stop cancels the call on the server; offline gives a clear error; keep-alives keep long thinking alive.
- **One chat, one side at a time**: a run asks the online panel for the chat's run lock; a chat running online cannot start on the PC and the other way round ("this chat is running in sark desktop on the PC …"). A PC that drops releases its locks. Before running, the PC takes in what the server added to the chat.
- Device protocol: requests from a node to the server (`req` / `chunk` / `res` the other way, `cancel` event from the device), server-side allow-list per capability (`sync`: `sync.pull`, `sync.push`, `sync.status`, `chat.lock`; `online_models`: `llm.models`, `llm.stream`), at most 16 at once per device.

### Phases 1–2 (were v0.4.0-pre)
- **sark on Windows** (`sark-windows-amd64.exe`, pure Go, no cgo). Double-click runs **`sark desktop`**: the panel on `127.0.0.1` only, the browser opens signed in through a link with a per-PC desktop key (`/desktop/open?k=…`, loopback only; no password to type), and a **tray icon** (Open panel / Online server status / Quit; `fyne.io/systray`, Windows only). Config, key and data in `%APPDATA%\sark`, log in `%APPDATA%\sark\sark.log`. A second start just opens the running panel; a busy port is replaced by a free one. The exe is a GUI program; run from cmd/PowerShell with a command it prints to that console. `sark desktop` also works on Linux/macOS (no tray).
- **Detect LM Studio** (Settings > Providers, desktop only): finds LM Studio's server at `http://localhost:1234/v1`, lists its models and fills the form (OpenAI-compatible, no key).
- **Node mode** (sark desktop > Settings > **Online server**): pair this PC with an online panel (its address + a code from **Pair a PC** in the online panel's *Settings > Browser & PCs*). The PC connects out over the existing device relay as `kind: "node"`; works behind a phone hotspot / VPN. Token stored encrypted on the PC, hashed on the server, revocable there.
  - **Local models online**: new provider type **PC node (LM Studio)** (`pc_node`, base URL `device:<id>`): model list and streamed chat completions go through the PC to its local OpenAI-compatible server. Cancel (Stop) reaches LM Studio; an offline PC gives a clear error. The PC forwards only `GET /models` and `POST /chat/completions|completions|embeddings` to a loopback URL, without API keys.
  - **Shared folders**: the user lists folders on the PC (read-only by default, or read-write). The online agent gets `pc_list`, `pc_read`, `pc_write`, `pc_search` while the PC is online, plus `pc_run` if the PC allows commands (off by default; "ask" uses the online chat's approval card per command; "allow" runs without asking). Every path is checked on the PC: cleaned, symlinks resolved, must stay inside a shared folder (case-insensitive on Windows); `..`, links out, `\\?\` paths and NTFS streams refused. Limits: read 2 MB/call, write 8 MB, list 2000, search 200 hits / 20 000 files, command output 256 KB, timeout ≤ 600 s.
- Device protocol: `chunk` messages (streamed answers, in order, with back-pressure) and the server→device `cancel` event; node methods `node.info`, `http.request`, `files.*`, `shell.run` (docs/device-protocol.md).
- Online panel: *Settings > Browser & PCs* shows paired PCs (folders, models, run mode) next to Chrome devices; **Pair a PC** shows the desktop steps.
- docs/windows-app-fa.md (Persian guide: install, LM Studio with Context Length ≥ 32k, pairing, folders).

### Changed
- Agent shell, background jobs and the headless browser start/kill process groups through `internal/procx` (setpgid/kill on Unix, new process group + `taskkill /T` on Windows). On Windows the shell tool uses `cmd.exe /C` with the user's environment; there is no sandbox there, so every shell command asks first. Allowed-directory checks are case-insensitive on Windows. The system prompt names the host OS.
- Session cookie is `SameSite=Lax` in desktop mode only (the tray link must keep it across its redirect); servers keep `Strict`.

### Tests
- `internal/store`: upgrade of a pre-0.4.0 database (uuids, first-sync queue, reopen is a no-op, upsert paths, idempotent apply).
- `internal/syncer`: online panel + PC in process over the real relay: initial sync (chats, messages, project without folder, settings without approval mode, model table, no Telegram token), edits on both sides without ping-pong, last-writer-wins both ways, tombstones both ways, resume after a disconnect (only new items move; 450 messages in batches), keys not synced by default / synced with the opt-in, pc_node ↔ LM Studio mapping, online model list and streaming with the server's key and cost, cancel reaching the model, offline error, run lock both ways and released on disconnect, allow-list.
- Two real processes on Linux (`sark serve` + `sark desktop`, separate data dirs, mock model): pairing, automatic first sync, a web chat continued on the desktop with the online model, back online after sync, PC shown with last sync and cost.
- `internal/node`: path allow-list (escape by `..`, symlinks in and out, read-only folders, prefix tricks, Windows-only forms), folder methods and limits, model URL rules; in-process server + node over the real relay with a fake LM Studio: pairing, hashed token, 4 MB model list, streaming chat (first delta before the end), cancel reaching LM Studio, forbidden model calls, 3 MB request, folders, run modes (off / ask / allow-after-approval / outside folder), models switched off, offline errors, revoke.
- `internal/agent`: pc_* tools appear only while a node is online, read through the relay, refuse paths outside, pc_run asks in "ask" mode.

## v0.3.7 — 2026-12-18

### Changed
- **Web panel on phones** (≤640 px): nothing is wider than the screen any more, in any run state.
  - **Composer**: the message box takes its own row; under it one row of round icon buttons: attach, **⋯**, Stop (while running) and Send (Queue while running). **Interrupt step, Pause and Resume** move into the ⋯ menu (a dot on ⋯ when Resume is waiting). Buttons have `aria-label`s; Escape or a tap outside closes the menu. The box grows with its text up to a third of the visible screen. Safe-area insets (notch / home bar) respected. Desktop keeps the text buttons.
  - **Chat header**: the title gets the room; Delete moves behind ⋯ (with model, project, cost and cap); the "running" badge hides while the Writing chip shows.
  - **Messages**: long URLs, words and inline code wrap; code blocks scroll sideways inside themselves.
  - **Chat list**: a ☰ button on the start screen too; a tap outside the open list closes it.
  - **Settings**: tabs scroll sideways inside their own bar; long buttons (e.g. "Download the Chrome extension") wrap; the model table keeps scrolling inside its box.
  - RTL: "Behind the scenes" no longer sticks 12 px past the screen edge on phones and tablets.
- The sandbox warning bar no longer pushes the composer below the screen (all sizes); on phones it is one line, tap to read it all.
- Desktop: the composer's bottom padding is back (a safe-area rule had set it to 0).

### Tests
- `work/e2e/mobile.py` (build workspace, not in the repo): Playwright Chromium at 360 / 390 / 768 / 1366 px, LTR and RTL, against a local `sark serve` and a stub model; checks login, start screen, chat list, chat with long content and tool cards, Behind the scenes, approval card, composer idle / running / ⋯ menu / queued / tall text / stopped, every Settings tab incl. the model table, project view: `scrollWidth <= width`, no element past the screen edge, no non-code container scrolling sideways.

## v0.3.6 — 2026-12-17

### Added
- **Provider's own published prices.** Providers have an optional **Pricing URL** (provider form). For `api.aiprime.shop` it is filled in automatically (`https://api.aiprime.shop/public/models`); for other OpenAI-compatible providers with no URL set, `{origin}/public/models` is tried and used only when it answers in the AiPrime shape. The list is fetched on the server (exit-proxy rules apply, like the Toman rate), cached 1 h (a failed fetch keeps the last good list and retries after 5 min). Parsed: `usd_per_1m` (input/output/cached_input), `toman_per_1m`, `busy_max_usd_per_1m` / `busy_max_toman_per_1m` (peak), `context_window`, `capabilities`, `name`, `rank`, `pinned`, top-level `fx_toman_per_usd`; an OpenRouter-style `/models` list (per-token `pricing`) works too.
- Model table: shows the shop's own Toman prices (not converted with our rate) and its rate in the header line ("AiPrime rate: 294,000 Toman/$"); models without shop Toman prices still use our rate. New **Peak in / out /1M** column (busy-hour maximum; blank when the shop gives none). Tags from capabilities (vision → image, reasoning → thinking; tools only when listed). New sort menu incl. **Popular (provider rank)**.

### Changed
- **Price priority** (table and cost accounting): your exact entry in Settings > Pricing (**M**, an entry you added or a built-in you changed) > provider's price list (**P**) > prices in the provider's `/models` (**P**) > pricing-table prefix match (**T**) > unknown. An untouched built-in entry (e.g. `gpt-4o`) no longer counts as "yours". Prices from the price list are not editable with ✎ (set an exact entry in Settings > Pricing to override).
- **Cost per chat** uses the provider's price list for that provider's models (normal price, never peak), and the **context window** comes from its `context_window`, so summarization is sized against the real window.
- **Model table layout**: the settings sheet takes the whole window while a model table is open; $ and Toman share one cell (Toman in small text under $; or only one, by the currency picker); Test button and status sit next to the model name; Active / Default / Model columns and the header are sticky. All columns fit without sideways scrolling at 1366 px and wider; on phones only the Model cell stays pinned.

## v0.3.5 — 2026-12-17

### Added
- **Model table** (Settings > Providers > Models) replaces the model cards: Active, Default (sets the default model for new chats), model id + display name, "Good for" tags (cheap, fast, image, tools, thinking), input / output / cached USD per 1M, input / output Toman per 1M, context, tool support and test status with a Test button. Click any header to sort (numeric for prices and context, unknowns last; remembered in the browser). Toolbar: search, use filter, currency ($ / Toman / both), only active / only working, Test visible, Activate working, Refresh, count. Scrolls sideways on narrow screens.
- Model metadata from the provider's `/models` when it has it (OpenRouter-style `pricing.prompt/completion/input_cache_read` per token, `context_length`, `architecture.input_modalities`, `supported_parameters` incl. tools/reasoning, `name`; Anthropic `display_name`; Gemini `displayName`, `inputTokenLimit`, `thinking`). Otherwise prices and context come from the Settings > Pricing table (prefix match). Each price shows where it came from: provider, yours (exact entry), pricing table, unknown. Prices that the provider does not give can be edited in the table (✎); they are saved as an exact-model entry in Settings > Pricing, so cost accounting uses them too. Pricing entries have an optional Cached column.
- **USD → Toman rate**: fetched on the server and cached 6 h from tgju.org (free-market dollar, `price_dollar_rl`, Rial ÷ 10) with Wallex (`USDTTMN` last price, Toman) as fallback; values outside 20 000–5 000 000 Toman are refused, the last good value stays when all sources fail. Fetches follow the exit-proxy rules like web_fetch. Manual override in Settings > Pricing ("USD → Toman rate", empty = automatic), which also shows the automatic value, its source and time. `GET /api/fx/usd-toman`.
- **PC Chrome: the "sark started debugging this browser" bar goes away after a task.** When no chat that used the PC's Chrome has a task running and none made a browser call for N minutes (Settings > Browser, "Release PC tabs after task ends", default 2, 0 = never), the server sends the extension's existing `release` method. Tabs stay in the sark group; the next browser call attaches again (DevTools domains are enabled again). Never released mid-run or during a browser call. Works with extension 0.3.4 (the extension is unchanged in this release).

## v0.3.4 — 2026-12-17

### Fixed
- **PC Chrome: snapshot hung after the link flickered** (VPN on a phone hotspot). Chrome restarted the extension's service worker, which forgot which tabs it was driving while Chrome kept its debugger attached ("sark started debugging this browser" shown, popup said "not controlling any tab"), and the next DevTools command could wait forever. Extension **0.3.4**:
  - restores its attached tabs on start from `chrome.debugger.getTargets()` (tabs it remembered in `storage.session` or in the sark group), after a cheap check command;
  - every DevTools command has a time limit (20 s; 40 s for the accessibility tree) and fails with a clear error instead of hanging;
  - an answer that cannot be sent because the socket is down is kept for 30 s and resent with the same call id after reconnecting;
  - a stale socket's "replaced" goodbye no longer stops reconnecting.
- **Server: calls fail at once when the PC drops** ("PC connection dropped; it reconnects by itself, try again in a few seconds") instead of waiting for the timeout. Pending calls now belong to the device, not the socket: when the PC comes back on a new socket, new calls go there and a resent answer for a call that still waits is accepted (calls left on a replaced socket fail after 15 s); a late answer for a finished call is dropped.

### Changed
- Extension popup shows the last call, how long it took, and the last error.

## v0.3.3 — 2026-12-15

### Fixed
- **PC Chrome: "the device did not answer in time" on real sites (e.g. digikala.com).** Chrome splits WebSocket messages above ~64 KB into several frames; the device relay read one frame per message, so every larger answer (a page's accessibility tree, most screenshots) arrived cut, was silently dropped as bad JSON, and the call waited until its timeout. The relay now joins frames and reads JSON messages back to back (32 MB cap per message). This alone fixes extension 0.3.0 too.
- Pages that stay at `readyState=interactive` (ads, trackers, slow links) no longer hold every action for up to 30 s: sark proceeds 2 s after `interactive`, never waits past its cap, and the snapshot says when a page is still loading.

### Changed
- **Compact snapshots built next to the browser.** New extension method `snapshot` (extension **0.3.3**) reads the accessibility tree on the PC, keeps only what the outline needs, marks password fields locally (no per-field round trips), caps it in reading order (40 000 nodes / ~1.5 MB) and sends it gzip+base64. digikala.com product page: raw tree ~700 KB → ~25 KB on the wire; a synthetic 58 000-node shop page: ~21–26 MB → ~230 KB. The server's own Chromium uses the same compaction in Go (`compactAX`), so both backends render identical outlines; a test runs the Go and JS compaction on real Chromium trees and wants the same result.
- Old extensions keep working through the raw DevTools path; the agent is told once to suggest updating the extension.
- Per-call time limits for the PC (30 s; 45 s for snapshot, screenshot and navigation) with an error the model can act on (heavy page / slow link, don't retry blindly) instead of a generic timeout. The server Chromium accepts DevTools messages up to 256 MB (was 64 MB; a 5 000-card page broke the session).

## v0.3.2 — 2026-12-15

(v0.3.1 tag was used by mistake; this is the fix release.)

### Fixed
- Browser refs from an old page could still act after the page navigated (full Chrome/Chromium reuses element ids across documents; seen in CI as `stale ref worked after navigation`). Each ref now remembers the document it came from; after a navigation old refs fail with "element is gone, take a new browser_snapshot", and a new snapshot drops the old tab refs. The Chrome extension is unchanged (still 0.3.0).

## v0.3.0 — 2026-12-14

### Added
- **Interactive browser with snapshots and refs** (Playwright-MCP style), one persistent session per chat: `browser_navigate` (URL, back, forward, reload), `browser_snapshot` (accessibility tree; actionable elements get stable refs like `e12`; password fields marked, their values never shown), `browser_click` (double/right click), `browser_type` (replace text, optional Enter), `browser_select`, `browser_hover`, `browser_press` (named keys, characters, modifiers), `browser_tabs` (list/new/close/select), `browser_wait` (time, text appears, text disappears), `browser_screenshot` without `url` (current tab). Every action returns the new snapshot. The server backend is a headless Chromium per chat (closed after 10 idle minutes; follows the exit-proxy rule). Old tools (`browser_open`, `browser_act`, `browser_screenshot` with `url`) are unchanged.
- **Your PC's Chrome via the sark Chrome extension** (Manifest V3, `extension/`): pairs with the panel using a one-time code, keeps one WebSocket to the panel (reconnect with backoff; MV3 service worker kept alive by the socket on Chrome 116+, plus a 30 s alarm fallback), drives tabs through `chrome.debugger` only inside its own orange **sark** tab group (or a tab the user shares from the popup). Popup: panel address + code, connection status, device name, **Allow sark on this PC** switch, **Stop**, **Share this tab**, pending permission prompts, Reconnect, Unpair, plain-http warning. Permission prompt per chat as a Chrome notification (and in the popup). Badge shows ON while controlling. JavaScript dialogs are answered so pages don't hang (alerts accepted, confirm/prompt refused).
- **Device relay** on the panel: `GET /api/devices/ws` (token or pairing code in the first frame; no panel login). Pairing codes: 8 characters, 10 minutes, single use, 5 wrong codes per IP → 15-minute lockout, 10 wrong codes overall → pairing paused 1 h and code rotated, constant-time compare. Per-device 256-bit tokens stored as SHA-256. Generic request/response/event protocol with capabilities, documented in `docs/device-protocol.md` so a future folder helper (`kind: node`) can register the same way (not built).
- **Settings → Browser**: paired PCs (name, kind, version, online/last seen, enabled state), Rename, **Revoke** (token dies at once, extension forgets it), per-device "ask on the PC before first use in each chat", **Pair a device**, extension download; default browser (server / a PC / ask in each chat), screenshots (off / when the agent asks / after every action) with a warning for contributor/training model modes, "ask before typing into a password field" (approval in chat, default on), blocked-sites list for the PC (default: e-mail, Google/Microsoft account pages, PayPal, Iranian bank/payment gateways).
- **Chat browser chip**: shows the chat's browser with an online dot and switches it; the agent can also switch with `browser_use` ("use my PC Chrome"). An offline PC gives a clear error, never a silent fallback to the server browser.
- `sark extension-zip FILE`; the release workflow attaches `sark-chrome-extension-<tag>.zip` and runs `node --check` and the extension policy test.
- Docs: `docs/chrome-extension-fa.md` (Persian guide), `docs/device-protocol.md`, README sections.

### Security
- PC safety is enforced twice, in the extension and on the server: only `http(s)` (no `chrome://`, extension pages, `file://`, `data:`, `javascript:`), the blocked-sites list (exact host or subdomain, checked before navigation, on every call and when a controlled tab's URL changes), only tabs in the sark group. The extension accepts only a fixed list of 25 DevTools methods (no cookies, storage, network or Runtime.evaluate from the server) and runs only its own copy of the page functions; Go tests keep the Go and JS lists identical.
- The exit proxy applies only to the server browser; the PC uses its own network (documented).

### Changed
- `browser_screenshot`'s `url` is optional (without it: the current tab of the chat's browser).
- Version v0.3.0.

## v0.2.2 — 2026-12-14

### Added
- **Exit proxy — browse through another server.** The agent's web tools (`web_fetch`, `web_search`, `browser_open`, `browser_act`, `browser_screenshot`) can load pages from another server you own (Iran, Germany, anywhere), so sites that only work from that country open normally. sark gets no shell, SSH or file access to that server: it only runs a password-protected web proxy.
  - `sark proxy` (same binary): HTTP forward proxy with CONNECT (HTTPS) and plain HTTP forwarding; Basic proxy authentication (constant-time compare; 10 wrong passwords lock a client IP out for 15 minutes); optional client allowlist (`--allow`, others are dropped without a reply); destination guard on the IP actually dialed (no DNS rebinding): loopback, RFC 1918, CGNAT, link-local, multicast, unspecified, reserved/documentation ranges, IPv6 ULA/link-local/site-local, NAT64/IPv4-mapped forms of those, and this machine's own interface addresses are refused (`--deny` adds more, e.g. a NAT public IP); destination ports 80 and 443 only (`--ports` adds more); connection cap, timeouts, idle-tunnel timeout; logs host names only on refusals (`--verbose` logs each tunnel's host, never URLs). Password via `--pass-file`, `SARK_PROXY_PASS` or `--pass`.
  - `proxy-install.sh` (repo root) for the other server: installs only the binary as `/usr/local/bin/sark-proxy` (checksum-verified), a hardened `sark-proxy.service` (DynamicUser, NoNewPrivileges, ProtectSystem=strict, ProtectHome, PrivateTmp, empty CapabilityBoundingSet, RestrictAddressFamilies, seccomp filter, …), the password in `/etc/sark-proxy/env` (0600), a ufw rule when ufw is active, and `/usr/local/sbin/sark-proxy-uninstall`. Idempotent; `--uninstall`.
  - **Self-served installer** for networks where GitHub is filtered: the panel serves a filled-in installer and its own binary at `/proxy-setup/<token>/install.sh` and `/proxy-setup/<token>/sark-linux-<arch>`. The token is random, single-purpose, replaced by each new command, valid for 30 minutes and 5 downloads per file; no login is needed for that path only; wrong tokens count as failed logins. The script embeds the binary's SHA-256 and verifies it. Other architectures fall back to GitHub.
  - **Settings → Exit proxy** ("Browse through another server"): host, port (8443), user (sark), auto-generated password (stored encrypted), allowed sark IP (auto-detected), mode *Off / Only listed sites / All browsing*, an editable site list (default: `.ir`, `.ایران` and popular Iranian sites), **Generate setup command** (panel command + GitHub fallback) and **Test** (shows the exit IP seen by api.ipify.org / ifconfig.co next to this server's own IP). Also in the menu: `sudo sark` → 17.
  - Routing: Go HTTP tools use a per-request proxy rule (also after redirects). Chromium is pointed at a short-lived local forwarder on 127.0.0.1 that adds the proxy credentials and applies the same rule per host (chrome-headless-shell ignores PAC files, so the rule lives in the forwarder). Local and private addresses always go direct. When the rule says "proxy" and the proxy is unreachable or refuses the password, the tool returns a clear error and never silently goes direct.
  - Web tools take an optional `via: "auto" | "proxy" | "direct"` argument when an exit proxy is on, and the system prompt says so in one line.

### Changed
- Direct web traffic from `web_fetch`/`web_search` keeps honouring `HTTP(S)_PROXY` from the environment, as before.

## v0.2.1 — 2026-12-14

### Changed
- The panel listens on `0.0.0.0` (public) by default again, for new installs and for configs without an explicit bind. The installer no longer asks. Local only stays available: menu → "Panel access", `sark setup --bind 127.0.0.1` or `BIND=127.0.0.1` for the installer. Use HTTPS (menu 4) and a strong password.

### Fixed
- The menu's SSH-tunnel hint now says `https://` when HTTPS is on.

## v0.2.0 — 2026-12-14

### Moved
- The repository now lives at `github.com/sahand363/sark` (Go module path, imports, installer, self-update and docs).
- Added an MIT `LICENSE` (© 2026 Sahand Farshad).

### Security
- **Safe commands**: `IsSafeCommand` is now a strict allow-list. Commands are tokenized like `/bin/sh` (quotes, operators, redirections); every pipeline part must be a known read-only program, and programs with dangerous flags only pass with harmless flag shapes. Closes the verified `go list -toolexec` bypass and also `go vet -vettool`, `go env -w/-u`, `go run/build/test`, `-exec`/`-toolexec`/`-mod`/`-overlay`, `sort -o`/`--compress-program`, `uniq IN OUT`, `tree -o/-R`, `git diff --output`/`--ext-diff`, `git branch -M/-f/-D/<name>`, `git tag <name>`, `git -c`/`-C`, `git config`, `find -exec/-delete/-fprint`, `xargs`, `rg --pre`, `file -C`, `date -s`, output redirections other than `/dev/null`, `$`/backticks, `VAR=` prefixes, globs that could expand into flags and programs given by path. In "safe" mode, writing `.git/`, `.gitconfig` or `.config/` files now also asks first.
- **Telegram pairing**: codes expire after 10 minutes and are compared in constant time; 5 wrong codes lock a Telegram account out for 15 minutes; 10 wrong codes from anyone within 15 minutes pause all pairing for an hour and replace the code.
- **Telegram `/auto`** (approvals off) now needs `/auto confirm` within 2 minutes; turning approvals back on is immediate. Commands only work from the paired chat.
- **Persona bot**: pasted private conversations and the owner's own chat lines are no longer put into the prompt for public users. New "public example lines" field for everyone; private samples for everyone only with an explicit opt-in.
- **Sandbox fallback**: when bubblewrap is missing or blocked (e.g. Ubuntu 24.04 AppArmor user-namespace restriction) sark logs a warning at start, shows a red banner and a note in Settings, and every host shell command needs approval (not skipped by autonomous mode or "Approve all"). `SARK_ALLOW_UNSANDBOXED=1` restores the old behaviour.
- **Listen address**: the panel now binds to `127.0.0.1` by default (also for older configs without an explicit bind). Opt in to public access with menu → "Panel access", `sark setup --bind 0.0.0.0` or `BIND=0.0.0.0` for the installer.
- **Installer and self-update** refuse a release without `SHA256SUMS` unless `--insecure` / `SARK_INSECURE=1` is given.

### Added
- **Messages while the agent works**: sending to a running chat no longer fails with "this chat is already running". The message is queued in the run's inbox (kept across restarts) and added to the conversation after the current tool calls, before the next model call, marked as sent mid-run. A message that arrives as the run ends starts a new run; after Stop/Pause it is saved for Resume. The system prompt explains how to treat them (correction, new work, quick question).
- **Interrupt step**: `POST /api/chats/{id}/interrupt`, a button next to Stop and `/interrupt` in Telegram cancel only the running tool call; it returns "interrupted by user" and the run continues and reads the new message. The web composer stays usable while a task runs and shows queued messages.
