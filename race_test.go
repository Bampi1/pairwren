package main

import (
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// racer stands in for both agents. work is called for each step, in the folder
// the agent works in.
type racer struct {
	mu    sync.Mutex
	turns []Turn
	work  func(t Turn, n int) (string, error) // n counts the agent's own steps from 1
}

func (r *racer) run(ctx context.Context, t Turn, sink Sink) (Result, error) {
	r.mu.Lock()
	r.turns = append(r.turns, t)
	n := len(r.of(t.Agent))
	r.mu.Unlock()
	text, err := r.work(t, n)
	if err != nil {
		return Result{}, err
	}
	sink("text", text)
	return Result{Text: text, Session: t.Agent + "-race"}, ctx.Err()
}

func (r *racer) of(agent string) []Turn {
	var out []Turn
	for _, t := range r.turns {
		if t.Agent == agent {
			out = append(out, t)
		}
	}
	return out
}

func racing(t *testing.T, work func(Turn, int) (string, error)) (*Engine, *racer, Settings) {
	t.Helper()
	r := &racer{work: work}
	e := withStores(t, r.run)
	base := t.TempDir()
	e.races = &raceStore{dir: filepath.Join(base, "race"), score: filepath.Join(base, "score.json")}
	e.previews = startPreviews(t)
	e.photograph = fakeCamera
	s := defaultSettings()
	s.Mode, s.Dir = "race", t.TempDir()
	return e, r, s
}

// fakeCamera reports an error for each page that has "BUG" in it.
func fakeCamera(_ context.Context, dir, page string) ([]byte, []finding, error) {
	raw, err := os.ReadFile(filepath.Join(dir, page))
	if err != nil {
		return nil, nil, err
	}
	var found []finding
	for word, f := range map[string]finding{"BUG": {"error", "Uncaught BUG", page, 3}, "ONLINE": {"outside", "api.example.com", "", 0}} {
		if strings.Contains(string(raw), word) {
			found = append(found, f)
		}
	}
	return testPNG(color.White), found, nil
}

func put(dir, name, text string) { os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644) }

// labelOf tells which version is whose, from the files they changed.
func labelOf(t *testing.T, ev Event, file string) string {
	t.Helper()
	for _, v := range ev.Versions {
		if slices.Contains(v.Files, file) {
			return v.Label
		}
	}
	t.Fatalf("no version with %s: %+v", file, ev.Versions)
	return ""
}

func TestRace(t *testing.T) {
	seenA := map[bool]bool{}
	for try := 0; try < 60 && len(seenA) < 2; try++ { // until each of them has been version A
		e, r, s := racing(t, func(x Turn, n int) (string, error) {
			put(x.Dir, "index.html", "<p>by "+x.Agent)
			put(x.Dir, x.Agent+".txt", "x")
			os.Remove(filepath.Join(x.Dir, "old.txt"))
			return "It is a page.\nNEXT: Add sound from " + x.Agent, nil
		})
		write(t, s.Dir, map[string]string{"old.txt": "old", "keep/k.txt": "k", "node_modules/m.js": "m", ".env": "KEY"})
		before := read(t, s.Dir)
		if err := e.Start(s, "make a page", Attached{}); err != nil {
			t.Fatal(err)
		}
		ev := waitFor(t, e, "versions")
		same(t, "the project during a race", read(t, s.Dir), before)
		if len(r.turns) != 2 || r.turns[0].Dir == r.turns[1].Dir || r.turns[0].Dir == s.Dir {
			t.Fatalf("%+v", r.turns)
		}
		for _, x := range r.turns {
			if have := read(t, x.Dir); have["keep/k.txt"] != "k" || have[".env"] != "KEY" || have["node_modules/"] != "" || !x.Write || x.Session != "" {
				t.Errorf("%+v %v", x, have)
			}
			if !strings.Contains(x.Prompt, "make a page") || !strings.Contains(x.Prompt, "not in your copy: node_modules") {
				t.Error(x.Prompt)
			}
		}
		if raw, _ := json.Marshal(ev); len(ev.Versions) != 2 || strings.Contains(string(raw), "NEXT") || strings.Contains(string(raw), "Add sound") || !slices.Equal(ev.Options, []string{"A", "B", "Neither"}) {
			t.Fatalf("%s", raw)
		}
		for _, v := range ev.Versions {
			if v.Page != "index.html" || v.Picture == "" || v.Errors != nil || v.Text != "It is a page." || len(v.Files) != 3 {
				t.Errorf("%+v", v)
			}
			if p, err := e.Preview(bg, s.Dir, v.Label); err != nil || p.Page != "index.html" {
				t.Errorf("%+v %v", p, err)
			}
		}
		mine := labelOf(t, ev, "codex.txt")
		seenA[mine == "A"] = true
		if err := e.Say(strings.ToLower(mine), Attached{}); err != nil {
			t.Fatal(err)
		}
		end := finish(t, e)
		picked := waitFor(t, e, "picked")
		if !end.OK || end.Build == "" || end.Changed != 3 || !slices.Equal(end.Ideas, []string{"Add sound from codex"}) || picked.Agent != Codex || *picked.Score != (Score{0, 1}) {
			t.Errorf("%+v %+v", end, picked)
		}
		after := read(t, s.Dir)
		if after["index.html"] != "<p>by codex" || after["codex.txt"] != "x" || after["claude.txt"] != "" || after["old.txt"] != "" || after["node_modules/m.js"] != "m" {
			t.Errorf("%v", after)
		}
		if left, _ := os.ReadDir(e.races.dir); len(left) > 0 {
			t.Error("the copies are still there")
		}
		if _, err := e.Preview(bg, s.Dir, mine); err == nil {
			t.Error("a version can still be opened")
		}
		if c, err := e.Changes(bg, s.Dir, end.Build); err != nil || len(c) != 3 {
			t.Error(c, err)
		}
		undoNow(t, e.undo, s.Dir)
		same(t, "undo after a race", read(t, s.Dir), before)
		undoNow(t, e.undo, s.Dir)
		same(t, "redo after a race", read(t, s.Dir), after)

		// Both know how it ended when the work goes on.
		s.Mode = "build"
		if err := e.Start(s, "make it blue", Attached{}); err != nil {
			t.Fatal(err)
		}
		finish(t, e)
		for _, x := range r.turns[2:4] {
			if !strings.Contains(x.Prompt, "The user picked ChatGPT's version") || !strings.Contains(x.Prompt, "- index.html") || x.Dir != s.Dir || x.Session != "" {
				t.Errorf("%+v", x)
			}
		}
	}
	if len(seenA) < 2 {
		t.Error("the same one is always version A")
	}
}

func TestRaceWishThenNeither(t *testing.T) {
	e, r, s := racing(t, func(x Turn, n int) (string, error) {
		if n == 1 {
			put(x.Dir, x.Agent+".html", "BUG")
			return "one", nil
		}
		put(x.Dir, x.Agent+".html", strings.Repeat("fine ", n))
		return "ASK USER: Is it good?", nil
	})
	put(s.Dir, "a.txt", "1")
	// A build from before the race, which can still be undone afterwards.
	build(t, e.undo, s.Dir, func() { put(s.Dir, "a.txt", "2") })
	if err := e.Start(s, "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	ev := waitFor(t, e, "versions")
	for _, a := range both { // the page had an error, then a question that nobody hears
		mine := r.of(a)
		if len(mine) != 3 || !strings.Contains(mine[1].Prompt, "Uncaught BUG ("+a+".html, line 3)") || !strings.Contains(mine[2].Prompt, "no questions") || mine[2].Session != a+"-race" {
			t.Fatalf("%+v", mine)
		}
	}
	if err := e.Say("bigger letters", Attached{}); err != nil {
		t.Fatal(err)
	}
	for len(history(e)) == 0 || last(e).Type != "versions" || last(e).Seq == ev.Seq {
	}
	for _, a := range both {
		x := r.of(a)[3]
		if yours := labelOf(t, ev, a+".html"); !strings.Contains(x.Prompt, "Yours is version "+yours) || !strings.Contains(x.Prompt, "bigger letters") {
			t.Error(x.Prompt)
		}
	}
	e.Say("neither", Attached{})
	if end := finish(t, e); !end.OK || end.Build != "" || end.Ideas != nil || !strings.Contains(end.Text, "neither version") {
		t.Errorf("%+v", end)
	}
	if got := read(t, s.Dir); len(got) != 1 || got["a.txt"] != "2" || e.races.read() != (Score{}) {
		t.Error(got)
	}
	undoNow(t, e.undo, s.Dir)
	same(t, "undo of the build before", read(t, s.Dir), map[string]string{"a.txt": "1"})
}

func TestRaceKeepsWhatTheUserDid(t *testing.T) {
	e, _, s := racing(t, func(x Turn, n int) (string, error) {
		put(x.Dir, "a.txt", x.Agent)
		put(x.Dir, "b.txt", x.Agent)
		put(x.Dir, x.Agent, "")
		return "done", nil
	})
	write(t, s.Dir, map[string]string{"a.txt": "1", "b.txt": "1"})
	e.Start(s, "x", Attached{})
	ev := waitFor(t, e, "versions")
	put(s.Dir, "a.txt", "the user's")
	e.Say(labelOf(t, ev, Claude), Attached{})
	if end := finish(t, e); !end.OK || end.Changed != 2 {
		t.Errorf("%+v", end)
	}
	if n := waitFor(t, e, "notice"); !strings.Contains(n.Text, "a.txt") || strings.Contains(n.Text, "b.txt") {
		t.Error(n)
	}
	same(t, "the pick", read(t, s.Dir), map[string]string{"a.txt": "the user's", "b.txt": Claude, Claude: ""})
	undoNow(t, e.undo, s.Dir)
	same(t, "undo", read(t, s.Dir), map[string]string{"a.txt": "the user's", "b.txt": "1"})
}

func TestRaceWithFailures(t *testing.T) {
	for _, bad := range []string{Claude, "both"} {
		e, _, s := racing(t, func(x Turn, n int) (string, error) {
			if x.Agent == bad || bad == "both" {
				return "", limitError{x.Agent, "You've hit your limit"}
			}
			put(x.Dir, "a.txt", x.Agent)
			return "done", nil
		})
		e.Start(s, "x", Attached{})
		if bad == "both" {
			if end := finish(t, e); end.OK || !strings.Contains(end.Text, "Neither of them could finish") {
				t.Errorf("%+v", end)
			}
			continue
		}
		if ev := waitFor(t, e, "versions"); len(ev.Versions) != 1 || len(ev.Options) != 2 {
			t.Fatalf("%+v", ev)
		} else {
			e.Say(ev.Versions[0].Label, Attached{})
		}
		if end := finish(t, e); !end.OK || read(t, s.Dir)["a.txt"] != Codex || e.races.read() != (Score{}) {
			t.Errorf("%+v", end)
		}
	}
}

func TestStopRace(t *testing.T) {
	started := make(chan string, 2)
	e, _, s := racing(t, nil)
	e.run = func(ctx context.Context, x Turn, _ Sink) (Result, error) {
		put(x.Dir, "half.txt", "x")
		started <- x.Dir
		<-ctx.Done()
		return Result{}, ctx.Err()
	}
	e.Start(s, "x", Attached{})
	dir := <-started
	<-started
	if err := e.Say("faster", Attached{}); err != nil {
		t.Error(err)
	}
	if n := last(e); n.Type != "note" || n.To != "" || len(e.notes[Claude]) != 1 || len(e.notes[Codex]) != 1 {
		t.Errorf("%+v %v", n, e.notes)
	}
	e.Stop()
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) || len(read(t, s.Dir)) != 0 {
		t.Error("something is left")
	}
	if end := last(e); end.OK || end.Build != "" {
		t.Errorf("%+v", end)
	}
}
