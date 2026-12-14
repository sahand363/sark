# sark

A self-hosted, minimal, coding-only AI agent with a web panel — a single static Go binary for Linux servers (amd64 / arm64).

> Inspired by Hark; not affiliated with Hark.

[English](#english) · [فارسی](#فارسی)

---

## English

### What it does
- **Web panel** (plain HTML/CSS/JS, embedded in the binary): chats and projects in the left sidebar, chat in the middle, and a **“Behind the scenes”** panel on the right that shows the raw system prompt, model requests/responses, tool calls and tool outputs. Dark/light themes and an RTL toggle (good for Persian).
- **Agent loop with tools**: `read_file`, `write_file`, `edit_file` (exact replace), `list_dir`, `shell` on the host, plus `ssh_exec`, `ssh_read_file`, `ssh_write_file` on your own remote servers.
- **Providers**: Anthropic (native API), OpenAI, Google Gemini, and any OpenAI-compatible base URL (OpenRouter, Ollama, vLLM, …). Several providers at once, API keys encrypted at rest, a *Test connection* button, and a model dropdown filled from each provider's model list (plus "Other…" for any id). A *Models* view shows every model as a card: test each one (green when it works, red with the error) and mark it Active; active models are the ones offered in the chat dropdown.
- **Streaming** over SSE with keep-alive pings. No client timeouts on model calls — slow models never time out.
- **Control**: *Stop* cancels immediately; *Pause* stops after the current step, lets you switch model, and *Resume* continues the same conversation.
- **Cost**: token usage and cost under every assistant message, total at the top of each chat, a per-chat **cost cap** (default $2) and an editable pricing table.
- **Auto-summarization** of old context: off / light (85%) / medium (70%, default) / aggressive (55%) of the model’s context window.
- **GitHub**: save a fine-grained token in Settings → GitHub, then give a project a repository. The agent clones it, edits it, and publishes either as a **pull request** on its own branch (`sark/chat-N`) or by **pushing straight to the base branch** — chosen per project. Never force-pushes; refuses to commit files that look like secrets; the token is passed to git through the environment and never written to disk or shown to the model.
- **Web**: the agent reads pages with `web_fetch` (no JavaScript). Tick **Chromium browser** in Settings → General → Web access and sark installs a headless Chromium by itself (via a small root helper, `sark-browser.path`), adding `browser_open` for pages that need JavaScript.
- **Interactive browser, server or your own Chrome** (v0.3.0): a persistent browser per chat driven with accessibility snapshots and element refs (`browser_navigate`, `browser_snapshot`, `browser_click`, `browser_type`, …). It runs on the server's headless Chromium, or — through the **sark Chrome extension** — in Chrome on your own PC with your logins, in its own orange "sark" tab group (see *Your PC's Chrome* below).
- **Exit proxy**: optionally browse through another server you own (e.g. in Iran) so country-restricted sites work — only listed sites or everything; sark gets no shell access there (see *Exit proxy* below).
- **Memory**: sark keeps short notes about you across chats (your stack, conventions, how you like answers). See, edit, add or delete them in Settings → Memory, or turn memory off.
- **Delete chats** from the sidebar (✕) or the chat header (🗑).
- **Project files**: each project has a Files tab (VS Code-style tree + editor, Ctrl+S to save). Edits you save are sent to the agent as a diff with your next message in that project, and saving refuses to overwrite a file the agent changed meanwhile.
- **Context budget**: Settings → General → "Max context sent per request" caps what each request carries (summarization and the verbatim tail are sized to it); old tool outputs are trimmed automatically.
- **Screenshots**: with Chromium enabled, the agent can take phone, tablet and desktop screenshots of pages (`browser_screenshot`) and look at them to check layout and mobile responsiveness (needs a model that can see images, e.g. Claude, Gemini, GPT-4o).
- **Backup models**: Settings → General → Backup models. If a chat's model fails (quota, credit, key, server), sark switches to the next one (up to 10) and keeps working. It waits 1 minute after an error before switching, and also switches when a model sends nothing at all for 30 minutes (adjustable), so slow thinking models get their time.
- **Lean context**: Settings → General → Auto-summarization → Lean sends only a summary plus the last few messages, which keeps requests small and cheap.
- **Prompt caching**: repeated parts of each request (instructions, tools, earlier messages) are read from the provider's cache, which cuts input cost by up to ~90% on Anthropic and ~50% or more on OpenAI, Gemini and DeepSeek.
- **Undo**: every user message that led to file changes gets an Undo button that puts those files back.
- **Plan, code search, background jobs**: a visible checklist for multi-step tasks, fast grep/glob tools, and dev servers or long builds running in the background.
- **AGENTS.md**: project rules in AGENTS.md (or CLAUDE.md) are read automatically, and sark keeps the file up to date.
- **Web search and real browser testing**: searches the web without an API key, and can click, type and read console errors in a headless browser to test the apps it builds.
- **Attachments**: attach, paste or drop images and text files into the chat.
- **Telegram**: chat with sark from a private Telegram bot (messages, photos, files, approval buttons) and get notified when tasks finish. Works with long polling, optional proxy.
- **Approvals**: autonomous / safe commands automatic, others need approval / approve every command — separately for the host and for remote servers. Plus an “ask me vs. autonomous” behaviour setting.

### Install (Ubuntu/Debian with systemd)
```bash
bash <(curl -Ls https://raw.githubusercontent.com/sahand363/sark/main/install.sh)
```
The installer shows step-by-step progress, detects your architecture, downloads the prebuilt binary from the latest GitHub release (no compiling on the server), verifies its checksum, creates the restricted system user `sark`, creates `/var/lib/sark` (data) and `/etc/sark` (config), asks for the admin username, password and port, installs and starts `sark.service`, then opens the menu.

Pin a version: `VERSION=v0.1.0 bash <(curl -Ls …/install.sh)`.

The installer refuses a release without `SHA256SUMS` (the download could not be verified). Override only if you trust it: `SARK_INSECURE=1 bash <(curl -Ls …/install.sh)` (or pass `--insecure`). `sark update` behaves the same way (`SARK_INSECURE=1 sark update`).

### Reaching the panel (since v0.2.0)
The panel listens on **0.0.0.0** (reachable from the internet) by default. **Use HTTPS** (menu → Issue SSL certificate) and a strong password. If you prefer it hidden, choose one:
- **SSH tunnel** (simplest, nothing exposed): on your computer run `ssh -L 8686:127.0.0.1:8686 root@YOUR_SERVER` and open `http://127.0.0.1:8686` while the SSH session is open (use your port if you changed it).
- **Reverse proxy** on the same server (nginx/Caddy with HTTPS) forwarding to `http://127.0.0.1:8686`.
- **Local only**: `sudo sark` → *Panel access* → `127.0.0.1`, or install with `BIND=127.0.0.1`, or `sudo sark setup --bind 127.0.0.1 && sudo systemctl restart sark`; then use the SSH tunnel or a reverse proxy above.

Note: v0.2.0 made local-only the default; v0.2.1 restores public as the default for configs without an explicit `"bind"`.

### The menu
Run `sark` as root (or `sudo sark`). The header shows the panel URL, the command to open the menu, the admin username, the version, the service state and HTTPS status.

Menu items: change admin username / password · change port · issue SSL certificate (Let’s Encrypt) · renew SSL · disable HTTPS · update to latest release · restart / stop / start service · view logs · service status · uninstall (optionally with data and the system user) · panel access (local only / public listen address).

**SSL**: uses the ACME HTTP-01 challenge on port 80. The domain must point to the server. If port 80 is busy, the menu shows which process holds it; a systemd service (e.g. nginx) is stopped for at most ~60 seconds and started again automatically. A daily `sark-renew.timer` renews certificates within 30 days of expiry.

### CLI
```
sark                 # admin menu (as root)
sark serve           # run the panel (systemd uses this)
sark setup           # first-time setup (installer uses this)
sark issue-cert --domain example.com --email you@example.com
sark renew-cert [--if-needed]
sark update [--force]
sark proxy --listen :8443 --user sark --pass-file F [--allow IP,CIDR] [--ports 8080] [--deny IP]   # exit proxy, on another server
sark version
```

### Security notes
- The panel has a single admin account (bcrypt password hash). Sessions use random tokens in an HttpOnly, SameSite=Strict cookie (Secure over HTTPS); state-changing API calls also require a custom header (CSRF protection). Repeated failed logins are rate-limited per IP. Changing the admin user or password from the menu signs out every session.
- The panel is public by default (see *Reaching the panel*). **Use HTTPS** (menu → Issue SSL certificate); over plain HTTP your password and API keys travel unencrypted. Switch to local only if you do not need direct access.
- API keys and SSH passwords/keys are encrypted with AES-256-GCM. The key file `/etc/sark/secret.key` is created at install time; whoever can read it and the database can decrypt them. Back both up together.
- The service runs as the unprivileged user `sark` with systemd hardening (`NoNewPrivileges`, `ProtectSystem=full`, `PrivateTmp`, …). Host file tools are confined to the **allowed directories** (symlinks are resolved). Shell commands run inside a **bubblewrap** sandbox when available: the whole filesystem is read-only except the allowed directories, and the config and data directories are hidden. If bubblewrap is missing or blocked (e.g. Ubuntu 24.04 restricts unprivileged user namespaces through AppArmor), sark logs a warning, shows a red banner in the panel, and asks for approval of **every** shell command (even in autonomous mode or after “Approve all”), because an unsandboxed command could read the encryption key and the database. To accept the risk anyway, set `SARK_ALLOW_UNSANDBOXED=1` in the service environment.
- The agent can only touch host paths the `sark` user may access. To let it work on a directory, add it in Settings and give the user access, e.g. `chown -R sark:sark /srv/myproject` or `setfacl -R -m u:sark:rwX /srv/myproject`.
- Remote servers: the agent has whatever rights the SSH account has. Prefer a dedicated non-root user and the “approve every command” mode for production servers. Host keys are pinned on first connection (trust on first use); a changed key is refused.
- GitHub: give the token access to only the repositories sark needs (Contents + Pull requests, read/write). Anyone who controls the server or the model's instructions can push with it. Prefer PR mode, and protect the base branch on GitHub if you want every change reviewed.
- “Safe commands” are a strict allow-list: the command is parsed like the shell would, every part of a pipeline must be a known read-only program, and programs with dangerous flags only pass with harmless flag shapes (e.g. `go vet ./...` yes, `go vet -vettool=…`, `go list -toolexec …`, `go env -w`, `sort -o`, `git diff --output`, `git -c …`, `git branch -D`, `find -exec` no). No redirections except to `/dev/null`, no `$`/backticks, no `VAR=…` prefixes, no programs given by path. Everything else asks you first in that mode. In that mode, writing git/go config files (`.git/`, `.gitconfig`, `.config/`) also asks first.
- Telegram pairing codes expire after 10 minutes; 5 wrong codes lock that Telegram account out for 15 minutes, and 10 wrong codes from anyone pause all pairing for an hour and replace the code. `/auto` (approvals off) asks for `/auto confirm` within 2 minutes and only works from the paired chat.
- Persona bot: the conversations you paste are private and only used when *you* chat with the bot. Other people only get the *public example lines* unless you tick the opt-in box (anyone could trick the bot into repeating its instructions).

### Exit proxy — browse through another server (since v0.2.2)
Some sites only work from a certain country (many Iranian sites refuse foreign IPs). If you have a server there (or anywhere else), sark's web tools can load pages through it — `web_fetch`, `web_search` and the Chromium tools. The other server only runs `sark proxy`, a small password-protected web proxy; **sark gets no shell, SSH or file access to it.**

1. Settings → **Exit proxy**: enter the other server's IP. Port (8443), user (sark) and a password are filled in for you.
2. Press **Generate setup command** and run one of the two commands on the other server as root:
   - *Recommended*: `curl -fsSL http://YOUR_PANEL:PORT/proxy-setup/<token>/install.sh | sudo bash` — everything (installer and binary, checksum-verified) comes from your own sark panel, so it works where GitHub is filtered. Valid for 30 minutes. The panel must be reachable from that server (public listen address); prefer HTTPS, because the script contains the proxy password.
   - *Fallback*: `curl -fsSL https://raw.githubusercontent.com/sahand363/sark/main/proxy-install.sh | sudo bash -s -- --port 8443 --user sark --pass '…' --allow SARK_SERVER_IP`
3. Choose **Only listed sites** (default list: `.ir`, `.ایران`, digikala.com, divar.ir, snapp.ir, aparat.com, …; editable) or **All browsing**, save, and press **Test**: it shows the IP websites now see.

The agent can force a route per call with `via: "proxy"` or `via: "direct"`. Local and private addresses always go direct. If the proxy is down, tools that need it fail with a clear error instead of going direct. Shell commands (`curl` etc.) are not affected.

On the other server the proxy runs as `sark-proxy.service` with systemd hardening (DynamicUser, no capabilities, read-only system), accepts only the allowed sark IP (`--allow`), only ports 80/443, and refuses to reach that server itself or any private network. Remove it there with `sudo /usr/local/sbin/sark-proxy-uninstall` (or `proxy-install.sh --uninstall`). By hand: `sark proxy --listen :8443 --user sark --pass-file /path --allow 1.2.3.4` (see `sark proxy -h`).

### Your PC's Chrome — the sark Chrome extension (since v0.3.0)
The agent's browser tools keep one browser open per chat and work like Playwright MCP: `browser_navigate` opens a page, `browser_snapshot` returns its accessibility tree with refs (`- button "Sign in" [ref=e12]`), and `browser_click` / `browser_type` / `browser_select` / `browser_hover` / `browser_press` act on those refs; `browser_tabs`, `browser_wait` and `browser_screenshot` complete the set. The older one-shot tools (`browser_open`, `browser_act`, `browser_screenshot` with a `url`) still work.

By default that browser is the server's headless Chromium. With the **sark Chrome extension** it can also be Chrome on your own computer:

1. Settings → **Browser** → **Download the Chrome extension (.zip)** (also attached to each GitHub release), unzip it, open `chrome://extensions`, turn on **Developer mode**, **Load unpacked**, pick the `sark-chrome-extension` folder.
2. Settings → Browser → **Pair a device** shows a one-time code (8 characters, 10 minutes). Click the sark icon in Chrome, enter the panel address, the code and a name for the PC.
3. In a chat, pick your PC in the **Browser** chip above the messages, or just tell the agent "use my PC Chrome". The first time in each chat the PC asks you to allow it (a Chrome notification; can be turned off per device).

What you get and what it cannot do:
- It works only in tabs of its own orange **sark** tab group (or a tab you add with *Share this tab*), only on `http(s)` pages, never on sites in the **blocked sites** list (e-mail, account and bank/payment sites by default; edit it in Settings → Browser), never on `chrome://` pages, other extensions or local files. The list is enforced by the extension *and* the server.
- The extension accepts only a short fixed list of DevTools commands and runs only its own page functions, so even a compromised server cannot read cookies, saved passwords or storage through it.
- Stop at any time: **Stop** in the popup, the **Allow sark on this PC** switch, or closing Chrome's "started debugging this browser" bar. **Revoke** a PC in Settings → Browser and its token stops working immediately (tokens are 256-bit, stored hashed).
- If the PC is offline the agent says so; it never silently falls back to the server browser.
- Typing into a password field asks for approval in chat (on by default). Screenshots: off / when the agent asks / after every action. With a contributor/training model mode, screenshots and page text may be used for training — keep screenshots off or on request there.
- Your PC's Chrome uses **your PC's own internet**; the exit proxy only applies to the server browser.
- Works with a plain `http://` panel, but then the PC's token and page content travel unencrypted — use HTTPS (menu → SSL), a VPN or an SSH tunnel.

Persian step-by-step guide: [`docs/chrome-extension-fa.md`](docs/chrome-extension-fa.md). Wire protocol (designed so a future folder helper can join as another device kind): [`docs/device-protocol.md`](docs/device-protocol.md).

### Messages while the agent works
You can keep writing while a task runs (web panel or Telegram). The message is queued and the agent reads it right after its current step, before it calls the model again; it treats it as a correction (applied now), new work (done after the current task) or a quick question (answered briefly). **Interrupt step** in the panel (or `/interrupt` in Telegram) cancels only the step that is running, such as a long command, so the agent reads your message immediately and keeps going. API: `POST /api/chats/{id}/interrupt`.

### License
MIT — see [LICENSE](LICENSE).

### Build from source
```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X github.com/sahand363/sark/internal/app.Version=v0.3.0" -o sark .
```
Releases are built by `.github/workflows/release.yml` when a `v*` tag is pushed.

---

## فارسی

<div dir="rtl">

### این برنامه چیست؟
یک ایجنت هوش مصنوعی برنامه‌نویسیِ سبک و خودمیزبان با پنل وب؛ یک فایل اجرایی واحد برای سرورهای لینوکس (amd64 و arm64).

> الهام‌گرفته از Hark؛ وابسته به Hark نیست.

### امکانات
- **پنل وب** سبک (HTML/CSS/JS ساده، داخل خود باینری): فهرست چت‌ها و پروژه‌ها در نوار سمت چپ، چت در وسط، و پنل **«پشت صحنه»** در سمت راست که پرامپت سیستم، درخواست‌ها و پاسخ‌های خام مدل، و فراخوانی ابزارها با ورودی و خروجی‌شان را نشان می‌دهد. تم تیره و روشن و دکمهٔ راست‌به‌چپ (RTL) برای فارسی.
- **ابزارهای ایجنت**: خواندن، نوشتن و ویرایش فایل، فهرست پوشه، اجرای فرمان روی سرور اصلی، و اجرای فرمان یا خواندن و نوشتن فایل روی سرورهای شخصی از طریق SSH.
- **ارائه‌دهنده‌ها**: Anthropic (API اصلی)، OpenAI، Google Gemini و هر سرویس سازگار با OpenAI (مثل OpenRouter و Ollama). کلیدها رمزنگاری‌شده ذخیره می‌شوند، دکمهٔ «تست اتصال» دارند، و مدل هر چت از لیست کشویی مدل‌های همان ارائه‌دهنده انتخاب می‌شود.
- **استریم زنده** با SSE و بدون محدودیت زمانی؛ مدل‌های کند هیچ‌وقت تایم‌اوت نمی‌شوند.
- **کنترل اجرا**: دکمهٔ «توقف» فوراً متوقف می‌کند؛ «مکث» بعد از مرحلهٔ جاری می‌ایستد تا بتوانید مدل را عوض کنید و با «ادامه» همان گفتگو را ادامه دهید.
- **هزینه**: تعداد توکن و هزینه زیر هر پاسخ، جمع هزینه بالای هر چت، **سقف هزینه** برای هر چت (پیش‌فرض ۲ دلار) و جدول قیمت قابل ویرایش.
- **خلاصه‌سازی خودکار** متن‌های قدیمی: خاموش / سبک (۸۵٪) / متوسط (۷۰٪، پیش‌فرض) / شدید (۵۵٪) از ظرفیت مدل.
- **تأیید فرمان‌ها**: کاملاً خودکار / فرمان‌های امن خودکار و بقیه با تأیید / تأیید همهٔ فرمان‌ها؛ جداگانه برای سرور اصلی و سرورهای شخصی.

### نصب (Ubuntu/Debian با systemd)
```bash
bash <(curl -Ls https://raw.githubusercontent.com/sahand363/sark/main/install.sh)
```
نصب‌کننده مراحل را با درصد پیشرفت نشان می‌دهد، معماری سرور را تشخیص می‌دهد، باینری آماده را از آخرین ریلیز گیت‌هاب دانلود و چک‌سام آن را بررسی می‌کند (روی سرور چیزی کامپایل نمی‌شود)، کاربر سیستمیِ محدود `sark` را می‌سازد، پوشه‌های `/var/lib/sark` و `/etc/sark` را ایجاد می‌کند، نام کاربری و رمز مدیر و پورت را می‌پرسد، سرویس را راه می‌اندازد و در پایان منو را باز می‌کند.

### منو
با دستور `sark` (به‌عنوان root) منو باز می‌شود. بالای منو آدرس پنل، دستور باز کردن منو، نام کاربری مدیر، نسخه، وضعیت سرویس و HTTPS نمایش داده می‌شود.

گزینه‌ها: تغییر نام کاربری و رمز مدیر، تغییر پورت، دریافت گواهی SSL از Let’s Encrypt، تمدید SSL، غیرفعال کردن HTTPS، به‌روزرسانی به آخرین نسخه، ری‌استارت / توقف / شروع سرویس، مشاهدهٔ لاگ‌ها، وضعیت سرویس، و حذف کامل (با امکان حذف داده‌ها و کاربر سیستمی).

**SSL**: دامنه باید به IP سرور اشاره کند و پورت ۸۰ از اینترنت در دسترس باشد. اگر پورت ۸۰ اشغال باشد، منو برنامهٔ اشغال‌کننده را نشان می‌دهد، آن را حداکثر حدود ۶۰ ثانیه متوقف می‌کند و دوباره راه می‌اندازد. تمدید خودکار هر روز بررسی می‌شود.

### پروکسی خروجی — مرور وب از طریق یک سرور دیگر (از نسخهٔ v0.2.2)
بعضی سایت‌ها فقط از داخل یک کشور خاص باز می‌شوند (مثلاً خیلی از سایت‌های ایرانی IP خارجی را رد می‌کنند). اگر در آن کشور (یا هر جای دیگر) سروری دارید، ابزارهای وب sark (`web_fetch`، `web_search` و مرورگر Chromium) می‌توانند صفحه‌ها را از طریق آن سرور باز کنند. روی آن سرور فقط یک پروکسی وبِ رمزدار (`sark proxy`) اجرا می‌شود و **sark هیچ دسترسی شل، SSH یا فایل به آن ندارد.**

۱. تنظیمات ← **Exit proxy**: آی‌پی سرور دوم را وارد کنید (پورت ۸۴۴۳، کاربر sark و رمز خودکار پر می‌شوند).
۲. دکمهٔ **Generate setup command** را بزنید و یکی از دو فرمان را روی سرور دوم با دسترسی root اجرا کنید. فرمان اول همه‌چیز را از خود پنل sark دانلود می‌کند (وقتی گیت‌هاب فیلتر است) و ۳۰ دقیقه اعتبار دارد؛ فرمان دوم از گیت‌هاب.
۳. حالت **Only listed sites** (فقط سایت‌های فهرست؛ پیش‌فرض: `.ir`، `.ایران` و سایت‌های پرکاربرد ایرانی) یا **All browsing** (همهٔ مرور وب) را انتخاب و ذخیره کنید و **Test** را بزنید تا آی‌پی‌ای که سایت‌ها می‌بینند نمایش داده شود.

حذف از سرور دوم: `sudo /usr/local/sbin/sark-proxy-uninstall`. راهنمای کامل فارسی: `docs/exit-proxy-fa.md`.

### Chrome کامپیوتر خودتان — افزونهٔ sark (از نسخهٔ v0.3.0)
ابزارهای مرورگر ایجنت حالا برای هر چت یک مرورگرِ باز نگه می‌دارند: `browser_navigate` صفحه را باز می‌کند، `browser_snapshot` ساختار صفحه را با شناسه‌هایی مثل `e12` برمی‌گرداند و `browser_click` / `browser_type` / `browser_select` روی همان شناسه‌ها کار می‌کنند.

این مرورگر به‌طور پیش‌فرض Chromium سرور است. با **افزونهٔ Chrome برای sark** می‌تواند Chrome روی کامپیوتر خودتان باشد (با حساب‌ها و اینترنت خودتان، فقط در گروه تبِ نارنجی «sark» و فقط وقتی اجازه بدهید):

۱. تنظیمات ← **Browser** ← **Download the Chrome extension**، فایل را Extract کنید، در `chrome://extensions` حالت **Developer mode** را روشن و با **Load unpacked** پوشهٔ `sark-chrome-extension` را انتخاب کنید.
۲. تنظیمات ← Browser ← **Pair a device** یک کد یک‌بارمصرف ۱۰ دقیقه‌ای می‌دهد. روی آیکون sark در Chrome بزنید و آدرس پنل، کد و یک اسم برای کامپیوتر را وارد کنید.
۳. در چت، از نشانک **Browser** کامپیوترتان را انتخاب کنید یا بنویسید «روی کروم پی‌سی‌م انجام بده».

سایت‌های ممنوع (ایمیل، حساب‌ها، بانک و درگاه پرداخت به‌طور پیش‌فرض)، صفحه‌های `chrome://` و فایل‌های کامپیوتر همیشه بسته‌اند؛ افزونه کوکی و رمزهای ذخیره‌شده را نمی‌خواند. دکمهٔ **Stop** در افزونه یا **Revoke** در پنل فوراً دسترسی را قطع می‌کند. پروکسی خروجی فقط روی مرورگر سرور اثر دارد. با پنل `http://` هم کار می‌کند ولی بدون رمزنگاری؛ HTTPS بهتر است. راهنمای کامل فارسی: `docs/chrome-extension-fa.md`.

### نکات امنیتی
- پنل به‌طور پیش‌فرض روی `0.0.0.0` گوش می‌دهد و از اینترنت باز می‌شود؛ حتماً **HTTPS** را فعال کنید و رمز قوی بگذارید. اگر می‌خواهید فقط محلی باشد، از منوی `sudo sark` گزینهٔ «Panel access» را روی `127.0.0.1` بگذارید و با `ssh -L 8686:127.0.0.1:8686 root@IP_SERVER` وصل شوید.
- اگر bubblewrap در دسترس نباشد (مثلاً در Ubuntu 24.04)، یک هشدار قرمز در پنل نشان داده می‌شود و هر فرمان شل نیاز به تأیید شما دارد.
- نصب‌کننده بدون فایل SHA256SUMS نصب نمی‌کند (مگر با `SARK_INSECURE=1`).
- کلیدهای API و رمزها/کلیدهای SSH با AES-256-GCM رمزنگاری می‌شوند. فایل کلید `/etc/sark/secret.key` هنگام نصب ساخته می‌شود؛ از آن همراه با دیتابیس نسخهٔ پشتیبان بگیرید.
- سرویس با کاربر بدون دسترسی `sark` و با محدودیت‌های systemd اجرا می‌شود. ابزارهای فایل فقط در **پوشه‌های مجاز** کار می‌کنند. فرمان‌های شل در صورت نصب بودن **bubblewrap** داخل سندباکس اجرا می‌شوند؛ کل فایل‌سیستم فقط‌خواندنی است جز پوشه‌های مجاز، و پوشه‌های تنظیمات و داده پنهان‌اند.
- برای اینکه ایجنت روی یک پوشه کار کند، آن را در تنظیمات اضافه کنید و به کاربر `sark` دسترسی بدهید، مثلاً: `chown -R sark:sark /srv/myproject`
- روی سرورهای شخصی، ایجنت همان دسترسی حساب SSH را دارد. برای سرورهای حساس از کاربر غیر root و حالت «تأیید همهٔ فرمان‌ها» استفاده کنید. کلید میزبان در اولین اتصال ذخیره می‌شود و تغییر آن رد می‌شود.

</div>
