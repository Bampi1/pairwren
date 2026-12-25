package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

var bg = context.Background()

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, text := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// read returns every file, and every folder with "/" at the end.
func read(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if err != nil {
			t.Fatal(err)
		}
		if d.IsDir() {
			if rel != "." {
				out[rel+"/"] = ""
			}
		} else if d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			out[rel] = string(b)
		} else {
			out[rel] = "link"
		}
		return nil
	})
	return out
}

func same(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func remove(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(n))); err != nil {
			t.Fatal(err)
		}
	}
}

// build runs f as if it were one build with one step.
func build(t *testing.T, u *undoStore, dir string, steps ...func()) *recorder {
	t.Helper()
	r := &recorder{store: u, c: Checkpoint{Dir: dir}}
	for _, f := range steps {
		if err := r.before(bg); err != nil {
			t.Fatal(err)
		}
		f()
		if err := r.after(bg); err != nil {
			t.Fatal(err)
		}
	}
	r.end()
	return r
}

func undoNow(t *testing.T, u *undoStore, dir string) Plan {
	t.Helper()
	pl, err := u.plan(bg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.undo(bg, dir, pl.ID); err != nil {
		t.Fatal(err)
	}
	return pl
}

func setup2(t *testing.T) (*undoStore, string) {
	return &undoStore{filepath.Join(t.TempDir(), "store")}, t.TempDir()
}

func TestUndoAndRedo(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a.txt": "one", "keep.txt": "keep", "old/gone.txt": "bye", ".git/HEAD": "ref", "node_modules/x/i.js": "x"})
	os.Mkdir(filepath.Join(dir, "empty"), 0o755)
	before := read(t, dir)
	build(t, u, dir, func() {
		write(t, dir, map[string]string{"a.txt": "two", "new/deep/b.txt": "b"})
		remove(t, dir, "old", "empty")
	})
	after := read(t, dir)
	pl := undoNow(t, u, dir)
	if pl.Redo || len(pl.Changes) != 3 || len(pl.Skipped) != 0 {
		t.Errorf("%+v", pl)
	}
	same(t, "undo", read(t, dir), before)
	if pl := undoNow(t, u, dir); !pl.Redo {
		t.Error("the second one should be a redo")
	}
	same(t, "redo", read(t, dir), after)
	undoNow(t, u, dir)
	same(t, "undo again", read(t, dir), before)
}

func TestUndoLeavesUserChangesAlone(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"edited.txt": "1", "deleted.txt": "1", "mine.txt": "mine", "a.txt": "1"})
	build(t, u, dir, func() {
		write(t, dir, map[string]string{"edited.txt": "2", "deleted.txt": "2", "a.txt": "2", "made/by-ai.txt": "2", "made/then-edited.txt": "2"})
	})
	write(t, dir, map[string]string{"edited.txt": "user", "made/then-edited.txt": "user", "made/user.txt": "user", "mine.txt": "user"})
	remove(t, dir, "deleted.txt")
	pl := undoNow(t, u, dir)
	if !slices.Equal(pl.Skipped, []string{"deleted.txt", "edited.txt", "made/then-edited.txt"}) {
		t.Errorf("skipped %v", pl.Skipped)
	}
	same(t, "undo", read(t, dir), map[string]string{"edited.txt": "user", "a.txt": "1", "mine.txt": "user",
		"made/": "", "made/then-edited.txt": "user", "made/user.txt": "user"})
}

func TestUndoLeavesEditsBetweenStepsAlone(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a.txt": "1", "b.txt": "1"})
	r := &recorder{store: u, c: Checkpoint{Dir: dir}}
	r.before(bg)
	write(t, dir, map[string]string{"a.txt": "2"})
	r.after(bg)
	write(t, dir, map[string]string{"b.txt": "user"}) // while the reviewer reads
	r.before(bg)
	write(t, dir, map[string]string{"a.txt": "3"})
	r.after(bg)
	r.end()
	pl := undoNow(t, u, dir)
	same(t, "undo", read(t, dir), map[string]string{"a.txt": "1", "b.txt": "user"})
	if !slices.Equal(pl.Skipped, []string{"b.txt"}) {
		t.Errorf("skipped %v", pl.Skipped)
	}
}

func TestUndoRefusesAnOldList(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a.txt": "1", "b.txt": "1"})
	build(t, u, dir, func() { write(t, dir, map[string]string{"a.txt": "2", "b.txt": "2"}) })
	pl, _ := u.plan(bg, dir)
	write(t, dir, map[string]string{"a.txt": "user"})
	was := read(t, dir)
	if _, err := u.undo(bg, dir, pl.ID); err == nil {
		t.Fatal("it used a list that no longer fits")
	}
	same(t, "after refusing", read(t, dir), was)
}

func TestUndoReversesItselfOnFailure(t *testing.T) {
	defer func() { beforeChange = func(Change) error { return nil } }()
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a": "1", "b": "1", "c/d": "1", "e": "1"})
	build(t, u, dir, func() {
		write(t, dir, map[string]string{"a": "2", "b": "2", "n/m": "2", "z": "2"})
		remove(t, dir, "c", "e")
	})
	was := read(t, dir)
	pl, _ := u.plan(bg, dir)
	for i := range len(pl.Changes) {
		n := 0
		beforeChange = func(Change) error {
			if n++; n > i {
				return errors.New("in use")
			}
			return nil
		}
		_, err := u.undo(bg, dir, pl.ID)
		if err == nil || !strings.HasPrefix(err.Error(), "Nothing was changed") {
			t.Fatalf("step %d: %v", i, err)
		}
		got := read(t, dir)
		delete(got, "c/") // an empty folder may be left over
		same(t, fmt.Sprint("failed at step ", i), got, was)
	}
}

func TestUndoNeedsGoodCopies(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a": "1", "b": "1"})
	build(t, u, dir, func() { write(t, dir, map[string]string{"a": "2", "b": "3"}) })
	was := read(t, dir)
	files, _ := os.ReadDir(u.blobs(dir).dir)
	if len(files) != 3 { // "1", "2" and "3", and nothing else
		t.Errorf("%d copies kept", len(files))
	}
	for _, f := range files {
		p := filepath.Join(u.blobs(dir).dir, f.Name())
		good, _ := os.ReadFile(p)
		os.WriteFile(p, []byte("damaged"), 0o600)
		pl, _ := u.plan(bg, dir)
		if _, err := u.undo(bg, dir, pl.ID); err == nil {
			t.Fatal("used a damaged copy")
		}
		same(t, "damaged copy", read(t, dir), was)
		os.WriteFile(p, good, 0o600)
	}
}

func TestUndoNeverFollowsLinks(t *testing.T) {
	u, dir := setup2(t)
	outside := t.TempDir()
	write(t, outside, map[string]string{"f.txt": "2"})
	write(t, dir, map[string]string{"sub/f.txt": "1", "x.txt": "1"})
	build(t, u, dir, func() { write(t, dir, map[string]string{"sub/f.txt": "2", "x.txt": "2"}) })
	remove(t, dir, "sub", "x.txt")
	if os.Symlink(outside, filepath.Join(dir, "sub")) != nil || os.Symlink(filepath.Join(outside, "f.txt"), filepath.Join(dir, "x.txt")) != nil {
		t.Skip("links are not allowed here")
	}
	pl := undoNow(t, u, dir)
	if len(pl.Changes) != 0 || len(pl.Skipped) != 2 {
		t.Errorf("%+v", pl)
	}
	same(t, "outside", read(t, outside), map[string]string{"f.txt": "2"})
}

func TestUndoNeverRemovesWhatItCouldNotRead(t *testing.T) {
	c := &Checkpoint{Before: Tree{Unknown: map[string]bool{"locked.db": true, "secret": true}},
		After: Tree{Files: map[string]string{"Locked.db": "h", "secret/a": "h", "new": "h"}}}
	pl := makePlan(c, Tree{Files: map[string]string{"Locked.db": "h", "secret/a": "h", "new": "h"}})
	if len(pl.Changes) != 1 || pl.Changes[0].Path != "new" || len(pl.Skipped) != 2 {
		t.Errorf("%+v", pl)
	}
}

func TestUndoRenamedLetters(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"Readme.md": "text", "Src/a": "a"})
	before := read(t, dir)
	build(t, u, dir, func() {
		os.Rename(filepath.Join(dir, "Readme.md"), filepath.Join(dir, "README.md"))
		os.Rename(filepath.Join(dir, "Src"), filepath.Join(dir, "src"))
	})
	undoNow(t, u, dir)
	same(t, "undo", read(t, dir), before)
	undoNow(t, u, dir)
	write(t, dir, map[string]string{"README.md": "user"})
	undoNow(t, u, dir)
	if got := read(t, dir); got["README.md"] != "user" || got["Readme.md"] != "" {
		t.Errorf("%v", got)
	}
}

func TestUndoFileAndFolderSwap(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a": "file", "b/c": "in folder"})
	before := read(t, dir)
	build(t, u, dir, func() {
		remove(t, dir, "a", "b")
		write(t, dir, map[string]string{"a/x": "now a folder", "b": "now a file"})
	})
	after := read(t, dir)
	undoNow(t, u, dir)
	same(t, "undo", read(t, dir), before)
	undoNow(t, u, dir)
	same(t, "redo", read(t, dir), after)
}

func TestUndoLimitsAndLastBuild(t *testing.T) {
	u, dir := setup2(t)
	write(t, dir, map[string]string{"a": "1"})
	build(t, u, dir, func() { write(t, dir, map[string]string{"a": "2"}) })
	if r := build(t, u, dir, func() {}); r.saved || u.load(dir) == nil {
		t.Error("a build that changed nothing should not replace the last one")
	}
	defer func(n int) { undoMaxFiles = n }(undoMaxFiles)
	undoMaxFiles = 1
	write(t, dir, map[string]string{"b": "1"})
	r := &recorder{store: u, c: Checkpoint{Dir: dir}}
	if err := r.before(bg); !errors.Is(err, errTooBig) {
		t.Error(err)
	}
	if r.after(bg) != nil || u.load(dir) != nil {
		t.Error("a build that is not covered left an older one to undo")
	}
	r.end()
	if files, _ := os.ReadDir(u.blobs(dir).dir); len(files) != 0 {
		t.Error("copies were left behind")
	}
}

func TestUndoStoreInsideProject(t *testing.T) {
	dir := t.TempDir()
	u := &undoStore{filepath.Join(dir, "AppData", "undo")}
	write(t, dir, map[string]string{"a": "1"})
	build(t, u, dir, func() { write(t, dir, map[string]string{"a": "2"}) })
	if pl := undoNow(t, u, dir); len(pl.Changes) != 1 {
		t.Errorf("%+v", pl)
	}
}

// Both agents in a race can save the same contents at the same moment.
func TestUndoSameContentsAtOnce(t *testing.T) {
	dir, store := t.TempDir(), &blobs{filepath.Join(t.TempDir(), "files")}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for i := range 100 {
		write(t, dir, map[string]string{"a": fmt.Sprint(i)})
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if _, err := scan(bg, root, "", store); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
}

// Random builds and random edits after them. Whatever happens, a file the user
// touched keeps its content, and every other file goes back.
func TestUndoRandom(t *testing.T) {
	rounds := 150
	if runtime.GOOS == "windows" {
		rounds = 40
	}
	for seed := range rounds {
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		u, dir := setup2(t)
		names := []string{"a", "b", "c/d", "c/e", "c/f/g", "h/i", "h/j", "k"}
		mess := func(who string) map[string]bool {
			touched := map[string]bool{}
			for _, n := range names {
				switch r.IntN(4) {
				case 0:
					write(t, dir, map[string]string{n: fmt.Sprint(who, r.IntN(1000))})
					touched[n] = true
				case 1:
					if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
						remove(t, dir, n)
						touched[n] = true
					}
				}
			}
			return touched
		}
		files := func() map[string]string {
			m := read(t, dir)
			maps.DeleteFunc(m, func(k, _ string) bool { return strings.HasSuffix(k, "/") })
			return m
		}
		mess("start")
		before := files()
		rec := build(t, u, dir, func() { mess("ai") }, func() { mess("ai again") })
		if !rec.saved {
			continue
		}
		touched := mess("user")
		mine := files()
		undoNow(t, u, dir)
		got := files()
		for _, n := range names {
			want, ok := before[n]
			if touched[n] {
				want, ok = mine[n]
			}
			if have, there := got[n]; there != ok || have != want {
				t.Fatalf("seed %d, %s: got %q (%v), want %q (%v), touched %v", seed, n, have, there, want, ok, touched[n])
			}
		}
		undoNow(t, u, dir)
		same(t, fmt.Sprint("redo, seed ", seed), files(), mine)
	}
}
