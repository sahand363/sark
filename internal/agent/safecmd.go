package agent

import (
	"path/filepath"
	"strings"
)

// ---------- safe-command classification ----------
//
// IsSafeCommand decides whether a shell command may run without asking the
// user in the "safe" approval mode. It is a strict allow-list: the command is
// tokenized like /bin/sh would (quotes, operators, redirections), every
// pipeline segment must be a known read-only program, and programs that have
// flags which write files or run other programs only pass with flag shapes
// known to be harmless. Anything not understood needs approval.

// plainSafe programs have no flag that writes files or runs other programs.
var plainSafe = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true, "pwd": true, "echo": true, "grep": true, "egrep": true,
	"stat": true, "du": true, "df": true, "which": true, "whoami": true, "id": true, "uname": true, "printenv": true,
	"diff": true, "cut": true, "tr": true, "basename": true, "dirname": true, "realpath": true, "readlink": true,
	"md5sum": true, "sha1sum": true, "sha256sum": true, "ps": true, "free": true, "uptime": true, "nproc": true,
	"lsb_release": true, "jq": true, "true": true, "test": true, "column": true, "nl": true, "lscpu": true, "lsblk": true,
}

// checked programs are read-only only with some flag shapes.
var checked = map[string]func(args []string) bool{
	"find": func(a []string) bool {
		for _, x := range a {
			switch x {
			case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprint0", "-fprintf", "-fls":
				return false
			}
		}
		return true
	},
	"sort": func(a []string) bool { return !hasShort(a, "o") && !hasLong(a, "output", "compress-program") },
	"uniq": func(a []string) bool { return len(operands(a, "f", "s", "w")) <= 1 }, // uniq IN OUT writes OUT
	"tree": func(a []string) bool { return !hasShort(a, "oR") && !hasLong(a, "output") },
	"rg":   func(a []string) bool { return !hasLong(a, "pre") },
	"file": func(a []string) bool { return !hasShort(a, "C") && !hasLong(a, "compile") },
	"ss":   func(a []string) bool { return !hasShort(a, "K") && !hasLong(a, "kill") },
	"hostname": func(a []string) bool {
		return onlyFlags(a, "-f", "-s", "-i", "-I", "-d", "-A", "--fqdn", "--long", "--short", "--ip-address", "--all-ip-addresses", "--domain")
	},
	"date": func(a []string) bool {
		if hasShort(a, "s") || hasLong(a, "set") {
			return false
		}
		for _, x := range a { // `date MMDDhhmm` sets the clock; only +FORMAT operands are read-only
			if !strings.HasPrefix(x, "-") && !strings.HasPrefix(x, "+") {
				return false
			}
		}
		return true
	},
	"git": gitSafe,
	"go":  goSafe,
	"systemctl": func(a []string) bool {
		return len(a) > 0 && oneOf(a[0], "status", "is-active", "is-enabled", "list-units")
	},
	"docker":     func(a []string) bool { return len(a) > 0 && oneOf(a[0], "ps", "images", "logs", "inspect") },
	"node":       func(a []string) bool { return len(a) == 1 && oneOf(a[0], "--version", "-v") },
	"python3":    func(a []string) bool { return len(a) == 1 && oneOf(a[0], "--version", "-V") },
	"npm":        func(a []string) bool { return len(a) > 0 && oneOf(a[0], "ls", "list", "view", "--version") },
	"journalctl": func(a []string) bool { return !hasLong(a, journalctlWrites...) },
}

var journalctlWrites = []string{"vacuum-size", "vacuum-time", "vacuum-files", "rotate", "flush", "sync", "relinquish-var",
	"smart-relinquish-var", "setup-keys", "update-catalog", "cursor-file"}

// IsSafeCommand returns true for read-only commands that can run without approval.
func IsSafeCommand(cmd string) bool {
	words, ok := lexShell(cmd)
	if !ok {
		return false
	}
	words, ok = dropNullRedirects(words)
	if !ok {
		return false
	}
	var seg []shWord
	for i := 0; i <= len(words); i++ {
		if i < len(words) && !words[i].op {
			seg = append(seg, words[i])
			continue
		}
		if i < len(words) && !oneOf(words[i].s, "|", "||", "&&", ";") {
			return false
		}
		if !segmentSafe(seg) {
			return false
		}
		seg = nil
	}
	return true
}

func segmentSafe(seg []shWord) bool {
	if len(seg) == 0 {
		return true // empty segment, e.g. a trailing ";"
	}
	name := seg[0].s
	// VAR=value prefixes change the environment (GIT_*, LD_PRELOAD, …); a path
	// may point at a program the agent wrote itself.
	if name == "" || seg[0].glob || strings.ContainsAny(name, "=/") || name != filepath.Base(name) {
		return false
	}
	args := make([]string, 0, len(seg)-1)
	glob := false
	for _, w := range seg[1:] {
		args = append(args, w.s)
		glob = glob || w.glob
	}
	if plainSafe[name] {
		return true // file names expanded from a glob cannot turn into a harmful flag here
	}
	fn, ok := checked[name]
	if !ok {
		return false
	}
	// An unquoted glob could expand to a file named like a flag (e.g. "-delete").
	return !glob && fn(args)
}

func gitSafe(a []string) bool {
	if len(a) == 0 {
		return false // "git -c …", "git -C …", "git --exec-path" etc. are never auto-approved
	}
	sub, rest := a[0], a[1:]
	// Options that write a file or run an external program in the read-only subcommands.
	if hasLong(rest, "output", "ext-diff", "textconv", "open-files-in-pager", "exec") {
		return false
	}
	switch sub {
	case "status", "log", "diff", "show", "shortlog", "blame", "ls-files", "rev-parse", "describe":
		return true
	case "branch":
		return listOnly(rest, "arvli", map[string]bool{"all": true, "remotes": true, "verbose": true, "list": true, "show-current": true,
			"merged": true, "no-merged": true, "contains": true, "no-contains": true, "points-at": true, "sort": true, "format": true,
			"color": true, "no-color": true, "column": true, "no-column": true, "abbrev": true, "no-abbrev": true, "ignore-case": true, "omit-empty": true})
	case "tag":
		return listOnly(rest, "ln0123456789", map[string]bool{"list": true, "contains": true, "no-contains": true, "merged": true,
			"no-merged": true, "points-at": true, "sort": true, "format": true, "column": true, "no-column": true, "ignore-case": true})
	case "remote":
		return len(rest) == 0 || (len(rest) == 1 && oneOf(rest[0], "-v", "--verbose")) || (len(rest) == 2 && rest[0] == "get-url")
	}
	return false
}

// listOnly accepts git branch/tag invocations that only list: every flag is
// known, and names (which would create, rename or delete) are only allowed
// once a list-mode flag makes them patterns.
func listOnly(a []string, shorts string, longs map[string]bool) bool {
	list := false
	var pos []string
	for _, x := range a {
		switch {
		case x == "--":
			return false
		case strings.HasPrefix(x, "--"):
			n, _, _ := strings.Cut(x[2:], "=")
			if !longs[n] {
				return false
			}
			list = list || oneOf(n, "list", "contains", "no-contains", "merged", "no-merged", "points-at")
		case strings.HasPrefix(x, "-") && len(x) > 1:
			for _, c := range x[1:] {
				if !strings.ContainsRune(shorts, c) {
					return false
				}
				list = list || c == 'l' || c == 'n'
			}
		default:
			pos = append(pos, x)
		}
	}
	return len(pos) == 0 || list
}

func goSafe(a []string) bool {
	if len(a) == 0 {
		return false
	}
	sub, rest := a[0], a[1:]
	switch sub {
	case "version":
		return goFlags(rest, []string{"m", "v", "json"}, nil)
	case "env": // -w / -u write the go env file
		return goFlags(rest, []string{"json", "changed"}, nil)
	case "list": // -toolexec, -exec, -mod=mod, -modfile, -overlay … are refused
		return goFlags(rest, []string{"m", "json", "deps", "e", "test", "find", "versions", "u", "retracted"}, []string{"f"})
	case "vet": // plain package patterns only; -vettool and build flags need approval
		return goFlags(rest, []string{"json"}, nil)
	case "doc": // -http starts a server
		return goFlags(rest, []string{"all", "short", "src", "u", "c", "cmd"}, nil)
	}
	return false
}

// goFlags checks Go-style flags (-name, --name, -name=value) against an
// allow-list. Flags in withValue take the next word as their value.
func goFlags(a []string, allowed, withValue []string) bool {
	for i := 0; i < len(a); i++ {
		x := a[i]
		if x == "--" {
			return true
		}
		if !strings.HasPrefix(x, "-") || x == "-" {
			continue
		}
		n, _, hasVal := strings.Cut(strings.TrimLeft(x, "-"), "=")
		switch {
		case oneOf(n, withValue...):
			if !hasVal {
				i++
			}
		case oneOf(n, allowed...):
		default:
			return false
		}
	}
	return true
}

// hasShort reports a short-option cluster ("-uo", "-o") containing any of letters.
func hasShort(a []string, letters string) bool {
	for _, x := range a {
		if x == "--" {
			return false
		}
		if len(x) > 1 && x[0] == '-' && x[1] != '-' && strings.ContainsAny(x[1:], letters) {
			return true
		}
	}
	return false
}

// hasLong reports a long option naming any of names, including the
// unambiguous abbreviations GNU getopt and git accept ("--out" = "--output").
func hasLong(a []string, names ...string) bool {
	for _, x := range a {
		if x == "--" {
			return false
		}
		if !strings.HasPrefix(x, "--") || len(x) == 2 {
			continue
		}
		n, _, _ := strings.Cut(x[2:], "=")
		for _, want := range names {
			if strings.HasPrefix(want, n) {
				return true
			}
		}
	}
	return false
}

// operands returns non-flag arguments; shortWithValue flags consume the next word.
func operands(a []string, shortWithValue ...string) []string {
	var out []string
	for i := 0; i < len(a); i++ {
		x := a[i]
		switch {
		case x == "--":
			return append(out, a[i+1:]...)
		case strings.HasPrefix(x, "-") && len(x) > 1:
			if len(x) == 2 && oneOf(x[1:], shortWithValue...) {
				i++
			}
		default:
			out = append(out, x)
		}
	}
	return out
}

func onlyFlags(a []string, allowed ...string) bool {
	for _, x := range a {
		if !oneOf(x, allowed...) {
			return false
		}
	}
	return true
}

func oneOf(s string, list ...string) bool {
	for _, x := range list {
		if s == x {
			return true
		}
	}
	return false
}

// shWord is one token of a shell command: a word (after quote removal) or an operator.
type shWord struct {
	s    string
	op   bool // |, ||, &&, ;, or a redirection such as ">", "2>", "2>&", "&>"
	glob bool // has an unquoted *, ? or [
}

// lexShell splits cmd the way /bin/sh would for a simple command list. It
// returns ok=false for anything it does not model exactly: expansions ($, `),
// escapes, subshells, braces, comments, here-docs, background jobs and newlines.
func lexShell(cmd string) (words []shWord, ok bool) {
	var cur strings.Builder
	inWord, glob := false, false
	flush := func() {
		if inWord {
			words = append(words, shWord{s: cur.String(), glob: glob})
		}
		cur.Reset()
		inWord, glob = false, false
	}
	rs := []rune(cmd)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		next := rune(0)
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		switch c {
		case ' ', '\t':
			flush()
		case '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil, false
			}
			cur.WriteString(string(rs[i+1 : j]))
			inWord, i = true, j
		case '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if strings.ContainsRune("$`\\", rs[j]) {
					return nil, false
				}
				j++
			}
			if j >= len(rs) {
				return nil, false
			}
			cur.WriteString(string(rs[i+1 : j]))
			inWord, i = true, j
		case '$', '`', '\\', '(', ')', '{', '}', '#', '\n', '\r':
			return nil, false
		case '*', '?', '[':
			cur.WriteRune(c)
			inWord, glob = true, true
		case '|':
			flush()
			if next == '|' {
				words, i = append(words, shWord{s: "||", op: true}), i+1
			} else {
				words = append(words, shWord{s: "|", op: true})
			}
		case ';':
			flush()
			if next == ';' {
				return nil, false
			}
			words = append(words, shWord{s: ";", op: true})
		case '&':
			flush()
			switch next {
			case '&':
				words, i = append(words, shWord{s: "&&", op: true}), i+1
			case '>':
				words, i = append(words, shWord{s: "&>", op: true}), i+1
			default:
				return nil, false // background job
			}
		case '>', '<':
			fd := ""
			if inWord && !glob && isDigits(cur.String()) {
				fd = cur.String()
				cur.Reset()
				inWord = false
			}
			flush()
			op := fd + string(c)
			if next == c || next == '&' || (c == '<' && next == '>') || (c == '>' && next == '|') {
				op += string(next)
				i++
			}
			words = append(words, shWord{s: op, op: true})
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	flush()
	return words, true
}

// dropNullRedirects removes the redirections that cannot write or read a
// real file (>/dev/null, 2>/dev/null, &>/dev/null, 2>&1, >&2) and refuses any other.
func dropNullRedirects(in []shWord) ([]shWord, bool) {
	var out []shWord
	for i := 0; i < len(in); i++ {
		w := in[i]
		if !w.op || oneOf(w.s, "|", "||", "&&", ";") {
			out = append(out, w)
			continue
		}
		if i+1 >= len(in) || in[i+1].op || in[i+1].glob {
			return nil, false
		}
		target := in[i+1].s
		switch {
		case oneOf(w.s, ">", "1>", "2>", "&>") && target == "/dev/null":
		case oneOf(w.s, ">&", "1>&", "2>&") && oneOf(target, "1", "2"):
		default:
			return nil, false
		}
		i++
	}
	return out, true
}

// ConfigSensitivePath reports files that change how the "safe" read-only
// commands behave (git and go config, hooks), so writing them is asked even
// in the "safe" approval mode: shell commands run with HOME set to their
// working directory, so a written .gitconfig or .config/go/env would apply.
func ConfigSensitivePath(p string) bool {
	p = filepath.ToSlash(filepath.Clean(p))
	for _, part := range strings.Split(p, "/") {
		switch part {
		case ".git", ".config", ".gitconfig", ".gitmodules", ".npmrc":
			return true
		}
	}
	return false
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
