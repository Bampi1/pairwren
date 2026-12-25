package main

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// planned has the plan steps on, which are off by default.
func planned() Settings {
	s := defaultSettings()
	s.PlanFirst, s.Rounds = true, 3
	return s
}

func TestShortBuildByDefault(t *testing.T) {
	f := &fake{replies: []string{"built", "Fix the title.\nVERDICT: CHANGES NEEDED", "fixed", "VERDICT: APPROVED"}}
	if end := runToEnd(t, newEngine(f.run), defaultSettings()); !end.OK {
		t.Fatalf("%+v", end)
	}
	var who []string
	for _, x := range f.turns {
		who = append(who, x.Agent+map[bool]string{true: "+", false: ""}[x.Write])
		if x.Extras {
			t.Error("connectors are on")
		}
	}
	if !slices.Equal(who, []string{"claude+", "codex", "claude+", "codex"}) {
		t.Error(who)
	}
	if !strings.Contains(f.turns[1].Prompt, "You are ChatGPT") || strings.Contains(f.turns[3].Prompt, "You are ChatGPT") {
		t.Error("the reviewer must be introduced exactly once")
	}
}

func TestRulesOncePerConversation(t *testing.T) {
	f := &fake{}
	s := defaultSettings()
	s.Dir = t.TempDir()
	lost := false
	run := f.builds(s.Dir)
	e := withStores(t, func(ctx context.Context, x Turn, sink Sink) (Result, error) {
		if lost && x.Session != "" {
			return Result{}, errGone
		}
		return run(ctx, x, sink)
	})
	e.chats = &chatStore{filepath.Join(t.TempDir(), "chats")}
	build := func(e *Engine, name string, full bool) {
		t.Helper()
		from := len(f.turns)
		f.replies = append(slices.Clone(f.replies), "built", "VERDICT: APPROVED")
		if end := runToEnd(t, e, s); !end.OK || len(f.turns) != from+2 {
			t.Fatalf("%s: %+v after %d turns", name, end, len(f.turns)-from)
		}
		for _, x := range f.turns[from:] {
			if p := x.Prompt; strings.Count(p, "You are "+displayName(x.Agent)) != map[bool]int{true: 1}[full] || strings.Contains(p, reminder) == full {
				t.Errorf("%s: %s got\n%s", name, x.Agent, p)
			}
		}
	}
	build(e, "first", true)
	build(e, "second", false)
	s.PlanFirst = true
	from := len(f.turns)
	f.replies = append(slices.Clone(f.replies), "the plan", "good", "built", "VERDICT: APPROVED")
	runToEnd(t, e, s)
	for i, want := range []bool{true, true, false, false} { // once in a run is enough
		if got := strings.Contains(f.turns[from+i].Prompt, reminder); got != want {
			t.Errorf("step %d of a build with a plan: %v", i+1, got)
		}
	}
	s.PlanFirst = false
	lost = true
	build(e, "after the tools lost it", true)
	lost = false
	id := e.currentChat()
	e = restart(t, e, run)
	if _, err := e.OpenChat(id); err != nil {
		t.Fatal(err)
	}
	build(e, "opened again", true) // a newer version may have other rules
	build(e, "and then", false)
}

func TestLeanArgs(t *testing.T) {
	has := func(x Turn, want string) bool {
		args := claudeArgs(x)
		if x.Agent == Codex {
			args = codexConfig(x, false)
		}
		return strings.Contains(strings.Join(args, " ")+" ", want+" ")
	}
	for _, x := range []struct {
		t    Turn
		want string
		has  bool
	}{
		{Turn{Agent: Claude}, "--tools=Read,Grep,Glob", true},
		{Turn{Agent: Claude}, "--strict-mcp-config --disable-slash-commands", true},
		{Turn{Agent: Claude, Extras: true}, "--strict-mcp-config", false},
		{Turn{Agent: Claude, Extras: true}, "--tools=Read,Grep,Glob", true}, // still read-only
		{Turn{Agent: Claude, Write: true}, "--tools=Read,Grep,Glob,Edit,Write", true},
		{Turn{Agent: Claude, Write: true, AllowCommands: true}, "--tools=Read,Grep,Glob,Edit,Write,Bash,PowerShell", true},
		{Turn{Agent: Claude, Write: true, Extras: true}, "--disallowedTools=AskUserQuestion", true},
		{Turn{Agent: Codex}, "features.plugins=false", true},
		{Turn{Agent: Codex}, "features.multi_agent=false", true},
		{Turn{Agent: Codex, Extras: true}, "features.plugins=false", false},
	} {
		if has(x.t, x.want) != x.has {
			t.Errorf("%+v: %q", x.t, x.want)
		}
	}
}

func TestLimitReplies(t *testing.T) {
	l, done := claudeLimit([]byte(`{"type":"control_response","response":{"request_id":"2","response":{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":33,"utilization_precise":33.4,"resets_at":"2026-12-24T18:00:00Z"}}}}}`))
	if !done || l == nil || l.Percent != 33.4 || l.Resets != 1798135200 {
		t.Errorf("%+v %v", l, done)
	}
	if l, done := claudeLimit([]byte(`{"type":"control_response","response":{"request_id":"2","response":{"rate_limits":null}}}`)); !done || l != nil {
		t.Error("no limit, as with an API key")
	}
	if _, done := claudeLimit([]byte(`{"type":"control_response","response":{"request_id":"1","response":{}}}`)); done {
		t.Error("took the wrong answer")
	}
	l, done = codexLimit([]byte(`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":12,"windowDurationMins":300,"resetsAt":5},"secondary":{"usedPercent":50,"windowDurationMins":10080}}}}`))
	if !done || l == nil || *l != (Limit{12, 5}) {
		t.Errorf("%+v", l)
	}
	got := ""
	p := claudeParser{sink: func(k, s string) { got += k + s }}
	p.line([]byte(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":7}}}}`))
	if got != `limit{"percent":50,"resets":7}` {
		t.Error(got)
	}
}

func TestMeter(t *testing.T) {
	m := newMeter()
	for _, l := range []Limit{{40.4, 100}, {40, 100}, {55.4, 100}, {3, 90000}} {
		m.add(Claude, l)
	}
	if u := m.used[Claude]; u < 17.9 || u > 18.1 { // 15 before the reset, 3 after
		t.Error(u)
	}
	if !m.over(Claude, 15) || m.over(Claude, 20) || m.over(Claude, 0) || m.over(Codex, 1) {
		t.Error("wrong pause")
	}
}

func pausing(t *testing.T) (*Engine, *fake) {
	f := &fake{replies: []string{"built", "Fix it.\nVERDICT: CHANGES NEEDED", "fixed", "VERDICT: APPROVED"}}
	e := newEngine(f.run)
	used := map[string]float64{}
	e.limit = func(_ context.Context, a string) *Limit {
		used[a] += map[string]float64{Claude: 25, Codex: 1}[a]
		return &Limit{Percent: used[a]}
	}
	if err := e.Start(defaultSettings(), "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	if ask := waitFor(t, e, "ask"); !ask.Pause || !strings.Contains(ask.Text, "about 25% of Claude's") {
		t.Fatalf("%+v", ask)
	}
	return e, f
}

func TestPauseAtLimit(t *testing.T) {
	e, f := pausing(t)
	e.Say("Stop here", Attached{})
	if end := finish(t, e); !end.OK || !strings.Contains(end.Text, "usage pause") || !strings.Contains(end.Text, "about 25% of Claude's") || len(f.turns) != 2 {
		t.Errorf("%+v, %d turns", end, len(f.turns))
	}
	e, f = pausing(t)
	e.Say("Keep going", Attached{})
	if end := finish(t, e); !strings.Contains(end.Text, "approved") || len(f.turns) != 4 {
		t.Errorf("%+v, %d turns", end, len(f.turns))
	}
	e, f = pausing(t)
	e.Say("only fix the title", Attached{})
	if finish(t, e); !strings.Contains(f.turns[2].Prompt, "only fix the title") {
		t.Error("a typed answer was lost")
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"a.pdf": "a.pdf", "../../x.txt": "x.txt", `C:\a\b.csv`: "b.csv", "..": "file", "": "file", "a?b*.txt": "a_b_.txt",
		"CON": "_CON", "nul.txt": "_nul.txt", "COM1 .x": "_COM1 .x", "x.txt. .": "x.txt", "a\nb\u202e.txt": "ab.txt", "Ärende 1.docx": "Ärende 1.docx",
		strings.Repeat("å", 300) + ".docx": strings.Repeat("å", 95) + ".docx",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("%q gave %q, want %q", in, got, want)
		}
	}
}

func office(t *testing.T, parts ...string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i < len(parts); i += 2 {
		w, _ := z.Create(parts[i])
		w.Write([]byte(parts[i+1]))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestOfficeText(t *testing.T) {
	doc := office(t, "word/document.xml", `<w:document xmlns:w="w"><w:p><w:r><w:t>Hello</w:t></w:r><w:r><w:tab/><w:t> you &amp; me</w:t></w:r></w:p><w:p><w:r><w:t>Two</w:t></w:r></w:p></w:document>`)
	if got := officeText("a.DOCX", doc); got != "Hello\t you & me\nTwo\n" {
		t.Errorf("%q", got)
	}
	deck := office(t, "ppt/slides/slide10.xml", `<a xmlns:a="a"><a:p><a:t>Ten</a:t></a:p></a>`, "ppt/slides/slide2.xml", `<a xmlns:a="a"><a:p><a:t>Two</a:t></a:p></a>`)
	if got := officeText("a.pptx", deck); got != "--- Slide 2 ---\nTwo\n--- Slide 10 ---\nTen\n" {
		t.Errorf("%q", got)
	}
	sheet := office(t, "xl/worksheets/sheet1.xml", `<worksheet><sheetData><row><c r="A1" t="s"><v>1</v></c><c r="C1"><f>1+1</f><v>2</v></c></row><row><c r="B2" t="inlineStr"><is><t>x
y</t></is></c><c r="ZZZZZZZZZZZZ9"><v>7</v></c></row></sheetData></worksheet>`, "xl/sharedStrings.xml", `<sst><si><t>no</t></si><si><r><t>na</t></r><r><t>me</t></r></si></sst>`)
	if got := officeText("a.xlsx", sheet); !strings.HasSuffix(got, "---\nname\t\t2\n\tx y\t7\n") && !strings.HasSuffix(got, "---\nname\t\t2\n\tx y7\n") {
		t.Errorf("%q", got)
	}
	if officeText("a.docx", []byte("junk")) != "" || officeText("a.txt", doc) != "" {
		t.Error("made up some text")
	}
	bomb := office(t, "word/document.xml", `<w><t>`+strings.Repeat("a", 30<<20)+`</t></w>`)
	if got := officeText("a.docx", bomb); len(got) > maxOfficeText+200 {
		t.Error(len(got))
	}
}

func TestFilesReachTheProject(t *testing.T) {
	f := &fake{replies: []string{"built", "VERDICT: APPROVED"}}
	s := defaultSettings()
	s.Dir = t.TempDir()
	e := withStores(t, f.builds(s.Dir))
	os.Mkdir(filepath.Join(s.Dir, "attachments"), 0o755)
	os.WriteFile(filepath.Join(s.Dir, "attachments", "data.csv"), []byte("already mine"), 0o644)
	add := func(name, data string) string {
		id, _, err := e.pictures.uploads.add(name, strings.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ids := []string{add("../data.csv", "1,2"), add("song.mp3", "sound")}
	if err := e.Start(s, "use these", Attached{Files: []string{"nope"}}); err == nil {
		t.Fatal("took an unknown id")
	}
	for range 2 { // sending the same files again makes no more copies
		f.turns, f.replies = nil, []string{"built", "VERDICT: APPROVED"}
		if err := e.Start(s, "use these", Attached{Files: ids}); err != nil {
			t.Fatal(err)
		}
		finish(t, e)
	}
	if len(f.turns) != 2 {
		t.Errorf("%d turns", len(f.turns))
	}
	for _, x := range f.turns {
		if !strings.Contains(x.Prompt, "- attachments/data (2).csv\n- attachments/song.mp3") {
			t.Errorf("%s was not told: %s", x.Agent, x.Prompt)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(s.Dir, "attachments"))
	mine, _ := os.ReadFile(filepath.Join(s.Dir, "attachments", "data.csv"))
	if len(entries) != 3 || string(mine) != "already mine" {
		t.Errorf("%v %q", entries, mine)
	}
}

// A file sent in the middle of a step is the user's, so undo leaves it.
func TestUndoKeepsFilesSentDuringAStep(t *testing.T) {
	var e *Engine
	dir := t.TempDir()
	e = withStores(t, func(ctx context.Context, x Turn, sink Sink) (Result, error) {
		if !x.Write {
			return Result{Text: "VERDICT: APPROVED"}, nil
		}
		if _, err := os.Stat(filepath.Join(dir, "page.html")); err != nil {
			os.WriteFile(filepath.Join(dir, "page.html"), []byte("x"), 0o644)
			id, _, _ := e.pictures.uploads.add("late.txt", strings.NewReader("late"))
			if err := e.Say("", Attached{Files: []string{id}}); err != nil {
				t.Error(err)
			}
		}
		return Result{Text: "done"}, nil
	})
	s := defaultSettings()
	s.Dir = dir
	if err := e.Start(s, "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	finish(t, e)
	pl, err := e.UndoPlan(context.Background(), dir)
	if err != nil || len(pl.Changes) != 1 || pl.Changes[0].Path != "page.html" {
		t.Fatalf("%+v %v", pl, err)
	}
	if err := e.Undo(dir, pl.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "attachments", "late.txt")); string(b) != "late" {
		t.Error("undo took the user's file")
	}
}
