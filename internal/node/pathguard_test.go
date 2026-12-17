package node

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGuard(t *testing.T) {
	base := t.TempDir()
	ro := filepath.Join(base, "Docs")
	rw := filepath.Join(base, "Work")
	secret := filepath.Join(base, "Secret")
	for _, d := range []string{ro, rw, secret} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(secret, "key.txt"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(ro, "a.txt"), []byte("hello"), 0o644)
	g := NewGuard([]Folder{{Path: ro}, {Path: rw, Write: true}, {Path: "relative/dir"}, {Path: filepath.Join(base, "missing")}})
	if n := len(g.Roots()); n != 2 {
		t.Fatalf("roots %d, want 2 (relative and missing skipped)", n)
	}
	ok := func(p string, write bool) string {
		t.Helper()
		r, err := g.Resolve(p, write)
		if err != nil {
			t.Fatalf("Resolve(%q, %v): %v", p, write, err)
		}
		return r
	}
	deny := func(p string, write bool) {
		t.Helper()
		if r, err := g.Resolve(p, write); err == nil {
			t.Fatalf("Resolve(%q, %v) = %q, want refusal", p, write, r)
		}
	}
	realRO, _ := filepath.EvalSymlinks(ro)
	if r := ok(filepath.Join(ro, "a.txt"), false); r != filepath.Join(realRO, "a.txt") {
		t.Fatalf("got %q", r)
	}
	ok("", false)                               // first folder
	ok("Docs/a.txt", false)                     // by folder name
	ok("Work/new/file.txt", true)               // not yet existing, read-write
	ok(filepath.Join(rw, "x", "..", "y"), true) // .. inside the folder is fine
	deny(filepath.Join(ro, "a.txt"), true)      // read-only folder
	deny(filepath.Join(ro, "..", "Secret", "key.txt"), false)
	deny("Docs/../Secret/key.txt", false)
	deny("../Secret/key.txt", false)
	deny(secret, false)
	deny(base, false)
	deny(filepath.Join(base, "DocsX", "a.txt"), false) // prefix trick
	deny("Docs/a.txt\x00", false)

	// A symlink inside a shared folder must not lead out of it.
	if runtime.GOOS != "windows" {
		if err := os.Symlink(secret, filepath.Join(rw, "link")); err != nil {
			t.Fatal(err)
		}
		deny(filepath.Join(rw, "link", "key.txt"), false)
		deny(filepath.Join(rw, "link", "new.txt"), true)
		if err := os.Symlink(filepath.Join(secret, "key.txt"), filepath.Join(rw, "file-link")); err != nil {
			t.Fatal(err)
		}
		deny(filepath.Join(rw, "file-link"), false)
		_, err := writeFile(g, WriteParams{Path: filepath.Join(rw, "file-link"), Content: "pwned"})
		if err == nil {
			t.Fatal("write through a symlink to outside worked")
		}
		if b, _ := os.ReadFile(filepath.Join(secret, "key.txt")); string(b) != "x" {
			t.Fatal("secret file changed")
		}
	}
	if !errors.Is(func() error { _, err := g.Resolve("../x", false); return err }(), ErrDenied) {
		t.Fatal("want ErrDenied")
	}
	if _, err := NewGuard(nil).Resolve("x", false); err == nil || !strings.Contains(err.Error(), "no folders") {
		t.Fatalf("empty guard: %v", err)
	}
}

func TestBadPath(t *testing.T) {
	for _, p := range []string{`\\?\C:\x`, `\\.\PhysicalDrive0`, `C:\Docs\a.txt:secret`, "a\x00b"} {
		if !badPath(p) {
			t.Errorf("badPath(%q) = false", p)
		}
	}
	for _, p := range []string{`C:\Docs\a.txt`, "/home/u/a.txt", `D:\x y\z`} {
		if badPath(p) {
			t.Errorf("badPath(%q) = true", p)
		}
	}
}

func TestWithin(t *testing.T) {
	sep := string(filepath.Separator)
	d := sep + "a" + sep + "b"
	if !within(d, d) || !within(d+sep+"c", d) || within(sep+"a"+sep+"bc", d) || within(sep+"a", d) {
		t.Fatal("within")
	}
}

func TestFolderMethods(t *testing.T) {
	dir := t.TempDir()
	g := NewGuard([]Folder{{Path: dir, Write: true}})
	if _, err := writeFile(g, WriteParams{Path: filepath.Join(dir, "sub", "n.txt"), Content: "one\nneedle two\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := writeFile(g, WriteParams{Path: filepath.Join(dir, "sub", "n.txt"), Content: "three needle\n", Append: true}); err != nil {
		t.Fatal(err)
	}
	r, err := readFile(g, ReadParams{Path: filepath.Join(dir, "sub", "n.txt")})
	if err != nil || r.Content != "one\nneedle two\nthree needle\n" {
		t.Fatalf("read %q %v", r.Content, err)
	}
	r, _ = readFile(g, ReadParams{Path: filepath.Join(dir, "sub", "n.txt"), Offset: 4, Limit: 6})
	if r.Content != "needle" || !r.Truncated {
		t.Fatalf("partial read %+v", r)
	}
	_ = os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0, 1, 2}, 0o644)
	if r, _ := readFile(g, ReadParams{Path: filepath.Join(dir, "bin.dat")}); !r.Binary || r.Content != "" {
		t.Fatalf("binary %+v", r)
	}
	l, err := listDir(g, ListParams{Path: dir})
	if err != nil || len(l.Entries) != 2 || !l.Entries[0].Dir || l.Entries[0].Name != "sub" {
		t.Fatalf("list %+v %v", l, err)
	}
	s, err := searchFiles(t.Context(), g, SearchParams{Path: dir, Pattern: "NEEDLE"})
	if err != nil || len(s.Hits) != 2 || s.Hits[0].Line != 2 {
		t.Fatalf("search %+v %v", s, err)
	}
	s, _ = searchFiles(t.Context(), g, SearchParams{Path: dir, Glob: "*.dat"})
	if len(s.Hits) != 1 || !strings.HasSuffix(s.Hits[0].Path, "bin.dat") {
		t.Fatalf("glob %+v", s)
	}
	big := strings.Repeat("x", MaxWriteBytes+1)
	if _, err := writeFile(g, WriteParams{Path: filepath.Join(dir, "big"), Content: big}); err == nil {
		t.Fatal("oversized write worked")
	}
}

func TestCheckModelURL(t *testing.T) {
	for _, u := range []string{"http://localhost:1234/v1", "http://127.0.0.1:11434/v1", "http://[::1]:1234/v1"} {
		if err := CheckModelURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"http://192.168.1.5:1234/v1", "http://example.com/v1", "file:///etc/passwd", "localhost:1234"} {
		if CheckModelURL(u) == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if !allowedModelCall("POST", "/chat/completions") || allowedModelCall("GET", "/chat/completions") || allowedModelCall("POST", "/models/../admin") || allowedModelCall("DELETE", "/models") {
		t.Fatal("allowedModelCall")
	}
}
