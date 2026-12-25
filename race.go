package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// In a race both agents build the same thing at the same time, each in its own
// copy of the project. The user tries both versions without knowing whose they
// are, and picks one. Only that one goes into the project, through the same code
// as undo: it never replaces a file that the user changed in the meantime, and
// it can be undone.

// Entry is one version a race produced.
type Entry struct {
	Label   string   `json:"label"`
	Text    string   `json:"text"`  // the report
	Files   []string `json:"files"` // what it changed
	Picture string   `json:"picture,omitempty"`
	Page    string   `json:"page,omitempty"`
	Errors  []string `json:"errors,omitempty"`
	Why     string   `json:"why,omitempty"` // there is no picture of the page
}

// Score counts the versions the user picked.
type Score struct {
	Claude int `json:"claude"`
	Codex  int `json:"codex"`
}

type raceStore struct {
	dir   string // for the copies
	score string // the file with the score
}

// race is the part of a race that the preview needs.
type race struct {
	places map[string]*workplace // by label
}

// tidy removes copies that an earlier run of the app left behind.
func (rs *raceStore) tidy() {
	old, _ := os.ReadDir(rs.dir)
	for _, d := range old {
		if info, err := d.Info(); err == nil && d.IsDir() && time.Since(info.ModTime()) > 24*time.Hour {
			os.RemoveAll(filepath.Join(rs.dir, d.Name()))
		}
	}
}

func (rs *raceStore) read() Score {
	var s Score
	if raw, err := os.ReadFile(rs.score); err == nil {
		json.Unmarshal(raw, &s)
	}
	return s
}

func (rs *raceStore) won(agent string) Score {
	s := rs.read()
	if agent == Claude {
		s.Claude++
	} else {
		s.Codex++
	}
	raw, _ := json.Marshal(s)
	os.WriteFile(rs.score, raw, 0o600)
	return s
}

// copyOut writes a saved folder somewhere else.
func copyOut(t Tree, store *blobs, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for d := range t.Dirs {
		if err := root.MkdirAll(filepath.FromSlash(d), 0o755); err != nil {
			return err
		}
	}
	one := func(p, hash string) error {
		in, err := os.Open(store.path(hash))
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := root.OpenFile(filepath.FromSlash(p), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		return errors.Join(err, out.Close())
	}
	for p, hash := range t.Files {
		if err := one(p, hash); err != nil {
			return err
		}
	}
	return nil
}

// rescan notes what a step of a race did to its copy.
func (e *Engine) rescan(ctx context.Context, project string, at *workplace) error {
	root, err := os.OpenRoot(at.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	now, err := scan(ctx, root, "", e.undo.blobs(project))
	if err != nil {
		return fmt.Errorf("The copy could not be read: %w", err)
	}
	at.after = now
	return nil
}

func raceIntro(self string) string {
	return fmt.Sprintf("You are %s, in a race with %s, another AI model. You each build your own version of the same task, in your own copy of the user's project, "+
		"without seeing the other one. The user tries both versions and picks one. Make yours the better one: first it has to work, then it has to be good to look at and to use. ",
		displayName(self), displayName(other(self))) + thrift + pictureRules
}

func (e *Engine) runRace(ctx context.Context, s Settings, task string) (string, error) {
	if e.undo == nil || e.races == nil {
		return "", errors.New("A race is not possible, because Pairwren has no folder to keep copies in.")
	}
	for _, a := range both {
		if err := e.checkLimit(ctx, s, a); err != nil {
			return "", err
		}
	}
	project := filepath.Clean(s.Dir)
	root, skip, err := e.undo.open(project)
	if err != nil {
		return "", err
	}
	before, err := scan(ctx, root, skip, e.undo.blobs(project))
	root.Close()
	if err != nil {
		return "", errors.New("A race needs copies of the project, and that is not possible here: " + whyNoCopy(err))
	}
	base := filepath.Join(e.races.dir, strings.ToLower(rand.Text()[:10]))
	places := map[string]*workplace{}
	defer func() {
		for _, at := range places {
			if e.previews != nil {
				e.previews.forget(at.dir)
			}
		}
		os.RemoveAll(base)
		e.undo.tidy(project)
	}()
	for _, a := range both {
		at := &workplace{dir: filepath.Join(base, a), sessions: map[string]string{}, race: true, before: before, after: before}
		if err := copyOut(before, e.undo.blobs(project), at.dir); err != nil {
			return "", fmt.Errorf("Pairwren could not copy the project: %w", err)
		}
		places[a] = at
	}
	makers := map[string]string{"A": Claude, "B": Codex}
	if rand.Text()[0] < 'M' { // about half the time
		makers["A"], makers["B"] = Codex, Claude
	}

	missing := ""
	if names := leftOut(project); names != nil {
		missing = "These are not in your copy: " + strings.Join(names, ", ") + ". "
	}
	const report = "Finish with a short report for the user, at most five lines: what you made and how to use it. Do not say who you are, because the user picks without knowing that. " + opens + ideas
	prompts := map[string]string{}
	for _, a := range both {
		prompts[a] = raceIntro(a) + "The current folder is your copy. " + missing + quote("The user's request", task) + "Do the work in the current folder. " + report
	}
	title, running := "Build", slices.Clone(both)
	results := map[string]Result{}
	for {
		got, failures := e.sprint(ctx, s, places, prompts, title, running)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		for _, a := range running {
			if err := failures[a]; err == nil {
				results[a] = got[a]
			} else if _, had := results[a]; had {
				e.emit(Event{Type: "notice", Text: err.Error() + " Its version is as it was before."})
			} else {
				e.emit(Event{Type: "notice", Text: err.Error()})
			}
		}
		if len(results) == 0 {
			return "", fmt.Errorf("Neither of them could finish. %w", failures[s.Lead])
		}
		e.mu.Lock()
		e.ideas = nil // they would give away whose version is whose, so they wait for the pick
		e.mu.Unlock()
		answer, err := e.pick(ctx, places, makers, results)
		if err != nil {
			return "", err
		}
		if answer == neither {
			return "You took neither version, so your project is as it was.", nil
		}
		if winner := makers[answer]; winner != "" && results[winner].Text+results[winner].Session != "" {
			return e.crown(ctx, project, winner, answer, task, places[winner], results)
		}
		// Anything else is a wish, so both go on with their version.
		title, running = "Improve", running[:0:0]
		for _, a := range both {
			if _, ok := results[a]; ok {
				running = append(running, a)
				yours, theirs := "A", "B"
				if makers["B"] == a {
					yours, theirs = "B", "A"
				}
				prompts[a] = "The user tried both versions. Yours is version " + yours + ", and the other one is version " + theirs + ". They say:" +
					quote("The user", answer) + "Improve your version with this in mind. " + report
			}
		}
	}
}

// sprint lets the agents work side by side until each is done.
func (e *Engine) sprint(ctx context.Context, s Settings, places map[string]*workplace, prompts map[string]string, title string, agents []string) (map[string]Result, map[string]error) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	results, failures := map[string]Result{}, map[string]error{}
	for _, a := range agents {
		wg.Go(func() {
			ctx := context.WithValue(context.WithValue(ctx, workplaceKey{}, places[a]), recorderKey{}, (*recorder)(nil))
			res, err := e.work(ctx, s, a, title, prompts[a])
			for err == nil && e.hasNotes(a) {
				res, err = e.work(ctx, s, a, "Continue", "The user added something. Take care of it in your version.")
			}
			e.emit(Event{Type: "laneEnd", Agent: a, OK: err == nil, Racing: true})
			mu.Lock()
			defer mu.Unlock()
			results[a], failures[a] = res, err
		})
	}
	wg.Wait()
	return results, failures
}

const neither = "Neither"

// pick shows the versions and waits for the user to choose one.
func (e *Engine) pick(ctx context.Context, places map[string]*workplace, makers map[string]string, results map[string]Result) (string, error) {
	r := &race{places: map[string]*workplace{}}
	ev := Event{Type: "versions", To: "user"}
	for _, label := range []string{"A", "B"} {
		a := makers[label]
		res, ok := results[a]
		if !ok {
			continue
		}
		at := places[a]
		r.places[label] = at
		v := Entry{Label: label, Text: res.Text, Files: differing(at.before, at.after)}
		if n := len(res.Views); n > 0 {
			last := res.Views[n-1]
			v.Picture, v.Page, v.Errors, v.Why = last.id, last.page, last.errors, last.why
		}
		ev.Versions = append(ev.Versions, v)
		ev.Options = append(ev.Options, label)
		if v.Picture != "" {
			ev.Pictures = append(ev.Pictures, v.Picture)
		}
	}
	ev.Options = append(ev.Options, neither)
	e.mu.Lock()
	e.race = r
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.race = nil
		e.mu.Unlock()
	}()
	answer, err := e.ask(ctx, ev)
	for _, o := range ev.Options {
		if strings.EqualFold(strings.TrimSpace(answer), o) {
			return o, err
		}
	}
	return answer, err
}

// leftOut lists what a copy of the project does not have.
func leftOut(project string) []string {
	var names []string
	entries, _ := os.ReadDir(project)
	for _, e := range entries {
		if ignoredName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

// crown puts the version the user picked into the project.
func (e *Engine) crown(ctx context.Context, project, winner, label, task string, at *workplace, results map[string]Result) (string, error) {
	r := recorderOf(ctx)
	c := Checkpoint{ID: r.c.ID, Dir: project, Before: at.before, After: at.after, User: map[string]bool{}, Undone: true}
	files := differing(c.Before, c.After)
	name := displayName(winner)
	var left []string
	if len(files) > 0 {
		small := c.trim()
		if err := e.undo.save(&small); err != nil {
			return "", fmt.Errorf("Your project is as it was, because Pairwren could not save what it needs for an undo: %w", err)
		}
		pl, err := e.undo.plan(ctx, project)
		if err == nil {
			_, err = e.undo.undo(ctx, project, pl.ID)
		}
		if err != nil {
			return "", fmt.Errorf("%w\nYour pick is not lost. Press \"Redo last build\" to try again.", err)
		}
		left = pl.Skipped
		c.Undone = false
		if saved := e.undo.load(project); saved != nil {
			c.User = saved.User
		}
		r.c, r.begun, r.saved = c, true, true
	}
	score := e.races.read()
	if len(results) == 2 {
		score = e.races.won(winner)
	}
	news := fmt.Sprintf("You and your partner each built a version of this on your own:%sThe user picked %s's version. It is in the project now. ", quote("The user's request", task), name)
	if len(files) > 0 {
		news += "It changed these files:\n- " + strings.Join(files[:min(len(files), 40)], "\n- ")
	}
	news += quote(name+"'s report", results[winner].Text)
	e.mu.Lock()
	e.later = append(e.later, news)
	e.ideas = results[winner].Ideas
	e.keepState()
	e.mu.Unlock()
	page := ""
	if n := len(results[winner].Views); n > 0 {
		page = results[winner].Views[n-1].page
	}
	e.emit(Event{Type: "picked", Agent: winner, Text: label, Score: &score, Page: page, OK: true})
	if len(left) > 0 {
		e.emit(Event{Type: "notice", Text: "These files were left alone, because you changed them in the meantime: " + strings.Join(left, ", ")})
	}
	if len(files) == 0 {
		return name + "'s version changed no files.", nil
	}
	files = slices.DeleteFunc(files, func(f string) bool { return c.After.Files[f] == "" }) // it deleted these
	where := ""
	switch n := len(files); {
	case n > 3:
		where = fmt.Sprintf(": %d files", n)
	case n > 0:
		where = ": " + strings.Join(files, ", ")
	}
	return name + "'s version is in your folder now" + where + ".", nil
}
