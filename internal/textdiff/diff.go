// Package textdiff makes compact unified diffs of text files.
package textdiff

import (
	"fmt"
	"strings"
)

// Unified returns a unified diff (3 lines of context) from a to b, or "" when
// they are equal. Very large inputs fall back to a short note.
func Unified(path, a, b string) string {
	if a == b {
		return ""
	}
	ops, al, bl, ok := diffOps(a, b)
	if !ok {
		return fmt.Sprintf("--- a/%s\n+++ b/%s\n(file largely rewritten: %d lines -> %d lines)\n", path, path, len(al), len(bl))
	}
	// hunks
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	const ctx = 3
	for x := 0; x < len(ops); {
		if ops[x].k == ' ' {
			x++
			continue
		}
		start := max(0, x-ctx)
		end := x
		for y := x; y < len(ops); y++ {
			if ops[y].k != ' ' {
				end = y
			} else if y-end > 2*ctx {
				break
			}
		}
		end = min(len(ops)-1, end+ctx)
		as, bs, ac, bc := 0, 0, 0, 0
		for y := start; y <= end; y++ {
			o := ops[y]
			if o.k != '+' {
				if as == 0 {
					as = o.ai
				}
				ac++
			}
			if o.k != '-' {
				if bs == 0 {
					bs = o.bi
				}
				bc++
			}
		}
		if as == 0 {
			as = ops[start].ai
		}
		if bs == 0 {
			bs = ops[start].bi
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", as, ac, bs, bc)
		for y := start; y <= end; y++ {
			out.WriteByte(ops[y].k)
			out.WriteString(ops[y].s)
			out.WriteByte('\n')
		}
		x = end + 1
	}
	return out.String()
}

type op struct {
	k      byte // ' ', '-', '+'
	s      string
	ai, bi int // 1-based line numbers in a / b
}

// diffOps lines up a and b; ok is false when they are too large to compare.
func diffOps(a, b string) (ops []op, al, bl []string, ok bool) {
	al, bl = lines(a), lines(b)
	// trim common prefix/suffix so the LCS table stays small
	pre := 0
	for pre < len(al) && pre < len(bl) && al[pre] == bl[pre] {
		pre++
	}
	suf := 0
	for suf < len(al)-pre && suf < len(bl)-pre && al[len(al)-1-suf] == bl[len(bl)-1-suf] {
		suf++
	}
	am, bm := al[pre:len(al)-suf], bl[pre:len(bl)-suf]
	if len(am)*len(bm) > 4_000_000 {
		return nil, al, bl, false
	}
	// LCS
	n, m := len(am), len(bm)
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if am[i] == bm[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	for i := 0; i < pre; i++ {
		ops = append(ops, op{' ', al[i], i + 1, i + 1})
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && am[i] == bm[j]:
			ops = append(ops, op{' ', am[i], pre + i + 1, pre + j + 1})
			i++
			j++
		case i < n && (j == m || dp[i+1][j] >= dp[i][j+1]):
			ops = append(ops, op{'-', am[i], pre + i + 1, pre + j})
			i++
		default:
			ops = append(ops, op{'+', bm[j], pre + i, pre + j + 1})
			j++
		}
	}
	for k := 0; k < suf; k++ {
		ops = append(ops, op{' ', al[len(al)-suf+k], len(al) - suf + k + 1, len(bl) - suf + k + 1})
	}
	return ops, al, bl, true
}

// Lines lists only the changed lines from a to b ("+ " added, "- " removed)
// with ctx unchanged lines around each change and "…" between groups. It
// returns the list, the number of changed lines, and false when the texts
// are too large to compare.
func Lines(a, b string, ctx int) (string, int, bool) {
	if a == b {
		return "", 0, true
	}
	ops, _, _, ok := diffOps(a, b)
	if !ok {
		return "", 0, false
	}
	show := make([]bool, len(ops))
	changed := 0
	for x, o := range ops {
		if o.k != ' ' {
			changed++
			for y := max(0, x-ctx); y <= min(len(ops)-1, x+ctx); y++ {
				show[y] = true
			}
		}
	}
	var out strings.Builder
	gap := false
	for x, o := range ops {
		if !show[x] {
			gap = true
			continue
		}
		if gap && out.Len() > 0 {
			out.WriteString("…\n")
		}
		gap = false
		switch o.k {
		case '+':
			out.WriteString("+ ")
		case '-':
			out.WriteString("- ")
		default:
			out.WriteString("  ")
		}
		out.WriteString(o.s)
		out.WriteByte('\n')
	}
	return out.String(), changed, true
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
