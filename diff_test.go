package main

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// shortest counts the edits that a and b need at least.
func shortest(a, b []string) int {
	row := make([]int, len(b)+1)
	for _, x := range a {
		left := 0
		for j, y := range b {
			was := row[j+1]
			switch {
			case x == y:
				row[j+1] = left + 1
			case row[j] > was:
				row[j+1] = row[j]
			}
			left = was
		}
	}
	return len(a) + len(b) - 2*row[len(b)]
}

func TestEditsRandom(t *testing.T) {
	text := func(kinds int) []string {
		out := make([]string, rand.IntN(30))
		for i := range out {
			out[i] = string(rune('a' + rand.IntN(kinds)))
		}
		return out
	}
	for range 20000 {
		kinds := 1 + rand.IntN(8)
		a, b := text(kinds), text(kinds)
		var old, now []string
		n := 0
		for _, l := range edits(a, b) {
			if l[0] != '+' {
				old = append(old, l[1:])
			}
			if l[0] != '-' {
				now = append(now, l[1:])
			}
			if l[0] != ' ' {
				n++
			}
		}
		if !slices.Equal(old, a) || !slices.Equal(now, b) || n != shortest(a, b) {
			t.Fatalf("%v to %v: %v, %d edits instead of %d", a, b, edits(a, b), n, shortest(a, b))
		}
		hunks, added, removed := compare(a, b)
		if added-removed != len(b)-len(a) || added+removed != n {
			t.Fatal(a, b, added, removed)
		}
		end := 0
		for _, h := range hunks {
			at, was := h.New-1, h.Old-1
			if at < end || h.Lines[0][0] != ' ' && at > 0 && was > 0 {
				t.Fatalf("%v to %v: %+v", a, b, hunks)
			}
			for _, l := range h.Lines {
				if l[0] != '-' {
					if b[at] != l[1:] {
						t.Fatalf("%v to %v: wrong line number in %+v", a, b, hunks)
					}
					at++
				}
				if l[0] != '+' {
					if a[was] != l[1:] {
						t.Fatalf("%v to %v: wrong old line number in %+v", a, b, hunks)
					}
					was++
				}
			}
			end = at
		}
	}
}

func TestChanges(t *testing.T) {
	e := withStores(t, nil)
	dir := t.TempDir()
	lines := func(n int, with string) string {
		var out strings.Builder
		for i := range n {
			out.WriteString(strings.Repeat("x", i%7) + with + "\n")
		}
		return out.String()
	}
	write(t, dir, map[string]string{"a.txt": "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n", "gone.txt": "bye\n", "same.txt": "s", "ends.txt": "a\r\nb\r\n", "pic.png": "\x89PNG\x00", "mine.txt": "x", "long.txt": lines(9000, "")})
	r := build(t, e.undo, dir, func() {
		write(t, dir, map[string]string{"a.txt": "1\ntwo\n3\n4\n5\n6\n7\n8\n9\n10\n11\n", "new.txt": "n1\nn2", "ends.txt": "a\nb\n", "pic.png": "\x89PNG\x00\x01", "big.txt": strings.Repeat("b", maxDiffBytes+1), "long.txt": lines(9000, "y")})
		remove(t, dir, "gone.txt")
	})
	got, err := e.Changes(bg, dir+string(filepath.Separator), r.c.ID)
	if err != nil {
		t.Fatal(err)
	}
	words := map[string]string{}
	for _, c := range got {
		words[c.Path] = c.words()
	}
	want := map[string]string{"a.txt": "2 lines added, 1 removed", "gone.txt": "removed", "new.txt": "new, 2 lines", "ends.txt": "0 lines added, 0 removed", "pic.png": "changed, not a text file", "big.txt": "added, too large to show", "long.txt": "9000 lines added, 9000 removed"}
	same(t, "words", words, want)
	if h := got[0].Hunks; got[0].Path != "a.txt" || len(h) != 2 || h[0].New != 1 || !slices.Equal(h[0].Lines, []string{" 1", "-2", "+two", " 3", " 4", " 5"}) || h[1].New != 8 {
		t.Errorf("%+v", h)
	}
	small := slices.DeleteFunc(slices.Clone(got), func(c FileChange) bool { return c.Path == "long.txt" })
	if u := unified(small, 4000); !strings.Contains(u, "a.txt (2 lines added, 1 removed)\n@@ line 1 @@\n 1\n-2\n+two\n") || !strings.Contains(u, "gone.txt (removed)\n") || strings.Contains(u, "bye") {
		t.Error(u)
	}
	if u := unified(got, 4000); u != "" {
		t.Errorf("%d bytes", len(u))
	}
	if _, err := e.Changes(bg, dir, "older"); err == nil {
		t.Error("showed another build")
	}
	os.RemoveAll(e.undo.dir)
	if _, err := e.Changes(bg, dir, r.c.ID); err == nil {
		t.Error("showed a build that is gone")
	}
}
