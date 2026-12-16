# sark device protocol (v1)

How the user's own computers talk to the sark panel. Today the only device is
the **sark Chrome extension** (`kind: "chrome"`, capability `browser`). The
protocol is generic so a later folder helper (`kind: "node"`, working name
*sark-node*) can register the same way with other capabilities. That helper
is **not built yet**; its section below is a reservation, not an
implementation.

Code: `internal/devices` (relay, pairing), `internal/store/devices.go`
(table), `internal/browser/remote.go` (browser methods, server side),
`extension/background.js` (browser methods, device side).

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
| `type` | all | `hello`, `pair`, `paired`, `welcome`, `req`, `res`, `event`, `ping`, `pong`, `bye` |
| `id` | req/res | request id, unique per connection and direction; the server uses `s1`, `s2`, … |
| `method`, `params` | req | what to do, and its arguments (object) |
| `result` | res | success value (any JSON) |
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

Server → device: `config` (see welcome).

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

## Reserved: kind `node` (future folder helper)

Not implemented. The intent, so the relay does not need to change:

- Same socket, same pairing and token rules; `kind: "node"`.
- Capabilities such as `files` (list/read/write inside folders the user
  picked on that PC) and maybe `shell` — each one opt-in on the device, with
  its own allow-list enforced on the device, like the extension does.
- Methods namespaced by capability (`files.list`, `files.read`, …), same
  `req`/`res`/`event` frames and error codes.
- The server currently answers any `req` from a device with
  `unsupported`; devices only answer requests.

## Versioning

`welcome.protocol` is the protocol major (1). A device that sees a higher
major than it knows should tell the user to update. New methods, events and
fields may be added within a major; unknown ones are ignored, and unknown
methods are answered with `unsupported`.
