# sark device protocol (v1)

How the user's own computers talk to the sark panel. Two kinds of device
use it:

- the **sark Chrome extension** (`kind: "chrome"`, capability `browser`);
- **sark desktop in node mode** (`kind: "node"`, since 0.4.0): the same sark
  binary running on the user's PC (the Windows app), offering its local
  model server (`models`), shared folders (`files`) and, if allowed,
  commands (`shell`). See *Kind `node`* below.

Code: `internal/devices` (relay, pairing), `internal/store/devices.go`
(table), `internal/browser/remote.go` (browser methods, server side),
`extension/background.js` (browser methods, device side), `internal/node`
(node: PC side `client.go`, `files.go`, `pathguard.go`; server side
`server.go`), `internal/agent/pctools.go` (pc_* tools).

## Transport

- One WebSocket per device: `GET /api/devices/ws` on the panel
  (`wss://` when the panel has HTTPS, `ws://` otherwise).
- No panel login and no cookies. A device proves itself with its token in
  the first frame, or pairs with a one-time code. Any `Origin` is accepted
  (the extension's is `chrome-extension://<id>`); without a token or the
  code a socket gets nothing.
- Text frames, one JSON object each, at most 32 MiB (screenshots).
- The first frame must arrive within 15 s. A connection with no frame for
  90 s is closed: devices send `ping` every ~20 s, the server every 30 s.
  In Chrome 116+ this traffic also keeps the extension's MV3 service worker
  alive; the extension adds a `chrome.alarms` check every 30 s that
  reconnects if the worker was suspended anyway.
- Reconnect with exponential backoff (1 s → 60 s, ±25 % jitter). A new
  connection of the same device replaces the old one (the old socket gets
  `bye` / `replaced`).

**Plain http warning.** Over `ws://` the token and everything the device
sends (page text, screenshots) cross the network unencrypted. It works, but
use HTTPS on the panel (`sudo sark` → SSL), or reach the panel through a VPN
or SSH tunnel.

## Frame

```json
{ "type": "req", "id": "s12", "method": "tabs.list", "params": {} }
```

| field | used by | meaning |
|---|---|---|
| `type` | all | `hello`, `pair`, `paired`, `welcome`, `req`, `res`, `chunk`, `event`, `ping`, `pong`, `bye` |
| `id` | req/res | request id, unique per connection and direction; the server uses `s1`, `s2`, … |
| `method`, `params` | req | what to do, and its arguments (object) |
| `result` | res | success value (any JSON) |
| `data` | chunk | one part of a streamed answer (since 0.4.0, see *Streamed answers*) |
| `error` | res, bye | `{ "code": "...", "message": "..." }` |
| `event`, `data` | event | name and payload; events are never answered |
| `token`, `code`, `kind`, `name`, `version`, `capabilities`, `state` | hello/pair | device identity |
| `device_id`, `protocol`, `config` | paired/welcome | what the server tells the device |
| `reason` | bye | why the server closes |

Unknown fields are ignored on both sides.

One message is one JSON object. A sender may split a message over several
WebSocket frames (Chrome does this for anything above about 64 KB); the
server joins continuation frames and reads JSON objects back to back, up to
32 MB per message. A message that is not valid JSON closes the connection.

## Opening a connection

### Pairing (first time)

1. The user presses **Pair a device** in *Settings → Browser*. The panel
   shows an 8-character code from `ABCDEFGHJKMNPQRSTUVWXYZ23456789` (no
   0/O/1/I/L), e.g. `M2FX-XQS2`. Dashes, spaces and case are ignored.
2. The device sends:

   ```json
   { "type": "pair", "code": "M2FXXQS2", "kind": "chrome", "name": "Sahand's PC",
     "version": "0.3.0", "capabilities": ["browser"], "state": { "enabled": true } }
   ```

3. On success the server stores the device with a fresh random 256-bit token
   (only its SHA-256 is kept) and answers
   `{ "type": "paired", "device_id": 3, "token": "<64 hex>", "name": "Sahand's PC" }`,
   followed by `welcome` (below). The device must store the token; it is
   never shown again.

Limits (same as Telegram pairing): one active code at a time, valid **10
minutes**, works **once**; 5 wrong codes from one IP lock that IP out for 15
minutes; 10 wrong codes from anyone within 15 minutes pause all pairing for
an hour and replace the code. Codes are compared in constant time and live
only in memory (a restart forgets them).

Failure: `{ "type": "bye", "reason": "bad_code" | "locked", "error": {...} }`.

### Reconnecting

```json
{ "type": "hello", "token": "<64 hex>", "kind": "chrome", "name": "...", "version": "0.3.0",
  "capabilities": ["browser"], "state": { "enabled": true, "os": "win" } }
```

Unknown or revoked token → `{ "type": "bye", "reason": "revoked" }`; the
device forgets its token and asks the user to pair again.

### welcome

```json
{ "type": "welcome", "device_id": 3, "name": "Sahand's PC", "protocol": 1,
  "config": { "deny": ["mail.google.com", "paypal.com"] } }
```

`config` depends on the device kind; for `chrome` it is the blocked-sites
list. The server pushes a new one as `event` `config` when the user saves
*Settings → Browser*.

### bye reasons

`revoked` (forget the token), `bad_code`, `locked`, `replaced` (another
connection of this device took over; do not reconnect from here),
`bad_request`, `error`.

## Errors

`res.error.code` is one of:

| code | meaning |
|---|---|
| `denied` | policy refused it: blocked site, scheme, DevTools method not on the list |
| `disabled` | the user switched sark off on that device |
| `declined` | the user said no to a prompt |
| `stopped` | the user pressed Stop (or closed Chrome's debugging bar) while it ran |
| `not_found` | no such tab (closed, or not in the sark group) / function |
| `bad_request` | malformed params |
| `failed` | the action itself failed (DevTools error, navigation error) |
| `unsupported` | unknown method for this device kind |

Server-side only: `offline` (device not connected), `timeout` (no answer in
time; default 60 s per call, 2 min for permission prompts), `dropped` (the
socket closed while the call waited; fails at once).

Pending calls belong to the device, not the socket (since 0.3.4). A device
that reconnects may resend an answer with the original `id` on its new socket;
the server takes it while the call still waits (up to 15 s after the old
socket was replaced) and drops it otherwise. Extension 0.3.4 keeps unsent
answers for 30 s and resends them after `welcome`.

## Streamed answers (`chunk`, since 0.4.0)

Some methods answer with a stream: the device sends any number of

```json
{ "type": "chunk", "id": "s12", "data": { ... } }
```

with the request's `id`, in order, and then the usual `res` (empty result or
an error). The server keeps chunks in order and never drops one: while the
consumer is slow it stops reading that device's socket (back-pressure). A
streamed call has no default deadline; the caller's context decides, and a
dropped socket fails it at once (`dropped`).

To stop a running call the server sends the event `cancel`
(`{ "id": "s12" }`). The device aborts the work (closes the HTTP request,
kills the command) and may still send a `res` (`stopped`), which the server
ignores. Devices that do not know `cancel` ignore it (unknown events are
ignored).

## Events

Device → server:

| event | data | meaning |
|---|---|---|
| `state` | `{ "enabled": bool, "controlling": bool }` | the "Allow sark on this PC" switch and whether tabs are attached; shown in the panel |
| `control.stopped` | `{ "reason": "stop_button" \| "canceled_by_user" \| "disabled" \| "unpaired" \| "revoked" }` | the user stopped sark; the server forgets per-chat permissions for this device |
| `tab.closed` | `{ "tab": "123" }` | a tab sark controlled was closed |
| `tab.blocked` | `{ "tab": "123", "reason": "..." }` | a controlled tab went to a blocked page; sark let go of it |
| `tab.released` | `{ "tab": "123" }` | the user dragged a tab out of the sark group |
| `tab.shared` | `{ "tab": "123", "url": "...", "title": "..." }` | the user moved their current tab into the sark group |
| `dialog` | `{ "tab": "123", "type": "alert", "message": "...", "accepted": true }` | a JavaScript dialog was answered (alerts accepted, confirm/prompt refused) |

Server → device: `config` (see welcome), `cancel` (`{ "id" }`, stop a
running call; nodes only).

## Capability `browser` (kind `chrome`)

The server keeps all browser logic (snapshots, refs, clicking, typing) and
uses the device as a narrow DevTools transport. The extension decides what
is allowed, independently of the server:

- Only tabs inside the extension's own tab group titled **sark** (orange).
  The extension creates the group; the user can add a tab with *Share this
  tab*, or remove one by dragging it out.
- Only `http:` / `https:` pages (and `about:blank`): never `chrome://`,
  `chrome-extension://`, `file://`, `data:`, `javascript:`, `view-source:`.
- Never a site on the blocked list (exact host or any subdomain), checked
  before navigation, on every call, and whenever a controlled tab's URL
  changes (then the extension detaches and sends `tab.blocked`).
- Only the DevTools methods listed below (`extension/policy.js`, mirrored in
  `internal/browser/policy.go`; a Go test keeps the two equal). Nothing that
  reads cookies, storage, saved passwords, network traffic or downloads.
- Only the page functions in `page-fns.js` (identical copy in
  `internal/browser/page-fns.js`, also test-enforced). The server names a
  function; the extension runs **its own copy**, never code from the server.

### Methods

| method | params | result |
|---|---|---|
| `control.request` | `{ chat_id, chat_title, timeout_sec }` | `{ "allowed": bool }` — shows a Chrome notification and a prompt in the popup; times out as not allowed |
| `tabs.list` | `{}` | `{ "tabs": [ { "id": "123", "title", "url", "active" } ] }` — sark-group tabs only |
| `tabs.new` | `{ "url"?: string }` | the new tab (in the sark group, debugger attached) |
| `tabs.close` | `{ "tab": "123" }` | `{}` |
| `tabs.select` | `{ "tab": "123" }` | `{}` |
| `cdp` | `{ "tab": "123", "method": "DOM.focus", "params": {...} }` | the DevTools result |
| `page.call` | `{ "tab": "123", "fn": "setValue", "object_id"?: "...", "args": [...] }` | `{ "value": any }` |
| `snapshot` | `{ "tab": "123", "gzip"?: bool }` | `{ "page": {url, title, ready}, "enc": "gzip", "data": "<base64>" }` or `{ "page", "tree": {...} }` — since extension 0.3.3, see below |
| `release` | `{}` | `{}` — detach from every tab |

Allowed `cdp` methods: `Accessibility.enable`, `Accessibility.getFullAXTree`,
`DOM.enable`, `DOM.getDocument`, `DOM.querySelectorAll`, `DOM.describeNode`,
`DOM.getBoxModel`, `DOM.getContentQuads`, `DOM.scrollIntoViewIfNeeded`,
`DOM.focus`, `DOM.resolveNode`, `Runtime.releaseObject`,
`Input.dispatchMouseEvent`, `Input.dispatchKeyEvent`, `Input.insertText`,
`Page.enable`, `Page.navigate` (URL checked), `Page.reload`,
`Page.stopLoading`, `Page.getNavigationHistory`,
`Page.navigateToHistoryEntry`, `Page.captureScreenshot`,
`Page.getLayoutMetrics`, `Page.bringToFront`, `Page.handleJavaScriptDialog`.

Page functions: `readyState`, `pageInfo` (url, title, readyState),
`hasText`, `isPassword`, `selectAll`, `setValue`, `selectOptions`,
`scrollBy`. Without `object_id` the extension evaluates
`(<fn>).apply(null, <args as JSON>)`; with it, `Runtime.callFunctionOn` on
that object (from `DOM.resolveNode`).

### Compact snapshot (`snapshot`, extension 0.3.3+)

`Accessibility.getFullAXTree` of a shop page is hundreds of KB to tens of
MB. `snapshot` builds the tree next to the browser and returns only what the
server's outline needs (`extension/snapshot.js`, the same rules as
`compactAX` in `internal/browser/compact.go`; a Go test runs both on real
pages and wants identical output):

```json
{ "v": 1, "total": 2046, "doc": 4, "pw": [812], "cut": false,
  "nodes": [ { "i": "1", "r": "RootWebArea", "c": ["2", "3"], "b": 4 },
             { "i": "2", "r": "link", "n": "Home", "p": { "url": "https://…", "focusable": "true" }, "b": 17 } ] }
```

`i` node id (the first node is the root), `r` role, `n` name, `v` value
(never for password inputs), `p` only the properties the outline shows, `c`
child ids, `b` backend DOM node id, `x` ignored. `pw` are password inputs
(found locally with `DOM.querySelectorAll`), `doc` the document's backend id.
Nodes are kept in reading order up to 40 000 nodes or ~1.5 MB (`cut`: true).
With `"gzip": true` the JSON is gzip-compressed and base64-encoded in
`data`. A device without the method answers `unsupported`; the server then
uses the raw `cdp` calls and tells the model to suggest an update.

### Permission flow

When a device has *Ask on the PC before first use in each chat* (default
on), the first browser action of a chat on that device sends
`control.request`. The answer is remembered for that chat until the user
presses Stop, closes Chrome's debugging bar, switches sark off, or the panel
restarts. Every attached tab shows Chrome's own "started debugging this
browser" bar (unless Chrome is started with `--disable-infobars`) and the
extension badge shows **ON**.

## Kind `node` (sark desktop)

`sark desktop` (default when sark.exe is double-clicked on Windows) is the
whole panel on the user's PC, bound to 127.0.0.1, plus a client that
connects **out** to an online panel: the online server never needs to reach
the PC (phone hotspot, VPN, NAT are fine). The user enters the online
panel's address and a pairing code in *Settings → Online server* of the
desktop panel; the online panel makes the code with **Pair a PC** in
*Settings → Browser & PCs* (same code rules as above; one code pairs either
kind). The node sends `pair` / `hello` with `kind: "node"`; the token is
kept encrypted in the desktop's database (only its SHA-256 on the server),
and **Revoke** in the online panel ends it at once (`bye` `revoked`, the
node forgets the token).

`hello.state` and the `state` event carry what the PC offers; the server
shows it and decides from it which tools to give the agent:

```json
{ "enabled": true, "os": "windows", "models": true,
  "folders": [ { "path": "C:\\Users\\me\\Docs", "write": false } ], "run": "ask" }
```

Capabilities: `files` (always), `models` (when *Offer my local models* is
on), `shell` (when running commands is not `off`). Everything below is
checked **on the PC**, whatever the server asks.

### Methods

| method | params | result |
|---|---|---|
| `node.info` | `{}` | the state object above |
| `http.request` | `{ method, path, headers?, body? }` | streamed: first chunk `{ "status": 200, "headers": { "Content-Type": "…" } }`, then `{ "b": "<base64 body part>" }` chunks (≤ 32 KB each), then `res` `{}` |
| `files.list` | `{ path }` | `{ path, entries: [ { name, dir, size, mtime } ], truncated? }` (≤ 2000 entries) |
| `files.read` | `{ path, offset?, limit? }` | `{ path, content, size, truncated?, binary? }` (≤ 2 MB per call; binary files return no content) |
| `files.write` | `{ path, content, append? }` | `{ path, bytes }` (≤ 8 MB; read-write folders only; creates parent folders) |
| `files.search` | `{ path, pattern?, regex?, glob? }` | `{ hits: [ { path, line?, text? } ], truncated? }` (≤ 200 hits, ≤ 20 000 files, files ≤ 2 MB, skips `.git`, `node_modules`, symlinks) |
| `shell.run` | `{ path, command, shell?: "cmd"\|"powershell", timeout_sec?, approved? }` | `{ output, exit_code, timed_out? }` (output ≤ 256 KB, timeout ≤ 600 s) |

**`http.request`** goes only to the model server the user configured, which
must be on the PC's loopback (`localhost`, `127.0.0.1`, `::1`; default LM
Studio `http://localhost:1234/v1`), and only `GET /models`,
`POST /chat/completions`, `POST /completions`, `POST /embeddings` (path
relative to that URL). Only `Content-Type` and `Accept` are forwarded (no
API key leaves the server). When models are switched off the answer is
`disabled`; when the local server is down, `failed` with a hint to start
LM Studio's server. The server side is an `http.RoundTripper`
(`node.Transport`), so the normal OpenAI-compatible client streams through
it unchanged: provider kind **`pc_node`**, base URL `device:<id>`.

**Paths.** Absolute PC paths, or relative ones that start with a shared
folder's name (`Docs/notes/a.txt`; else the first folder). The PC cleans the
path, resolves symlinks on its existing part and then requires it to be a
shared folder or inside one (case-insensitive on Windows). Refused: `..`
escapes, links leading out, `\\?\` and `\\.\` paths, NTFS alternate streams
(`a.txt:x`), NUL bytes; writes to read-only folders. Refusals are `denied`.

**`shell.run`** runs in a read-write shared folder with `cmd.exe /C` (or
PowerShell) on Windows, `/bin/sh -c` elsewhere, in its own process group
(killed as a tree on timeout or `cancel`). The PC's *Running commands*
setting decides: `off` (default) → `disabled`; `ask` → only with
`approved: true`, which the server sets after the user approved that call in
the online chat (the normal approval card; *Approve all* counts); `allow` →
runs. Commands are **not sandboxed** on the PC.

### Agent tools (server side)

While at least one node is online the agent gets `pc_list`, `pc_read`,
`pc_write`, `pc_search` and — if a node allows commands — `pc_run`, each
with an optional `pc` (name or id) argument, and a system-prompt section
listing the online PCs and their folders. `pc_write` asks first only in
*approve all* mode; `pc_run` asks unless that PC allows commands without
asking. A node that is offline gives a plain error ("… is offline: start sark
on that PC …"), also for `pc_node` providers.

### Requests from a node to the server (since 0.4.0)

A node may send `req` to the server; the server answers with `res` (and
`chunk`s first for streamed methods), using the node's `id` (`d1`, `d2`, …).
The node cancels with the event `cancel` `{ "id" }`. Only the methods below
are taken, only from `kind: "node"`, and only when the node announced the
method's capability in `hello`; anything else is `unsupported` / `denied`.
At most 16 requests per device at once. Requests end when the socket drops.

| method | capability | params | result |
|---|---|---|---|
| `sync.pull` | `sync` | `{ kind, after, limit?, with_keys? }` | `{ items: [SyncItem], next, remaining }` |
| `sync.push` | `sync` | `{ kind, items: [SyncItem] }` | `{ applied }` |
| `sync.status` | `sync` | `{}` | `{ max_seq, device_id }` |
| `chat.lock` | `sync` | `{ chat_uuid, lock: bool }` | `{ ok }`, or error `busy` when the chat runs online or on another PC |
| `llm.models` | `online_models` | `{ provider_uuid }` | `[ModelInfo]` of that server provider |
| `llm.stream` | `online_models` | `{ provider_uuid, request }` | chunks `{ "t": "text" }` / `{ "k": 1 }` (keep-alive, every 10 s), then `{ message, usage, stop_reason, cost_usd, priced }` |

`SyncItem` is `{ seq, kind, key, deleted?, data? }`; kinds in apply order:
`provider`, `model` (key `provider-uuid|model`), `project`, `chat`, `msg`,
`settings` (key `app`). The server tags what a PC pushed with
`dev:<id>` and never sends it back to that PC. `llm.stream` uses the
server's key and price table; the PC never sees the key. A `pc_node`
provider pointing at the asking PC is refused (the PC uses its local one).

Sync rules (internal/store/sync.go, internal/syncer): chats and projects
last-writer-wins by `updated_at` (ms; clocks of both sides should be
right), messages append-only, totals take the larger value, deletes are
tombstones. Providers are sent without `api_key` unless the PC's *Also sync
API keys* is on; the server keeps a PC's provider only with its key.

## Versioning

`welcome.protocol` is the protocol major (1). A device that sees a higher
major than it knows should tell the user to update. New methods, events and
fields may be added within a major; unknown ones are ignored, and unknown
methods are answered with `unsupported`.
