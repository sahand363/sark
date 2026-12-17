// Package node is sark's PC side of the device relay ("kind": "node"): the
// desktop app connects out to an online sark panel and offers it the PC's
// local model server (LM Studio) and folders the user picked. Everything a
// request may touch is checked here, on the PC, whatever the server asks.
// The server side (an http.RoundTripper over the relay and the pc_* tool
// calls) is in server.go.
package node

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Folder is one folder the user allowed on this PC.
type Folder struct {
	Path  string `json:"path"`
	Write bool   `json:"write"` // false = read-only
}

// Guard decides which paths a request may touch.
type Guard struct {
	roots []root
}

type root struct {
	label string // last path element, used for "label/rel" paths
	real  string // cleaned, symlink-resolved absolute path
	write bool
}

// ErrDenied is wrapped by every refusal.
var ErrDenied = errors.New("outside the allowed folders")

// NewGuard resolves the folders. Folders that do not exist or are not
// absolute are skipped (and reported by Problems).
func NewGuard(fs []Folder) *Guard {
	g := &Guard{}
	for _, f := range fs {
		p := strings.TrimSpace(f.Path)
		if p == "" || !filepath.IsAbs(p) || badPath(p) {
			continue
		}
		r, err := filepath.EvalSymlinks(filepath.Clean(p))
		if err != nil {
			continue
		}
		if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			continue
		}
		r = filepath.Clean(r)
		g.roots = append(g.roots, root{label: filepath.Base(r), real: r, write: f.Write})
	}
	return g
}

// Roots returns the usable folders.
func (g *Guard) Roots() []Folder {
	out := make([]Folder, 0, len(g.roots))
	for _, r := range g.roots {
		out = append(out, Folder{Path: r.real, Write: r.write})
	}
	return out
}

// badPath rejects forms that skip normal path rules: NUL bytes, Windows
// device and \\?\ namespaces, and NTFS alternate data streams ("a.txt:s").
func badPath(p string) bool {
	if strings.ContainsRune(p, 0) {
		return true
	}
	if runtime.GOOS == "windows" || strings.Contains(p, `\`) {
		if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `//?/`) || strings.HasPrefix(p, `//./`) {
			return true
		}
		rest := p
		if len(rest) >= 2 && rest[1] == ':' { // drive letter
			rest = rest[2:]
		}
		if strings.Contains(rest, ":") {
			return true
		}
	}
	return false
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// within reports whether p is dir or inside it (both cleaned).
func within(p, dir string) bool {
	if samePath(p, dir) {
		return true
	}
	pre := dir
	if !strings.HasSuffix(pre, string(filepath.Separator)) {
		pre += string(filepath.Separator)
	}
	return len(p) > len(pre) && samePath(p[:len(pre)], pre)
}

// Resolve turns a request path into a real absolute path inside an allowed
// folder. Relative paths start at the folder whose name is their first
// element ("Docs/a.txt"), else at the first folder. Symlinks on the existing
// part of the path are resolved before the check, so a link cannot lead
// out. write asks for a read-write folder.
func (g *Guard) Resolve(p string, write bool) (string, error) {
	if len(g.roots) == 0 {
		return "", errors.New("no folders are shared on this PC; add one in the sark desktop app (Settings > Online server)")
	}
	p = strings.TrimSpace(p)
	if badPath(p) {
		return "", ErrDenied
	}
	if p == "" || p == "." {
		p = g.roots[0].real
	} else if !filepath.IsAbs(p) {
		p = filepath.FromSlash(p)
		base := g.roots[0].real
		first, rest, _ := strings.Cut(p, string(filepath.Separator))
		for _, r := range g.roots {
			if samePath(first, r.label) {
				base, p = r.real, rest
				break
			}
		}
		p = filepath.Join(base, p)
	}
	p = filepath.Clean(p)
	// Resolve symlinks on the longest existing prefix.
	existing, rest := p, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	if rest != "" {
		real = filepath.Join(real, rest)
	}
	real = filepath.Clean(real)
	for _, r := range g.roots {
		if within(real, r.real) {
			if write && !r.write {
				return "", errors.New("this folder is shared read-only")
			}
			return real, nil
		}
	}
	return "", ErrDenied
}
