package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// FileChange is what happened to one file.
type FileChange struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // added, changed or removed
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Note    string `json:"note,omitempty"`  // why there are no lines to show
	Hunks   []Hunk `json:"hunks,omitempty"` // the changed lines, with a few around them
}

// Hunk is a run of lines. The first character of each is "+", "-" or a space.
type Hunk struct {
	Old   int      `json:"old"` // where it begins, counted from 1
	New   int      `json:"new"`
	Lines []string `json:"lines"`
}

func (c FileChange) words() string {
	switch {
	case c.Kind == "removed":
		return "removed"
	case c.Note != "":
		return c.Kind + ", " + c.Note
	case c.Kind == "added":
		return fmt.Sprintf("new, %s", count(c.Added, "line"))
	}
	return fmt.Sprintf("%d lines added, %d removed", c.Added, c.Removed)
}

const (
	maxDiffBytes = 1 << 20
	maxDiffEdits = 2000 // beyond this, a comparison takes long and helps nobody
	aroundChange = 3
)

// changes compares files between two saved states of a folder.
func (u *undoStore) changes(dir string, from, to Tree, paths []string) []FileChange {
	store := u.blobs(dir)
	read := func(hash string) ([]byte, bool) {
		if hash == "" {
			return nil, true
		}
		if info, err := os.Stat(store.path(hash)); err != nil || info.Size() > maxDiffBytes {
			return nil, false
		}
		b, err := os.ReadFile(store.path(hash))
		return b, err == nil
	}
	var out []FileChange
	for _, p := range paths {
		a, b := from.Files[p], to.Files[p]
		c := FileChange{Path: p, Kind: "changed"}
		if a == "" {
			c.Kind = "added"
		} else if b == "" {
			c.Kind = "removed"
		}
		old, ok1 := read(a)
		now, ok2 := read(b)
		switch {
		case !ok1 || !ok2:
			c.Note = "too large to show"
		case !isText(old) || !isText(now):
			c.Note = "not a text file"
		default:
			c.Hunks, c.Added, c.Removed = compare(splitLines(old), splitLines(now))
		}
		out = append(out, c)
	}
	return out
}

func isText(b []byte) bool { return utf8.Valid(b) && !bytes.ContainsRune(b, 0) }

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
}

// edits finds a shortest way from a to b (Myers' algorithm). Each line of the
// result has "+", "-" or a space in front.
func edits(a, b []string) []string {
	// What is equal at both ends needs no search.
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	end := 0
	for end < len(a)-start && end < len(b)-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	var out []string
	for _, l := range a[:start] {
		out = append(out, " "+l)
	}
	out = append(out, middle(a[start:len(a)-end], b[start:len(b)-end])...)
	for _, l := range a[len(a)-end:] {
		out = append(out, " "+l)
	}
	return out
}

func middle(a, b []string) []string {
	var out []string
	replaceAll := func() []string {
		for _, l := range a {
			out = append(out, "-"+l)
		}
		for _, l := range b {
			out = append(out, "+"+l)
		}
		return out
	}
	if len(a) == 0 || len(b) == 0 {
		return replaceAll()
	}
	most := min(len(a)+len(b), maxDiffEdits)
	far := make([]int, 2*most+3) // the furthest line of a on each diagonal
	mid := most + 1
	var trace [][]int
	found := false
search:
	for d := 0; d <= most; d++ {
		trace = append(trace, slices.Clone(far[mid-d-1:mid+d+2]))
		for k := -d; k <= d; k += 2 {
			x := 0
			if k == -d || k != d && far[mid+k-1] < far[mid+k+1] {
				x = far[mid+k+1]
			} else {
				x = far[mid+k-1] + 1
			}
			for x < len(a) && x-k < len(b) && a[x] == b[x-k] {
				x++
			}
			far[mid+k] = x
			if x >= len(a) && x-k >= len(b) {
				found = true
				break search
			}
		}
	}
	if !found {
		return replaceAll()
	}
	x, y := len(a), len(b)
	for d := len(trace) - 1; d >= 0; d-- {
		at := func(k int) int { return trace[d][k+d+1] }
		k := x - y
		from := k - 1
		if k == -d || k != d && at(k-1) < at(k+1) {
			from = k + 1
		}
		px := at(from)
		py := px - from
		if d == 0 {
			px, py = 0, 0
		}
		for x > px && y > py {
			x, y = x-1, y-1
			out = append(out, " "+a[x])
		}
		if d > 0 {
			if x == px {
				y--
				out = append(out, "+"+b[y])
			} else {
				x--
				out = append(out, "-"+a[x])
			}
		}
	}
	slices.Reverse(out)
	return out
}

// compare returns the changes between two files, in pieces.
func compare(a, b []string) (hunks []Hunk, added, removed int) {
	all := edits(a, b)
	old, now, last := 1, 1, -1 // last is where the latest hunk stops
	var oldAt, newAt []int
	for _, l := range all {
		oldAt, newAt = append(oldAt, old), append(newAt, now)
		switch l[0] {
		case '+':
			added++
			now++
		case '-':
			removed++
			old++
		default:
			old++
			now++
		}
	}
	for i, l := range all {
		if l[0] == ' ' {
			continue
		}
		from, to := max(i-aroundChange, 0), min(i+aroundChange+1, len(all))
		if from <= last {
			h := &hunks[len(hunks)-1]
			if to > last {
				h.Lines = append(h.Lines, all[last:to]...)
				last = to
			}
			continue
		}
		hunks = append(hunks, Hunk{Old: oldAt[from], New: newAt[from], Lines: slices.Clone(all[from:to])})
		last = to
	}
	return hunks, added, removed
}

// unified writes changes the way "git diff" does, or "" if that is longer than most.
func unified(changes []FileChange, most int) string {
	var out strings.Builder
	for _, c := range changes {
		fmt.Fprintf(&out, "%s (%s)\n", c.Path, c.words())
		if c.Kind == "removed" {
			continue
		}
		for _, h := range c.Hunks {
			fmt.Fprintf(&out, "@@ line %d @@\n", h.New)
			for _, l := range h.Lines {
				out.WriteString(l)
				out.WriteByte('\n')
			}
			if out.Len() > most {
				return ""
			}
		}
		out.WriteByte('\n')
	}
	if out.Len() > most {
		return ""
	}
	return out.String()
}

// Changes returns what a build did, as long as it is the latest in its folder.
func (e *Engine) Changes(ctx context.Context, dir, build string) ([]FileChange, error) {
	if e.undo == nil {
		return nil, errors.New("Pairwren has no folder to keep copies in.")
	}
	c := e.undo.load(filepath.Clean(dir))
	if c == nil || c.ID != build {
		return nil, errors.New("Pairwren only keeps the changes of the latest build in a folder.")
	}
	paths := slices.DeleteFunc(differing(c.Before, c.After), func(p string) bool { return c.User[fold(p)] })
	const most = 300
	if len(paths) > most {
		paths = paths[:most]
	}
	return e.undo.changes(dir, c.Before, c.After, paths), ctx.Err()
}
