package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits for folder methods (enforced on the PC).
const (
	MaxReadBytes    = 2 << 20 // one files.read answer
	MaxWriteBytes   = 8 << 20 // one files.write
	MaxListEntries  = 2000
	MaxSearchFiles  = 20000
	MaxSearchHits   = 200
	maxSearchFileSz = 2 << 20
	MaxRunOutput    = 256 << 10
	DefaultRunSec   = 60
	MaxRunSec       = 600
)

// Wire types for the folder methods (shared with the server side).
type (
	ListParams struct {
		Path string `json:"path"`
	}
	Entry struct {
		Name  string `json:"name"`
		Dir   bool   `json:"dir"`
		Size  int64  `json:"size"`
		MTime int64  `json:"mtime"`
	}
	ListResult struct {
		Path      string  `json:"path"`
		Entries   []Entry `json:"entries"`
		Truncated bool    `json:"truncated,omitempty"`
	}
	ReadParams struct {
		Path   string `json:"path"`
		Offset int64  `json:"offset,omitempty"`
		Limit  int64  `json:"limit,omitempty"`
	}
	ReadResult struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		Size      int64  `json:"size"`
		Truncated bool   `json:"truncated,omitempty"`
		Binary    bool   `json:"binary,omitempty"`
	}
	WriteParams struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Append  bool   `json:"append,omitempty"`
	}
	WriteResult struct {
		Path  string `json:"path"`
		Bytes int    `json:"bytes"`
	}
	SearchParams struct {
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
		Regex   bool   `json:"regex,omitempty"`
		Glob    string `json:"glob,omitempty"` // file name filter, e.g. *.go
	}
	Hit struct {
		Path string `json:"path"`
		Line int    `json:"line,omitempty"` // 0 = the file name matched
		Text string `json:"text,omitempty"`
	}
	SearchResult struct {
		Hits      []Hit `json:"hits"`
		Truncated bool  `json:"truncated,omitempty"`
	}
	RunParams struct {
		Path       string `json:"path"` // working folder
		Command    string `json:"command"`
		Shell      string `json:"shell,omitempty"` // "cmd" (default on Windows) | "powershell"; /bin/sh elsewhere
		TimeoutSec int    `json:"timeout_sec,omitempty"`
		Approved   bool   `json:"approved,omitempty"` // the server asked the user (run mode "ask")
	}
	RunResult struct {
		Output   string `json:"output"`
		ExitCode int    `json:"exit_code"`
		TimedOut bool   `json:"timed_out,omitempty"`
	}
)

func listDir(g *Guard, p ListParams) (ListResult, error) {
	dir, err := g.Resolve(p.Path, false)
	if err != nil {
		return ListResult{}, err
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return ListResult{}, err
	}
	res := ListResult{Path: dir, Entries: []Entry{}}
	for _, d := range des {
		if len(res.Entries) >= MaxListEntries {
			res.Truncated = true
			break
		}
		e := Entry{Name: d.Name(), Dir: d.IsDir()}
		if fi, err := d.Info(); err == nil {
			e.MTime = fi.ModTime().Unix()
			if !e.Dir {
				e.Size = fi.Size()
			}
		}
		res.Entries = append(res.Entries, e)
	}
	sort.Slice(res.Entries, func(i, j int) bool {
		if res.Entries[i].Dir != res.Entries[j].Dir {
			return res.Entries[i].Dir
		}
		return strings.ToLower(res.Entries[i].Name) < strings.ToLower(res.Entries[j].Name)
	})
	return res, nil
}

func readFile(g *Guard, p ReadParams) (ReadResult, error) {
	path, err := g.Resolve(p.Path, false)
	if err != nil {
		return ReadResult{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return ReadResult{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ReadResult{}, err
	}
	if fi.IsDir() {
		return ReadResult{}, errors.New("that is a folder; use pc_list")
	}
	lim := p.Limit
	if lim <= 0 || lim > MaxReadBytes {
		lim = MaxReadBytes
	}
	if p.Offset > 0 {
		if _, err := f.Seek(p.Offset, io.SeekStart); err != nil {
			return ReadResult{}, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, lim+1))
	if err != nil {
		return ReadResult{}, err
	}
	res := ReadResult{Path: path, Size: fi.Size()}
	if int64(len(b)) > lim {
		b, res.Truncated = b[:lim], true
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(trimPartialRune(b)) {
		res.Binary = true
		return res, nil
	}
	res.Content = string(b)
	return res, nil
}

// trimPartialRune drops a UTF-8 sequence cut by the read limit.
func trimPartialRune(b []byte) []byte {
	for i := 0; i < 3 && len(b) > 0; i++ {
		if r, _ := utf8.DecodeLastRune(b); r != utf8.RuneError {
			break
		}
		b = b[:len(b)-1]
	}
	return b
}

func writeFile(g *Guard, p WriteParams) (WriteResult, error) {
	if len(p.Content) > MaxWriteBytes {
		return WriteResult{}, fmt.Errorf("content over %d MB", MaxWriteBytes>>20)
	}
	path, err := g.Resolve(p.Path, true)
	if err != nil {
		return WriteResult{}, err
	}
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return WriteResult{}, errors.New("that is a folder")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return WriteResult{}, err
	}
	// The parent now exists: check again with symlinks resolved.
	if again, err := g.Resolve(path, true); err != nil || !samePath(again, path) {
		return WriteResult{}, ErrDenied
	}
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if p.Append {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(path, flag, 0o644)
	if err != nil {
		return WriteResult{}, err
	}
	n, err := f.WriteString(p.Content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return WriteResult{Path: path, Bytes: n}, err
}

func searchFiles(ctx context.Context, g *Guard, p SearchParams) (SearchResult, error) {
	dir, err := g.Resolve(p.Path, false)
	if err != nil {
		return SearchResult{}, err
	}
	if p.Pattern == "" && p.Glob == "" {
		return SearchResult{}, errors.New("give a pattern or a glob")
	}
	var match func(string) bool
	if p.Regex {
		re, err := regexp.Compile(p.Pattern)
		if err != nil {
			return SearchResult{}, err
		}
		match = re.MatchString
	} else {
		low := strings.ToLower(p.Pattern)
		match = func(s string) bool { return strings.Contains(strings.ToLower(s), low) }
	}
	res := SearchResult{Hits: []Hit{}}
	files := 0
	stop := errors.New("stop")
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			if path != dir && (d.Name() == ".git" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 { // never follow links out of the folder
			return nil
		}
		if files++; files > MaxSearchFiles {
			res.Truncated = true
			return stop
		}
		if p.Glob != "" {
			if ok, _ := filepath.Match(strings.ToLower(p.Glob), strings.ToLower(d.Name())); !ok {
				return nil
			}
		}
		if p.Pattern == "" || match(d.Name()) {
			res.Hits = append(res.Hits, Hit{Path: path})
		}
		if p.Pattern != "" {
			grepFile(path, match, &res)
		}
		if len(res.Hits) >= MaxSearchHits {
			res.Truncated = true
			return stop
		}
		return nil
	})
	if err != nil && !errors.Is(err, stop) {
		return res, err
	}
	return res, nil
}

func grepFile(path string, match func(string) bool, res *SearchResult) {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() > maxSearchFileSz {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Bytes()
		if n == 1 && bytes.IndexByte(line, 0) >= 0 {
			return // binary
		}
		if match(string(line)) {
			t := string(line)
			if len(t) > 300 {
				t = string(trimPartialRune([]byte(t[:300]))) + "…"
			}
			res.Hits = append(res.Hits, Hit{Path: path, Line: n, Text: t})
			if len(res.Hits) >= MaxSearchHits {
				return
			}
		}
	}
}

func clampTimeout(sec int) time.Duration {
	if sec <= 0 {
		sec = DefaultRunSec
	}
	if sec > MaxRunSec {
		sec = MaxRunSec
	}
	return time.Duration(sec) * time.Second
}
