package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// building is an engine with a fake camera and these agents.
func building(t *testing.T, work func(Turn, int) (string, error)) (*Engine, *racer, Settings) {
	t.Helper()
	e, r, s := racing(t, work)
	s.Mode = "build"
	return e, r, s
}

func TestPageIsChecked(t *testing.T) {
	e, r, s := building(t, func(x Turn, n int) (string, error) {
		switch {
		case !x.Write:
			return "VERDICT: APPROVED", nil
		case n == 1: // it does not ask to show the page
			put(x.Dir, "style.css", "x")
			put(x.Dir, "index.html", "BUG")
			return "Made the page.\nNEXT: Add sound", nil
		}
		put(x.Dir, "index.html", "fine")
		return "It was a typo.\nSHOW PAGE: index.html", nil
	})
	if end := runToEnd(t, e, s); !end.OK || !slices.Equal(end.Ideas, []string{"Add sound"}) || end.Changed != 2 {
		t.Errorf("%+v", end)
	}
	if len(r.turns) != 3 {
		t.Fatalf("%d turns", len(r.turns))
	}
	fix, review := r.turns[1], r.turns[2]
	if !fix.Write || !strings.Contains(fix.Prompt, "- index.html: Uncaught BUG (index.html, line 3)") {
		t.Error(fix.Prompt)
	}
	if review.Agent != Codex || len(review.Pictures) != 1 || !strings.Contains(review.Prompt, "Pairwren opened index.html in a browser, without clicking anything. A picture of it comes with this message. The browser reported no errors.") ||
		!strings.Contains(review.Prompt, "Made the page.\n\nThen fixed errors the browser reported:\nIt was a typo.") || !strings.Contains(review.Prompt, "+fine") || strings.Contains(review.Prompt, "+BUG") {
		t.Errorf("%d pictures\n%s", len(review.Pictures), review.Prompt)
	}
	var shown []Event
	for _, ev := range history(e) {
		if ev.Type == "picture" {
			shown = append(shown, ev)
		}
	}
	if len(shown) != 2 || shown[0].Page != "index.html" || len(shown[0].Errors) != 1 || shown[1].Errors != nil || len(shown[1].Pictures) != 1 {
		t.Errorf("%+v", shown)
	}
	if v, _ := e.Preview(bg, s.Dir, ""); v.Page != "index.html" {
		t.Errorf("%+v", v)
	}
}

func TestPageIsCheckedOnlyWhenUseful(t *testing.T) {
	looked := 0
	run := func(before map[string]string, work func(Turn, int) (string, error)) (*racer, []Event) {
		t.Helper()
		e, r, s := building(t, work)
		e.photograph = func(ctx context.Context, dir, page string) ([]byte, []finding, error) {
			looked++
			return fakeCamera(ctx, dir, page)
		}
		write(t, s.Dir, before)
		looked = 0
		if end := runToEnd(t, e, s); !end.OK {
			t.Errorf("%+v", end)
		}
		return r, history(e)
	}
	approve := func(work func(Turn, int) string) func(Turn, int) (string, error) {
		return func(x Turn, n int) (string, error) {
			if !x.Write {
				return "VERDICT: APPROVED", nil
			}
			return work(x, n), nil
		}
	}
	// An error that stays is reported to the reviewer, not tried again and again.
	r, _ := run(nil, approve(func(x Turn, n int) string { put(x.Dir, "index.html", strings.Repeat("BUG", n)); return "done" }))
	if len(r.turns) != 3 || looked != 2 || !strings.Contains(r.turns[2].Prompt, "The browser reported these errors:\n- Uncaught BUG") {
		t.Errorf("%d turns, looked %d times", len(r.turns), looked)
	}
	// With a part that needs the internet, an error proves nothing.
	r, _ = run(nil, approve(func(x Turn, _ int) string { put(x.Dir, "index.html", "BUG ONLINE"); return "done" }))
	if len(r.turns) != 2 || !strings.Contains(r.turns[1].Prompt, "could not load these from the internet") {
		t.Errorf("%d turns\n%s", len(r.turns), r.turns[1].Prompt)
	}
	// Nothing to see.
	r, _ = run(map[string]string{"index.html": "BUG", "main.go": ""}, approve(func(x Turn, _ int) string { put(x.Dir, "main.go", "x"); return "done" }))
	if len(r.turns) != 2 || looked != 0 || len(r.turns[1].Pictures) > 0 {
		t.Errorf("%d turns, looked %d times", len(r.turns), looked)
	}
	// The page that uses the changed file.
	_, all := run(map[string]string{"about/index.html": "", "game/index.html": "", "game/js/a.js": "1"}, approve(func(x Turn, _ int) string { put(x.Dir, "game/js/a.js", "2"); return "done" }))
	if i := slices.IndexFunc(all, func(ev Event) bool { return ev.Type == "picture" }); i < 0 || all[i].Page != "game/index.html" {
		t.Errorf("%+v", all)
	}
	// Only an answer: no review, no picture.
	r, all = run(map[string]string{"index.html": "x"}, approve(func(Turn, int) string { return "It is a page." }))
	if len(r.turns) != 1 || looked != 0 || last2(all) != "Claude is done. No files changed." {
		t.Errorf("%d turns, looked %d times, %q", len(r.turns), looked, last2(all))
	}
	// A page that has to be built first.
	_, all = run(nil, approve(func(x Turn, _ int) string {
		put(x.Dir, "index.html", `<script type="module" src="/src/main.jsx"></script>`)
		return "SHOW PAGE: index.html\nSHOW PAGE: nope.html"
	}))
	said := ""
	for _, ev := range all {
		if ev.Type == "tool" {
			said += ev.Text + "\n"
		}
	}
	if looked != 0 || said != "Could not show index.html: this page only works after a build step\nCould not show nope.html: the file is not in the project folder\n" {
		t.Errorf("looked %d times, %q", looked, said)
	}
}

func last2(all []Event) string { return all[len(all)-1].Text }

func TestTakeOver(t *testing.T) {
	out := func(a string) error { return limitError{a, "You've hit your session limit"} }
	work := func(x Turn, n int) (string, error) {
		switch {
		case x.Agent == Claude && n == 1:
			put(x.Dir, "a.txt", "half")
			return "Started with a.txt.", nil
		case x.Agent == Claude:
			return "", out(Claude)
		case x.Write:
			put(x.Dir, "a.txt", "whole")
			return "Finished it.", nil
		}
		return "a.txt is only half done.\nVERDICT: CHANGES NEEDED", nil
	}
	e, r, s := building(t, work)
	if err := e.Start(s, "write a.txt", Attached{}); err != nil {
		t.Fatal(err)
	}
	ask := waitFor(t, e, "ask")
	if ask.Agent != Codex || !ask.Pause || !strings.Contains(ask.Text, "Claude has reached its usage limit") || ask.Options[0] != "Let ChatGPT take over" {
		t.Fatalf("%+v", ask)
	}
	e.Say(ask.Options[0], Attached{})
	if end := finish(t, e); !end.OK || !strings.Contains(end.Text, "ChatGPT finished the job") || read(t, s.Dir)["a.txt"] != "whole" || end.Build == "" {
		t.Errorf("%+v", end)
	}
	last := r.turns[len(r.turns)-1]
	for _, want := range []string{"write a.txt", "Started with a.txt.", "a.txt is only half done.", "Files it changed so far:\n- a.txt"} {
		if !strings.Contains(last.Prompt, want) {
			t.Errorf("no %q in\n%s", want, last.Prompt)
		}
	}
	undoNow(t, e.undo, s.Dir)
	if len(read(t, s.Dir)) != 0 {
		t.Error("undo leaves something of the two")
	}

	e, _, s = building(t, work)
	e.Start(s, "write a.txt", Attached{})
	waitFor(t, e, "ask")
	e.Say("stop here", Attached{})
	if end := finish(t, e); !end.OK || !strings.Contains(end.Text, "reached its usage limit") || read(t, s.Dir)["a.txt"] != "half" {
		t.Errorf("%+v", end)
	}

	// The reviewer has none left.
	e, _, s = building(t, func(x Turn, n int) (string, error) {
		if x.Agent == Codex {
			return "", out(Codex)
		}
		put(x.Dir, "a.txt", strings.Repeat("x", n))
		return "done", nil
	})
	if end := runToEnd(t, e, s); !end.OK || !strings.Contains(end.Text, "ChatGPT could not review the work, because it has reached its usage limit") {
		t.Errorf("%+v", end)
	}
	s.PlanFirst = true
	if end := runToEnd(t, e, s); !end.OK || !strings.Contains(end.Text, "could not review") {
		t.Errorf("%+v", end)
	}
	s.Mode = "discuss"
	if end := runToEnd(t, e, s); !end.OK || !strings.Contains(end.Text, "ended early, because ChatGPT") {
		t.Errorf("%+v", end)
	}
}

func TestMessageGoesToWhoIsWorking(t *testing.T) {
	var e *Engine
	var got []message
	e = newEngine(func(ctx context.Context, x Turn, _ Sink) (Result, error) {
		if x.Agent == Claude && x.Write && got == nil {
			x.Live(func(m message) bool { got = append(got, m); return true })
			if err := e.Say("make it blue", Attached{Points: []Point{{Page: "index.html", Name: "button “Go”", Selector: "#go", HTML: "<button id=go>", Spot: "It is 5 by 5 pixels."}}}); err != nil {
				t.Error(err)
			}
			x.Live(nil)
			if err := e.Say("and bigger", Attached{}); err != nil {
				t.Error(err)
			}
			x.Missed(got[0]) // the tool did not get to it after all
		}
		return Result{Text: "ok"}, nil
	})
	s := defaultSettings()
	s.Rounds = 1
	runToEnd(t, e, s)
	notes := slices.DeleteFunc(history(e), func(ev Event) bool { return ev.Type != "note" })
	if len(notes) != 2 || notes[0].To != Claude || notes[1].To != "" || !slices.Equal(notes[0].Points, []string{"button “Go”"}) {
		t.Errorf("%+v", notes)
	}
	if len(got) != 1 || !strings.Contains(got[0].text, "make it blue") || !strings.Contains(got[0].text, "- button “Go” on index.html. Selector: #go. HTML: <button id=go>. It is 5 by 5 pixels.") {
		t.Errorf("%+v", got)
	}
}

func TestPointsAreLimited(t *testing.T) {
	if (Attached{Points: make([]Point, maxPoints+1)}).check() == nil {
		t.Error("too many")
	}
	if (Attached{Points: []Point{{HTML: strings.Repeat("x", 9000)}}}).check() == nil {
		t.Error("too long")
	}
	e := newEngine(nil)
	if e.Start(defaultSettings(), "x", Attached{Points: make([]Point, maxPoints+1)}) == nil {
		t.Error("started anyway")
	}
}

func TestIdeas(t *testing.T) {
	text, ideas := splitIdeas("Done.\n\n- **NEXT:** `Add sound`\nNEXT: Make it faster\r\nNEXT:\nNEXT: a\nNEXT: b")
	if text != "Done." || !slices.Equal(ideas, []string{"Add sound", "Make it faster", "a"}) {
		t.Errorf("%q %q", text, ideas)
	}
	if text, ideas := splitIdeas("What is NEXT: nothing"); ideas != nil || text != "What is NEXT: nothing" {
		t.Errorf("%q %q", text, ideas)
	}
	for in, want := range map[string]string{"Hi\n\nNEXT: Add so": "Hi", "Hi\nSHOW PAGE: x\nVERD": "Hi", "Hi, I SHOW you": "Hi, I SHOW you", "ASK USER: Which\n- a": "", "Hi\nNEX": "Hi",
		"SHOW PAGE: x\n\nIt is ready.\nNEXT: a\n": "It is ready.", "Hi\nAsk": "Hi\nAsk", "Hi\nNEW": "Hi"} {
		if got := hideMarks(in); got != want {
			t.Errorf("%q gave %q", in, got)
		}
	}
}

func TestShorter(t *testing.T) {
	dir := filepath.Join(os.TempDir(), "p")
	if got := shorter(dir, "Read  "+filepath.Join(dir, "a", "b.txt")); got != "Read  "+filepath.Join("a", "b.txt") {
		t.Error(got)
	}
	if got := shorter(`C:\work\p`, `Edit  C:\work\p\a.txt and C:/work/p/b`); got != `Edit  a.txt and C:/work/p/b` && got != "Edit  a.txt and b" {
		t.Error(got)
	}
}

// A page never depends on its picture.
func TestPageWithoutPicture(t *testing.T) {
	broken := func(context.Context, string, string) ([]byte, []finding, error) {
		return nil, nil, errors.New("msedge made no picture\nbrave made no picture")
	}
	for name, camera := range map[string]func(context.Context, string, string) ([]byte, []finding, error){"broken": broken, "none": nil} {
		e, r, s := building(t, func(x Turn, n int) (string, error) {
			if !x.Write {
				return "VERDICT: APPROVED", nil
			}
			put(x.Dir, "game.html", "by "+x.Agent)
			return []string{"Made it.", "Made it.\nSHOW PAGE: game.html"}[n%2], nil
		})
		e.photograph = camera
		if end := runToEnd(t, e, s); !end.OK || len(r.turns) != 2 {
			t.Fatalf("%s: %+v, %d turns", name, end, len(r.turns))
		}
		shown := waitFor(t, e, "picture")
		if shown.Page != "game.html" || shown.Text != "game.html" || shown.Pictures != nil || shown.Errors != nil || shown.Why == "" || camera != nil && shown.Why != "msedge made no picture\nbrave made no picture" {
			t.Errorf("%s: %+v", name, shown)
		}
		if p := r.turns[1].Prompt; !strings.Contains(p, "Pairwren could not try game.html in a browser on this PC") || strings.Contains(p, "reported no errors") || strings.Contains(p, "comes with this message") || len(r.turns[1].Pictures) > 0 {
			t.Errorf("%s: %s", name, p)
		}

		s.Mode = "race"
		s.Dir = t.TempDir()
		if err := e.Start(s, "make a game", Attached{}); err != nil {
			t.Fatal(err)
		}
		ev := waitFor(t, e, "versions")
		for _, v := range ev.Versions {
			if v.Page != "game.html" || v.Picture != "" || v.Why == "" || v.Errors != nil {
				t.Errorf("%s: %+v", name, v)
			}
			if p, err := e.Preview(bg, s.Dir, v.Label); err != nil || p.Page != "game.html" {
				t.Errorf("%s: %+v %v", name, p, err)
			}
		}
		e.Say("A", Attached{})
		if end := finish(t, e); !end.OK || !strings.HasSuffix(end.Text, "'s version is in your folder now: game.html.") {
			t.Errorf("%s: %+v", name, end)
		}
		if picked := waitFor(t, e, "picked"); picked.Page != "game.html" {
			t.Errorf("%s: %+v", name, picked)
		}
	}
}

// A page that hangs is for its builder to fix, in a race too.
func TestStuckPageInRace(t *testing.T) {
	e, r, s := racing(t, func(x Turn, n int) (string, error) {
		put(x.Dir, "game.html", []string{"", "stuck", "fine"}[n])
		return "Made it.\nSHOW PAGE: game.html", nil
	})
	e.photograph = func(ctx context.Context, dir, page string) ([]byte, []finding, error) {
		if read(t, dir)[page] == "stuck" {
			return nil, []finding{{Kind: "error", Text: "The page did not finish loading"}}, errNoPicture
		}
		return fakeCamera(ctx, dir, page)
	}
	if err := e.Start(s, "make a game", Attached{}); err != nil {
		t.Fatal(err)
	}
	ev := waitFor(t, e, "versions")
	if len(r.turns) != 4 || !strings.Contains(r.turns[3].Prompt, "game.html: The page did not finish loading") {
		t.Errorf("%d turns\n%s", len(r.turns), r.turns[len(r.turns)-1].Prompt)
	}
	for _, v := range ev.Versions {
		if v.Picture == "" || v.Errors != nil || v.Why != "" {
			t.Errorf("%+v", v)
		}
	}
	e.Say("Neither", Attached{})
	finish(t, e)
}
