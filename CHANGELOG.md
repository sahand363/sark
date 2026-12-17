# Changelog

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
