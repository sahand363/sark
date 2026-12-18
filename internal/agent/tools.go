package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sahand363/sark/internal/app"
	"github.com/sahand363/sark/internal/llm"
	"github.com/sahand363/sark/internal/procx"
)

// maxToolOutput is the hard ceiling of one tool result; the setting
// Prefs.ToolOutMax (default 30000) cuts it further.
const maxToolOutput = 200000

func schema(s string) json.RawMessage { return json.RawMessage(s) }

// ToolDefs returns the tool list given to the model.
func ToolDefs(haveServers bool) []llm.ToolDef {
	shellDesc := "Run a shell command (/bin/sh -c) on the host as a restricted user, confined to the allowed directories. Returns stdout, stderr and exit code. Long-running commands are allowed up to the timeout."
	if runtime.GOOS == "windows" {
		shellDesc = "Run a command with cmd.exe /C on this Windows PC, starting in an allowed directory (use powershell -NoProfile -Command \"...\" for PowerShell). Not sandboxed: the user approves each command. Returns stdout, stderr and exit code."
	}
	defs := []llm.ToolDef{
		{Name: "read_file", Description: "Read a text file on the host (inside allowed directories). Returns lines prefixed with line numbers. Use offset/limit for large files.",
			Schema: schema(`{"type":"object","properties":{"path":{"type":"string","description":"Absolute path, or relative to the working directory"},"offset":{"type":"integer","description":"1-based first line"},"limit":{"type":"integer","description":"Max lines (default 2000)"}},"required":["path"]}`)},
		{Name: "write_file", Description: "Create or overwrite a file on the host with the given content. Parent directories are created.",
			Schema: schema(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`)},
		{Name: "edit_file", Description: "Replace an exact string in a host file. old_string must match exactly once (including whitespace) unless replace_all is true. Read the file first.",
			Schema: schema(`{"type":"object","properties":{"path":{"type":"string"},"old_string":{"type":"string"},"new_string":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["path","old_string","new_string"]}`)},
		{Name: "list_dir", Description: "List a directory on the host. depth 1-3 (default 1).",
			Schema: schema(`{"type":"object","properties":{"path":{"type":"string"},"depth":{"type":"integer"}},"required":["path"]}`)},
		{Name: "shell", Description: shellDesc,
			Schema: schema(`{"type":"object","properties":{"command":{"type":"string"},"cwd":{"type":"string","description":"Working directory (must be inside an allowed directory)"},"timeout_sec":{"type":"integer"},"background":{"type":"boolean","description":"Start it in the background and return at once with a job id (for dev servers, watchers, long builds). Read its output with job_output."}},"required":["command"]}`)},
		{Name: "grep", Description: "Search file contents on the host with a regular expression (Go RE2 syntax). Skips .git, node_modules, vendor, build output and binary files. Returns path:line: text. Much cheaper than shell grep.",
			Schema: schema(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory or file (default: working directory)"},"include":{"type":"string","description":"Only files whose name matches this glob, e.g. *.go"},"ignore_case":{"type":"boolean"},"max_results":{"type":"integer","description":"Default 100"}},"required":["pattern"]}`)},
		{Name: "glob", Description: "Find files by name pattern on the host, e.g. **/*.ts or src/**/test_*.py. Returns matching paths, newest first.",
			Schema: schema(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string","description":"Base directory (default: working directory)"}},"required":["pattern"]}`)},
		{Name: "job_output", Description: "Read the latest output of a background shell job (and whether it is still running). Without id, lists the jobs.",
			Schema: schema(`{"type":"object","properties":{"id":{"type":"integer"},"lines":{"type":"integer","description":"Last N lines (default 80)"}}}`)},
		{Name: "job_stop", Description: "Stop a background shell job.",
			Schema: schema(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`)},
		{Name: "update_plan", Description: "Write or update your plan for the current task as a short checklist the user can see. Use it for any task with 3 or more steps: make the plan first, then mark each step in_progress/done as you go. Send the whole list each time.",
			Schema: schema(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","properties":{"text":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","done"]}},"required":["text","status"]}}},"required":["items"]}`)},
	}
	if haveServers {
		defs = append(defs,
			llm.ToolDef{Name: "ssh_exec", Description: "Run a shell command on a configured remote server via SSH.",
				Schema: schema(`{"type":"object","properties":{"server":{"type":"string","description":"Server name"},"command":{"type":"string"},"timeout_sec":{"type":"integer"}},"required":["server","command"]}`)},
			llm.ToolDef{Name: "ssh_read_file", Description: "Read a file on a remote server (max 2 MiB).",
				Schema: schema(`{"type":"object","properties":{"server":{"type":"string"},"path":{"type":"string"}},"required":["server","path"]}`)},
			llm.ToolDef{Name: "ssh_write_file", Description: "Write (overwrite) a file on a remote server. Parent directories are created.",
				Schema: schema(`{"type":"object","properties":{"server":{"type":"string"},"path":{"type":"string"},"content":{"type":"string"}},"required":["server","path","content"]}`)},
		)
	}
	return defs
}

// viaProp is the per-call exit-proxy override, offered when one is set up.
const viaProp = `"via":{"type":"string","enum":["auto","proxy","direct"],"description":"auto (default): follow the exit-proxy rule in Settings; proxy: load through the user's other server (its IP); direct: from this server"}`

// WebToolDefs returns web_fetch, and browser_open when Chromium is enabled.
// With proxy set, every web tool takes a "via" argument.
func WebToolDefs(browser, proxy bool) []llm.ToolDef {
	defs := []llm.ToolDef{
		{Name: "web_search", Description: "Search the web (DuckDuckGo) and get the top results with titles, links and snippets. Use it to find documentation, error messages, library versions and examples; then read a result with web_fetch.",
			Schema: schema(`{"type":"object","properties":{"query":{"type":"string"},"max_results":{"type":"integer","description":"Default 8, max 20"}},"required":["query"]}`)},
		{Name: "web_fetch", Description: "Download a web page or URL (docs, READMEs, APIs, search results pages, raw files) and return it as readable text with links. JavaScript does not run. Long pages are paged: use offset to read further.",
			Schema: schema(`{"type":"object","properties":{"url":{"type":"string"},"raw":{"type":"boolean","description":"Return the raw HTML/body instead of text"},"offset":{"type":"integer","description":"Character offset for long pages"}},"required":["url"]}`)},
	}
	if browser {
		defs = append(defs, llm.ToolDef{Name: "browser_open", Description: "Open a URL in a headless Chromium browser (JavaScript runs) and return the rendered page as text. Use it when web_fetch returns an empty or JavaScript-only page, or to check what a web app you built actually shows.",
			Schema: schema(`{"type":"object","properties":{"url":{"type":"string"},"wait_ms":{"type":"integer","description":"How long to let the page run scripts (default 3000, max 30000)"},"offset":{"type":"integer"}},"required":["url"]}`)},
			llm.ToolDef{Name: "browser_act", Description: "Use a real headless browser on a page: click buttons or links (by CSS selector or visible text), type into fields, press keys, wait for elements, run JavaScript, then read the page text, its console errors and (optionally) a screenshot. Use it to test web apps you build end to end: log in, fill forms, check that buttons work and nothing throws. Each call starts a fresh browser (no cookies kept), so put the whole flow in one call. For step-by-step work in a browser that stays open (and for the user's own Chrome) use browser_navigate / browser_snapshot / browser_click instead.",
				Schema: schema(`{"type":"object","properties":{"url":{"type":"string"},"device":{"type":"string","enum":["desktop","tablet","phone"]},"screenshot":{"type":"boolean","description":"Attach a screenshot of the final state (vision models only)"},"actions":{"type":"array","items":{"type":"object","properties":{"type":{"type":"string","enum":["click","type","press","wait","eval","navigate","scroll"]},"selector":{"type":"string"},"text":{"type":"string","description":"Text to type, or the visible text of the element to click/wait for"},"key":{"type":"string","description":"For press: Enter, Tab, Escape, Backspace, Space, ArrowUp/Down/Left/Right"},"js":{"type":"string","description":"For eval: a JavaScript expression; its value is reported"},"url":{"type":"string"},"ms":{"type":"integer"},"y":{"type":"integer"}},"required":["type"]}}},"required":["url"]}`)},
			screenshotToolDef(true))
	}
	if proxy {
		for i := range defs {
			defs[i].Schema = withVia(defs[i].Schema)
			defs[i].Description += " Through the exit proxy when the rule says so; set via to force proxy or direct."
		}
	}
	return defs
}

// withVia adds the via property to a tool's JSON schema.
func withVia(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	props, _ := m["properties"].(map[string]any)
	if props == nil {
		return raw
	}
	var v map[string]any
	_ = json.Unmarshal([]byte("{"+viaProp+"}"), &v)
	props["via"] = v["via"]
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}

// MemoryToolDefs returns the memory tools.
func MemoryToolDefs(enabled bool) []llm.ToolDef {
	if !enabled {
		return nil
	}
	return []llm.ToolDef{
		{Name: "memory_save", Description: "Remember a durable fact or preference about the user for future chats (one short sentence). Use id to rewrite an existing memory instead of adding a duplicate.",
			Schema: schema(`{"type":"object","properties":{"text":{"type":"string"},"id":{"type":"integer","description":"Existing memory id to replace"}},"required":["text"]}`)},
		{Name: "memory_delete", Description: "Forget a memory by id (when it is wrong, outdated, or the user asks).",
			Schema: schema(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`)},
	}
}

// GitHubToolDefs returns the GitHub tools when the project is connected.
func GitHubToolDefs(connected bool) []llm.ToolDef {
	if !connected {
		return nil
	}
	return []llm.ToolDef{
		{Name: "github_sync", Description: "Clone the project's GitHub repository (first time) or fetch and update it, and switch to the branch this chat works on. Returns git status. Local changes are kept.",
			Schema: schema(`{"type":"object","properties":{}}`)},
		{Name: "github_publish", Description: "Commit all changes in the checkout and push them to GitHub (to this chat's branch with a pull request, or straight to the base branch, depending on the project's mode). Never force-pushes. Returns the commit and the pull request link.",
			Schema: schema(`{"type":"object","properties":{"message":{"type":"string","description":"Commit message: a short summary line, optionally a blank line and details"},"pr_title":{"type":"string","description":"Pull request title (PR mode; defaults to the first line of the message)"},"pr_body":{"type":"string","description":"Pull request description in Markdown (PR mode)"}},"required":["message"]}`)},
	}
}

// ---------- path confinement ----------

type confine struct {
	allowed []string // cleaned, symlink-resolved
	workdir string
}

func newConfine(allowed []string, workdir string) *confine {
	c := &confine{}
	for _, d := range allowed {
		d = strings.TrimSpace(d)
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		if r, err := filepath.EvalSymlinks(d); err == nil {
			d = r
		}
		c.allowed = append(c.allowed, filepath.Clean(d))
	}
	c.workdir = workdir
	if c.workdir == "" && len(c.allowed) > 0 {
		c.workdir = c.allowed[0]
	}
	return c
}

func within(p, dir string) bool {
	if dir == "/" {
		return true
	}
	if runtime.GOOS == "windows" { // NTFS paths are case-insensitive; "C:\\" ends in a separator
		p, dir = strings.ToLower(p), strings.ToLower(strings.TrimRight(dir, `\`))
	}
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// resolve turns a user path into an absolute path and verifies it is inside
// an allowed directory, following symlinks of the existing part of the path.
func (c *confine) resolve(p string) (string, error) {
	if len(c.allowed) == 0 {
		return "", errors.New("no allowed directories are configured on the host; ask the user to add one in Settings")
	}
	if p == "" {
		p = "."
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.workdir, p)
	}
	p = filepath.Clean(p)
	// resolve symlinks on the longest existing prefix
	existing, rest := p, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		rest = filepath.Join(filepath.Base(existing), rest)
		if parent == existing {
			break
		}
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		real = existing
	}
	full := filepath.Join(real, rest)
	if within(full, app.ConfigDir()) || (within(full, app.DataDir()) && strings.HasPrefix(filepath.Base(full), "data.db")) {
		return "", fmt.Errorf("access to %s is not allowed", p)
	}
	for _, d := range c.allowed {
		if within(full, d) {
			return full, nil
		}
	}
	return "", fmt.Errorf("path %s is outside the allowed directories (%s)", p, strings.Join(c.allowed, ", "))
}

// ---------- host tools ----------

func toolReadFile(c *confine, args map[string]any) (string, error) {
	p, err := c.resolve(str(args, "path"))
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory; use list_dir", p)
	}
	if st.Size() > 20<<20 {
		return "", fmt.Errorf("file is too large (%d bytes)", st.Size())
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(b[:min(len(b), 8000)], 0) >= 0 {
		return "", errors.New("file looks binary")
	}
	lines := strings.Split(string(b), "\n")
	off := intArg(args, "offset", 1)
	if off < 1 {
		off = 1
	}
	lim := intArg(args, "limit", 2000)
	if lim < 1 {
		lim = 2000
	}
	var sb strings.Builder
	end := min(len(lines), off-1+lim)
	for i := off - 1; i < end; i++ {
		fmt.Fprintf(&sb, "%6d\t%s\n", i+1, lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&sb, "… (%d more lines; use offset=%d)\n", len(lines)-end, end+1)
	}
	if sb.Len() == 0 {
		return "(empty file)", nil
	}
	return sb.String(), nil
}

func toolWriteFile(c *confine, args map[string]any) (string, error) {
	p, err := c.resolve(str(args, "path"))
	if err != nil {
		return "", err
	}
	content := str(args, "content")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrote %d bytes to %s", len(content), p), nil
}

func toolEditFile(c *confine, args map[string]any) (string, error) {
	p, err := c.resolve(str(args, "path"))
	if err != nil {
		return "", err
	}
	old, nw := str(args, "old_string"), str(args, "new_string")
	if old == "" {
		return "", errors.New("old_string must not be empty")
	}
	if old == nw {
		return "", errors.New("old_string and new_string are identical")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	s := string(b)
	n := strings.Count(s, old)
	if n == 0 {
		return "", errors.New("old_string not found in file (it must match exactly, including whitespace)")
	}
	all, _ := args["replace_all"].(bool)
	if n > 1 && !all {
		return "", fmt.Errorf("old_string matches %d times; add more context to make it unique or set replace_all", n)
	}
	if all {
		s = strings.ReplaceAll(s, old, nw)
	} else {
		s = strings.Replace(s, old, nw, 1)
	}
	st, _ := os.Stat(p)
	if err := os.WriteFile(p, []byte(s), st.Mode().Perm()); err != nil {
		return "", err
	}
	return fmt.Sprintf("Replaced %d occurrence(s) in %s", map[bool]int{true: n, false: 1}[all], p), nil
}

func toolListDir(c *confine, args map[string]any) (string, error) {
	p, err := c.resolve(str(args, "path"))
	if err != nil {
		return "", err
	}
	depth := min(max(intArg(args, "depth", 1), 1), 3)
	var sb strings.Builder
	count := 0
	var walk func(dir, prefix string, d int)
	walk = func(dir, prefix string, d int) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			fmt.Fprintf(&sb, "%s[error: %v]\n", prefix, err)
			return
		}
		sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
		for _, e := range ents {
			if count >= 1000 {
				return
			}
			count++
			info, _ := e.Info()
			switch {
			case e.IsDir():
				fmt.Fprintf(&sb, "%s%s/\n", prefix, e.Name())
				if d < depth && e.Name() != ".git" && e.Name() != "node_modules" {
					walk(filepath.Join(dir, e.Name()), prefix+"  ", d+1)
				}
			case info != nil && info.Mode()&fs.ModeSymlink != 0:
				fmt.Fprintf(&sb, "%s%s@\n", prefix, e.Name())
			case info != nil:
				fmt.Fprintf(&sb, "%s%s  (%d B)\n", prefix, e.Name(), info.Size())
			default:
				fmt.Fprintf(&sb, "%s%s\n", prefix, e.Name())
			}
		}
	}
	walk(p, "", 1)
	if count >= 1000 {
		sb.WriteString("… (truncated at 1000 entries)\n")
	}
	if sb.Len() == 0 {
		return p + " is empty", nil
	}
	return p + "\n" + sb.String(), nil
}

var (
	bwrapOnce sync.Once
	bwrapOK   bool
)

// SandboxAvailable reports whether bubblewrap works on this host.
func SandboxAvailable() bool {
	bwrapOnce.Do(func() {
		path, err := exec.LookPath("bwrap")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		bwrapOK = exec.CommandContext(ctx, path, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--unshare-pid", "--die-with-parent", "true").Run() == nil
	})
	return bwrapOK
}

// UnsandboxedOverride reports whether the admin explicitly accepted running
// shell commands without the sandbox and without per-command approval
// (environment SARK_ALLOW_UNSANDBOXED=1 on the service).
func UnsandboxedOverride() bool {
	return os.Getenv(strings.ToUpper(app.Name)+"_ALLOW_UNSANDBOXED") == "1"
}

// ShellNeedsForcedApproval reports that every host shell command must be
// approved because the sandbox is missing: without bubblewrap a command can
// read the service user's files, including the encryption key and the database.
func ShellNeedsForcedApproval() bool {
	return !SandboxAvailable() && !UnsandboxedOverride()
}

// SandboxWarning is the notice shown (log, panel) when the sandbox is missing.
func SandboxWarning() string {
	if SandboxAvailable() {
		return ""
	}
	if runtime.GOOS == "windows" {
		if UnsandboxedOverride() {
			return ""
		}
		return "Windows has no sandbox for the agent's shell commands (cmd.exe), so every shell command needs your approval."
	}
	if UnsandboxedOverride() {
		return "Sandbox unavailable (bubblewrap missing or blocked, e.g. by Ubuntu 24.04's AppArmor user-namespace restriction). Shell commands run UNSANDBOXED and can read the encryption key and the database; per-command approval was turned off with " + strings.ToUpper(app.Name) + "_ALLOW_UNSANDBOXED=1."
	}
	return "Sandbox unavailable (bubblewrap missing or blocked, e.g. by Ubuntu 24.04's AppArmor user-namespace restriction). Shell commands run unsandboxed, so every shell command now needs your approval."
}

func toolShell(ctx context.Context, c *confine, args map[string]any, defTimeout int) (string, error) {
	command := str(args, "command")
	if strings.TrimSpace(command) == "" {
		return "", errors.New("empty command")
	}
	cwdArg := str(args, "cwd")
	if cwdArg == "" {
		cwdArg = c.workdir
	}
	cwd, err := c.resolve(cwdArg)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", fmt.Errorf("working directory %s does not exist", cwd)
	}
	timeout := intArg(args, "timeout_sec", defTimeout)
	if timeout <= 0 || timeout > defTimeout*4 {
		timeout = defTimeout
	}
	if b, _ := args["background"].(bool); b {
		return startJob(c, cwd, command)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	cmd, sandboxed := shellCmd(ctx, c, cwd, command)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	start := time.Now()
	runErr := cmd.Run()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	res := clip(out.String())
	if res == "" {
		res = "(no output)"
	}
	footer := fmt.Sprintf("\n[exit code %d, %.1fs%s]", code, time.Since(start).Seconds(), map[bool]string{true: ", sandboxed", false: ""}[sandboxed])
	if ctx.Err() == context.DeadlineExceeded {
		return res + fmt.Sprintf("\n[killed: timeout after %ds; for servers or long builds use background:true]", timeout), errors.New("command timed out")
	}
	if ctx.Err() != nil {
		return res + "\n[cancelled]", ctx.Err()
	}
	var ee *exec.ExitError
	if runErr != nil && !errors.As(runErr, &ee) {
		return "", runErr
	}
	return res + footer, nil
}

// shellCmd builds the (sandboxed when possible) /bin/sh command.
func shellCmd(ctx context.Context, c *confine, cwd, command string) (*exec.Cmd, bool) {
	var cmd *exec.Cmd
	sandboxed := SandboxAvailable()
	if sandboxed {
		a := []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp"}
		for _, hide := range []string{app.ConfigDir(), app.DataDir()} {
			if _, err := os.Stat(hide); err == nil {
				a = append(a, "--tmpfs", hide)
			}
		}
		for _, d := range c.allowed {
			if _, err := os.Stat(d); err == nil {
				a = append(a, "--bind", d, d)
			}
		}
		a = append(a, "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--die-with-parent", "--new-session",
			"--chdir", cwd, "--", "/bin/sh", "-c", command)
		cmd = exec.CommandContext(ctx, "bwrap", a...)
	} else {
		name, args := procx.Shell(command, false)
		cmd = exec.CommandContext(ctx, name, args...)
		cmd.Dir = cwd
	}
	if runtime.GOOS == "windows" {
		// cmd.exe needs SystemRoot, PATHEXT, COMSPEC etc.; keep the user's
		// environment and add the quiet flags (no sandbox on Windows).
		cmd.Env = append(os.Environ(), "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0")
	} else {
		cmd.Env = []string{
			"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"HOME=" + cwd, "LANG=C.UTF-8", "TERM=dumb", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0", "DEBIAN_FRONTEND=noninteractive",
		}
	}
	procx.Group(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return procx.Kill(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd, sandboxed
}

// ---------- helpers ----------

func str(m map[string]any, k string) string {
	if v, ok := m[k].(string); ok {
		return v
	}
	return ""
}

func intArg(m map[string]any, k string, def int) int {
	switch v := m[k].(type) {
	case float64:
		return int(v)
	case string:
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil {
			return n
		}
	}
	return def
}

func clip(s string) string { return clipTo(s, maxToolOutput) }

// clipTo keeps the first two thirds and the last third of n bytes of s.
func clipTo(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	h := n * 2 / 3
	t := n - h
	for h > 0 && !utf8.RuneStart(s[h]) {
		h--
	}
	st := len(s) - t
	for st < len(s) && !utf8.RuneStart(s[st]) {
		st++
	}
	return s[:h] + fmt.Sprintf("\n…[%d bytes omitted; limit %d, Settings > Context]…\n", st-h, n) + s[st:]
}
