# Changelog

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
