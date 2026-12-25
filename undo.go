package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Undo puts back the files that the last build changed. These rules keep it
// from damaging a project:
//
//   - It touches a file only if the build changed it and its content is still
//     exactly what the build left. Anything the user changed since is skipped.
//   - Every version it replaces or removes is in the store first, and is checked
//     before the first change, so an undo can itself be reversed.
//   - If any step fails, the steps already taken are reversed.
//   - It works through os.Root, so a link cannot lead it out of the project.
//   - What it cannot read, and links, it never touches.

// Variables so that tests can lower them.
var (
	undoMaxFiles = 20000
	undoMaxBytes = int64(1 << 30)
)

const undoKeepFolders = 5

var errTooBig = errors.New("the folder is too big to copy")

// Version control and installed packages are never copied or undone.
var undoIgnored = []string{".git", ".hg", ".svn", "node_modules", ".venv", "venv", "__pycache__"}

func ignoredName(name string) bool {
	return slices.ContainsFunc(undoIgnored, func(s string) bool { return strings.EqualFold(s, name) })
}

// Tree is what a folder held at one moment. Paths are relative and use "/".
type Tree struct {
	Files map[string]string `json:"files"` // path to SHA-256
	Dirs  map[string]bool   `json:"dirs"`
	// Paths that could not be read, or that are links. For a folder this covers
	// everything in it.
	Unknown map[string]bool `json:"unknown"`
}

// fold makes paths comparable where file names ignore case, as on Windows.
// It is used everywhere, because a false match only means a file is skipped.
func fold(p string) string { return strings.ToLower(p) }

// blocked reports whether p or a folder above it is in set, whose keys are folded.
func blocked(set map[string]bool, p string) bool {
	for p = fold(p); p != "." && p != "/"; p = path.Dir(p) {
		if set[p] {
			return true
		}
	}
	return false
}

func hashOf(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func hashFile(root *os.Root, p string) (string, error) {
	f, err := root.Open(filepath.FromSlash(p))
	if err != nil {
		return "", err
	}
	defer f.Close()
	return hashOf(f)
}

// scan reads the folder. With a store, it also saves every file's content.
func scan(ctx context.Context, root *os.Root, skip string, store *blobs) (Tree, error) {
	t := Tree{Files: map[string]string{}, Dirs: map[string]bool{}, Unknown: map[string]bool{}}
	var total int64
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == "." {
			return err
		}
		if d != nil && ignoredName(d.Name()) || skip != "" && strings.EqualFold(p, skip) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil { // a folder that cannot be listed
			t.Unknown[fold(p)] = true
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			t.Dirs[p] = true
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			t.Unknown[fold(p)] = true
			return nil
		}
		total += info.Size()
		if len(t.Files) >= undoMaxFiles || total > undoMaxBytes {
			return errTooBig
		}
		h, err := hashFile(root, p)
		if err == nil && store != nil {
			if err = store.add(root, p, h); err != nil && errors.Is(err, errStore) {
				return err
			}
		}
		if err != nil {
			t.Unknown[fold(p)] = true
			return nil
		}
		t.Files[p] = h
		return nil
	})
	return t, err
}

// blobs keeps file contents under their SHA-256.
type blobs struct{ dir string }

var errStore = errors.New("the copy could not be saved")

func (b *blobs) path(hash string) string { return filepath.Join(b.dir, hash) }

func (b *blobs) add(root *os.Root, p, hash string) error {
	if _, err := os.Stat(b.path(hash)); err == nil {
		return nil
	}
	in, err := root.Open(filepath.FromSlash(p))
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		return fmt.Errorf("%w: %w", errStore, err)
	}
	out, err := os.CreateTemp(b.dir, "new-")
	if err != nil {
		return fmt.Errorf("%w: %w", errStore, err)
	}
	defer os.Remove(out.Name())
	got, err := hashOf(io.TeeReader(in, out))
	if cerr := out.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errStore, err)
	}
	if got != hash {
		return errors.New("the file changed while it was read")
	}
	if err := os.Rename(out.Name(), b.path(hash)); err != nil {
		// In a race both agents can save the same contents at once. Windows then
		// refuses the second one, but the contents are there.
		if _, missing := os.Stat(b.path(hash)); missing != nil {
			return fmt.Errorf("%w: %w", errStore, err)
		}
	}
	return nil
}

// check reads a saved copy back and makes sure it is on the disk.
func (b *blobs) check(hash string) error {
	f, err := os.OpenFile(b.path(hash), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if got, err := hashOf(f); err != nil || got != hash {
		return errors.New("a saved copy is damaged")
	}
	return f.Sync()
}

// Checkpoint is one build that can be undone, or redone after an undo.
type Checkpoint struct {
	ID     string          `json:"id"`
	Dir    string          `json:"dir"`
	Before Tree            `json:"before"`
	After  Tree            `json:"after"`
	User   map[string]bool `json:"user"` // files to leave alone, because the user changed them
	Undone bool            `json:"undone"`
}

func (c *Checkpoint) direction() (from, to Tree) {
	if c.Undone {
		return c.Before, c.After
	}
	return c.After, c.Before
}

// trim keeps only what differs, which is all an undo needs.
func (c *Checkpoint) trim() Checkpoint {
	out := *c
	out.Before.Files, out.After.Files = map[string]string{}, map[string]string{}
	for _, p := range differing(c.Before, c.After) {
		if h, ok := c.Before.Files[p]; ok {
			out.Before.Files[p] = h
		}
		if h, ok := c.After.Files[p]; ok {
			out.After.Files[p] = h
		}
	}
	out.Before.Dirs, out.After.Dirs = without(c.Before.Dirs, c.After.Dirs), without(c.After.Dirs, c.Before.Dirs)
	return out
}

func without(a, b map[string]bool) map[string]bool {
	out := map[string]bool{}
	for p := range a {
		if !b[p] {
			out[p] = true
		}
	}
	return out
}

func differing(a, b Tree) []string {
	var out []string
	for p, h := range a.Files {
		if b.Files[p] != h {
			out = append(out, p)
		}
	}
	for p := range b.Files {
		if _, ok := a.Files[p]; !ok {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// Change is one thing an undo will do. Kind is "restore" (put the other version
// in place), "remove" or "create" (bring back a missing file).
type Change struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	from string
	to   string
}

// Plan is what an undo would do right now. ID changes if anything in it does.
type Plan struct {
	ID      string   `json:"id"`
	Redo    bool     `json:"redo"`
	Changes []Change `json:"changes"`
	Skipped []string `json:"skipped"`
	rmdirs  []string
	mkdirs  []string
}

func makePlan(c *Checkpoint, now Tree) Plan {
	from, to := c.direction()
	pl := Plan{Redo: c.Undone, Changes: []Change{}, Skipped: []string{}}
	taken := map[string]bool{} // what is in the folder and stays there, folded
	for p := range now.Files {
		taken[fold(p)] = true
	}
	for p := range now.Unknown {
		taken[p] = true
	}
	var creates []Change
	for _, p := range differing(from, to) {
		f, inFrom := from.Files[p]
		t, inTo := to.Files[p]
		n, inNow := now.Files[p]
		if n == t && inNow == inTo && !blocked(now.Unknown, p) {
			continue // already as wanted
		}
		if n != f || inNow != inFrom || blocked(from.Unknown, p) || blocked(to.Unknown, p) || blocked(now.Unknown, p) || c.User[fold(p)] {
			pl.Skipped = append(pl.Skipped, p)
			continue
		}
		switch {
		case !inTo:
			pl.Changes = append(pl.Changes, Change{Path: p, Kind: "remove", from: f})
			delete(taken, fold(p))
		case !inFrom:
			creates = append(creates, Change{Path: p, Kind: "create", to: t})
		default:
			pl.Changes = append(pl.Changes, Change{Path: p, Kind: "restore", from: f, to: t})
		}
	}
	// Something may now be where a file has to come back: the same name in other
	// letters, a file where its folder was, or a folder where the file was.
	inUse := map[string]bool{}
	for p := range taken {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			inUse[d] = true
		}
	}
	for _, ch := range creates {
		if blocked(taken, ch.Path) || inUse[fold(ch.Path)] {
			pl.Skipped = append(pl.Skipped, ch.Path)
			continue
		}
		pl.Changes = append(pl.Changes, ch)
	}
	for d := range from.Dirs {
		if !to.Dirs[d] && now.Dirs[d] {
			pl.rmdirs = append(pl.rmdirs, d)
		}
	}
	for d := range to.Dirs {
		if !from.Dirs[d] && !now.Dirs[d] {
			pl.mkdirs = append(pl.mkdirs, d)
		}
	}
	slices.Sort(pl.rmdirs)
	slices.Reverse(pl.rmdirs) // inner folders first
	slices.Sort(pl.mkdirs)
	slices.Sort(pl.Skipped)
	h := sha256.New()
	fmt.Fprintln(h, pl.Redo, pl.Skipped, pl.rmdirs, pl.mkdirs)
	for _, ch := range pl.Changes {
		fmt.Fprintf(h, "%q %s %s %s\n", ch.Path, ch.Kind, ch.from, ch.to)
	}
	pl.ID = hex.EncodeToString(h.Sum(nil))
	return pl
}

// beforeChange lets tests make a step fail.
var beforeChange = func(Change) error { return nil }

// apply carries out a plan. On an error it reverses what it did.
func apply(root *os.Root, store *blobs, pl Plan) error {
	for _, ch := range pl.Changes {
		for _, h := range []string{ch.from, ch.to} {
			if h != "" {
				if err := store.check(h); err != nil {
					return fmt.Errorf("Nothing was changed, because the saved copy of %s cannot be used.", ch.Path)
				}
			}
		}
	}
	var done []Change
	run := func(kinds ...string) error {
		for _, ch := range pl.Changes {
			if !slices.Contains(kinds, ch.Kind) {
				continue
			}
			err := beforeChange(ch)
			if err == nil {
				err = change(root, store, ch)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", ch.Path, err)
			}
			done = append(done, ch)
		}
		return nil
	}
	err := run("remove")
	if err == nil {
		for _, d := range pl.rmdirs {
			root.Remove(filepath.FromSlash(d)) // fails, as it should, unless the folder is empty
		}
		err = run("restore", "create")
	}
	if err == nil {
		for _, d := range pl.mkdirs {
			root.MkdirAll(filepath.FromSlash(d), 0o755)
		}
		return nil
	}
	var stuck []string
	for _, ch := range slices.Backward(done) {
		back := Change{Path: ch.Path, from: ch.to, to: ch.from, Kind: map[string]string{"remove": "create", "create": "remove", "restore": "restore"}[ch.Kind]}
		if change(root, store, back) != nil {
			stuck = append(stuck, ch.Path)
		}
	}
	if len(stuck) > 0 {
		return fmt.Errorf("It stopped partway (%w). These files could not be returned to how they were: %s. Copies are in %s", err, strings.Join(stuck, ", "), store.dir)
	}
	return fmt.Errorf("Nothing was changed. One file could not be written, perhaps because another program has it open (%w).", err)
}

var errMoved = errors.New("it changed just now")

// change makes one change, after checking once more that the file is as expected.
func change(root *os.Root, store *blobs, ch Change) error {
	name := filepath.FromSlash(ch.Path)
	if ch.Kind != "create" {
		if info, err := root.Lstat(name); err != nil {
			return err
		} else if !info.Mode().IsRegular() {
			return errMoved
		}
		if h, err := hashFile(root, ch.Path); err != nil {
			return err
		} else if h != ch.from {
			return errMoved
		}
	}
	if ch.Kind == "remove" {
		return root.Remove(name)
	}
	mode := fs.FileMode(0o644)
	target := name
	if ch.Kind == "restore" {
		info, err := root.Stat(name)
		if err != nil {
			return err
		}
		mode = info.Mode().Perm()
		// Written beside the file and then swapped in, so it is never half written.
		target = filepath.Join(filepath.Dir(name), ".pairwren-"+rand.Text()+".tmp")
	} else if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	in, err := os.Open(store.path(ch.to))
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && target != name {
		err = root.Rename(target, name)
	}
	if err != nil {
		root.Remove(target) // made by us a moment ago
	}
	return err
}

// undoStore keeps the last build of each project folder.
type undoStore struct{ dir string }

func (u *undoStore) folder(dir string) string {
	key := filepath.Clean(dir)
	if runtime.GOOS == "windows" {
		key = fold(key)
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(u.dir, hex.EncodeToString(sum[:12]))
}

func (u *undoStore) blobs(dir string) *blobs { return &blobs{filepath.Join(u.folder(dir), "files")} }
func (u *undoStore) state(dir string) string { return filepath.Join(u.folder(dir), "build.json") }

func (u *undoStore) load(dir string) *Checkpoint {
	raw, err := os.ReadFile(u.state(dir))
	var c Checkpoint
	if err != nil || json.Unmarshal(raw, &c) != nil || !strings.EqualFold(c.Dir, filepath.Clean(dir)) {
		return nil
	}
	return &c
}

func (u *undoStore) save(c *Checkpoint) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(u.folder(c.Dir), 0o700); err != nil {
		return err
	}
	tmp := u.state(c.Dir) + ".new"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, u.state(c.Dir))
}

// tidy deletes copies that the saved build does not need, and the copies of
// all but the most recent projects.
func (u *undoStore) tidy(dir string) {
	keep := map[string]bool{}
	if c := u.load(dir); c != nil {
		for _, t := range []Tree{c.Before, c.After} {
			for _, h := range t.Files {
				keep[h] = true
			}
		}
	}
	files, _ := os.ReadDir(u.blobs(dir).dir)
	for _, f := range files {
		if !keep[f.Name()] {
			os.Remove(filepath.Join(u.blobs(dir).dir, f.Name()))
		}
	}
	type old struct {
		path string
		at   time.Time
	}
	var all []old
	folders, _ := os.ReadDir(u.dir)
	for _, f := range folders {
		p := filepath.Join(u.dir, f.Name())
		if _, err := hex.DecodeString(f.Name()); err != nil || !f.IsDir() || p == u.folder(dir) {
			continue
		}
		var at time.Time // a folder without a saved build goes first
		if info, err := os.Stat(filepath.Join(p, "build.json")); err == nil {
			at = info.ModTime()
		}
		all = append(all, old{p, at})
	}
	slices.SortFunc(all, func(a, b old) int { return b.at.Compare(a.at) })
	for i, o := range all {
		if i >= undoKeepFolders-1 {
			os.RemoveAll(o.path)
		}
	}
}

// open opens the project, and says where in it the store is, if it is there.
func (u *undoStore) open(dir string) (*os.Root, string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	if rel, err := filepath.Rel(dir, u.dir); err == nil && filepath.IsLocal(rel) {
		return root, filepath.ToSlash(rel), nil
	}
	return root, "", nil
}

// plan works out what an undo would do now. It changes nothing.
func (u *undoStore) plan(ctx context.Context, dir string) (Plan, error) {
	pl, _, root, err := u.prepare(ctx, dir)
	if root != nil {
		root.Close()
	}
	return pl, err
}

func (u *undoStore) prepare(ctx context.Context, dir string) (Plan, *Checkpoint, *os.Root, error) {
	c := u.load(dir)
	if c == nil {
		return Plan{}, nil, nil, errors.New("There is no build to undo in this folder.")
	}
	root, skip, err := u.open(dir)
	if err != nil {
		return Plan{}, nil, nil, err
	}
	now, err := scan(ctx, root, skip, nil)
	if err != nil {
		root.Close()
		return Plan{}, nil, nil, fmt.Errorf("The folder could not be checked, so nothing was changed: %w", err)
	}
	return makePlan(c, now), c, root, nil
}

// undo carries out the plan the user saw, or nothing if it no longer fits.
func (u *undoStore) undo(ctx context.Context, dir, id string) (Plan, error) {
	pl, c, root, err := u.prepare(ctx, dir)
	if err != nil {
		return pl, err
	}
	defer root.Close()
	if pl.ID != id {
		return pl, errors.New("Some files changed after you opened this list, so nothing was done. Check the new list and try again.")
	}
	if err := apply(root, u.blobs(dir), pl); err != nil {
		return pl, err
	}
	// From here on only these files count, so that reversing this puts back
	// exactly what it changed.
	for _, p := range differing(c.Before, c.After) {
		if !slices.ContainsFunc(pl.Changes, func(ch Change) bool { return ch.Path == p }) {
			c.User[fold(p)] = true
		}
	}
	c.Undone = !c.Undone
	if err := u.save(c); err != nil {
		return pl, fmt.Errorf("The files were changed as listed, but Pairwren could not write that down, so this cannot be reversed: %w", err)
	}
	return pl, nil
}

// recorder follows one build. Its methods are called around each step that may
// change files.
type recorder struct {
	store  *undoStore
	c      Checkpoint
	begun  bool
	saved  bool
	off    bool            // this build cannot be undone
	seen   Tree            // what the reviewer saw last
	looked Tree            // what was there when a page was opened last
	mine   func() []string // files the user added while a step was going on
}

// before runs ahead of a step that may change files.
func (r *recorder) before(ctx context.Context) error {
	if r.off {
		return nil
	}
	root, skip, err := r.store.open(r.c.Dir)
	if err != nil {
		return r.fail(err)
	}
	defer root.Close()
	if !r.begun {
		if r.c.Before, err = scan(ctx, root, skip, r.store.blobs(r.c.Dir)); err != nil {
			return r.fail(err)
		}
		r.c.After, r.c.User, r.begun = r.c.Before, map[string]bool{}, true
		return nil
	}
	now, err := scan(ctx, root, skip, nil)
	if err != nil {
		return r.fail(err)
	}
	for _, p := range differing(r.c.After, now) {
		r.c.User[fold(p)] = true // nobody else was allowed to write
	}
	return nil
}

// after runs once the step has ended, also if it failed or was stopped.
func (r *recorder) after(ctx context.Context) error {
	if r.off || !r.begun {
		return nil
	}
	root, skip, err := r.store.open(r.c.Dir)
	if err != nil {
		return r.fail(err)
	}
	defer root.Close()
	if r.c.After, err = scan(ctx, root, skip, r.store.blobs(r.c.Dir)); err != nil {
		return r.fail(err)
	}
	if r.mine != nil {
		for _, p := range r.mine() {
			r.c.User[fold(p)] = true
		}
	}
	if !r.saved && len(differing(r.c.Before, r.c.After)) == 0 {
		return nil // keep the build before this one
	}
	small := r.c.trim()
	if err := r.store.save(&small); err != nil {
		return r.fail(err)
	}
	r.saved = true
	return nil
}

// known reports whether changed can be relied on.
func (r *recorder) known() bool { return r != nil && !r.off && r.begun }

// changed lists the files this build has changed so far, however it did that.
func (r *recorder) changed() []string {
	return slices.DeleteFunc(differing(r.c.Before, r.c.After), func(p string) bool { return r.c.User[fold(p)] })
}

// fail gives up on this build. The build before it goes too, because "undo the
// last build" would otherwise undo the wrong one.
func (r *recorder) fail(err error) error {
	r.off = true
	if errors.Is(err, context.Canceled) {
		return nil // stopped before the step began, so what is saved still holds
	}
	r.saved = false
	os.Remove(r.store.state(r.c.Dir))
	return err
}

func (r *recorder) end() {
	if r.begun || r.off {
		r.store.tidy(r.c.Dir)
	}
}
