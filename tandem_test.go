package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fake struct {
	turns   []Turn
	replies []string
}

func (f *fake) run(_ context.Context, t Turn, sink Sink) (Result, error) {
	f.turns = append(f.turns, t)
	text := "ok"
	if n := len(f.turns) - 1; n < len(f.replies) {
		text = f.replies[n]
	}
	return Result{Text: text, Session: t.Agent + "-session"}, nil
}

func runToEnd(t *testing.T, e *Engine, s Settings) Event {
	t.Helper()
	if err := e.Start(s, "make a thing", Attached{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.finished:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not finish")
	}
	all := e.since(0)
	return all[len(all)-1]
}

func TestBuildFixesUntilApproved(t *testing.T) {
	f := &fake{replies: []string{"plan", "fine", "built", "bug in a.go\nVERDICT: CHANGES NEEDED", "fixed", "good\n**VERDICT: APPROVED**"}}
	end := runToEnd(t, newEngine(f.run), planned())
	if !end.OK || end.Text != "ChatGPT approved Claude's work." {
		t.Fatalf("unexpected end: %+v", end)
	}
	wantAgents := []string{Claude, Codex, Claude, Codex, Claude, Codex}
	wantWrite := []bool{false, false, true, false, true, false}
	for i, turn := range f.turns {
		if turn.Agent != wantAgents[i] || turn.Write != wantWrite[i] {
			t.Errorf("turn %d: agent %s write %v", i, turn.Agent, turn.Write)
		}
	}
	if !strings.Contains(f.turns[4].Prompt, "bug in a.go") {
		t.Error("the fix turn did not get the review")
	}
	if f.turns[2].Session != "claude-session" {
		t.Error("session was not resumed")
	}
}

func TestBuildStopsAtReviewLimit(t *testing.T) {
	f := &fake{}
	s := planned()
	s.Rounds = 2
	end := runToEnd(t, newEngine(f.run), s)
	if len(f.turns) != 6 || !strings.Contains(end.Text, "Review limit reached") {
		t.Fatalf("%d turns, end %q", len(f.turns), end.Text)
	}
}

func TestDiscussNeverWrites(t *testing.T) {
	f := &fake{}
	s := planned()
	s.Mode, s.Lead, s.Rounds = "discuss", Codex, 2
	runToEnd(t, newEngine(f.run), s)
	if len(f.turns) != 5 || f.turns[0].Agent != Codex || f.turns[4].Agent != Codex {
		t.Fatalf("unexpected turns: %+v", f.turns)
	}
	for _, turn := range f.turns {
		if turn.Write {
			t.Error("discussion turn could write")
		}
	}
}

func TestStopEndsRun(t *testing.T) {
	e := newEngine(func(ctx context.Context, _ Turn, _ Sink) (Result, error) {
		<-ctx.Done()
		return Result{}, ctx.Err()
	})
	if err := e.Start(planned(), "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	if e.Start(planned(), "y", Attached{}) != errBusy {
		t.Error("a second run was allowed")
	}
	e.Stop()
	all := e.since(0)
	if last := all[len(all)-1]; last.OK || !strings.HasPrefix(last.Text, "Stopped") {
		t.Errorf("unexpected end: %+v", last)
	}
}

func TestApproved(t *testing.T) {
	for text, want := range map[string]bool{
		"VERDICT: APPROVED": true, "x\n`verdict: approved`\n": true,
		"VERDICT: CHANGES NEEDED": false, "VERDICT: NOT APPROVED": false, "": false,
		"VERDICT: APPROVED\nexcept one thing": false,
	} {
		if approved(text) != want {
			t.Errorf("approved(%q) != %v", text, want)
		}
	}
}

func TestArgs(t *testing.T) {
	ro := buildArgs(Turn{Agent: Claude, AllowCommands: true}, false)
	if !slices.Contains(ro, "--tools=Read,Grep,Glob") || strings.Contains(strings.Join(ro, " "), "Bash") {
		t.Errorf("read-only Claude turn has extra tools: %v", ro)
	}
	if strings.Contains(strings.Join(buildArgs(Turn{Agent: Claude, Write: true}, false), " "), "Bash") {
		t.Error("commands allowed without opting in")
	}
	got := strings.Join(buildArgs(Turn{Agent: Codex, Write: true, Effort: "high", Session: "abc"}, false), " ")
	if got != "exec --json --skip-git-repo-check --sandbox workspace-write -c features.apps=false -c features.plugins=false -c model_auto_compact_token_limit=120000 -c model_reasoning_effort=high resume abc -" {
		t.Error(got)
	}
}

func TestEffort(t *testing.T) {
	if got := strings.Join(buildArgs(Turn{Agent: Claude, Effort: "max"}, false), " "); !strings.HasSuffix(got, "--effort max") {
		t.Error(got)
	}
	s := defaultSettings()
	s.ClaudeEffort, s.CodexEffort = "max", "ultra"
	if err := s.validate(); err != nil {
		t.Error(err)
	}
	s.CodexEffort = "high -c x=y"
	if s.validate() == nil {
		t.Error("bad effort accepted")
	}
}

func TestModelNameCannotBeFlagOrShell(t *testing.T) {
	for _, m := range []string{"--dangerously-x", "a b", "a&calc", `a"`, "%PATH%"} {
		s := defaultSettings()
		s.ClaudeModel = m
		if s.validate() == nil {
			t.Errorf("%q accepted", m)
		}
	}
}

func parse(agent, in string) (parser, []string) {
	var seen []string
	p := parser{agent: agent, sink: func(k, s string) { seen = append(seen, k+":"+s) }}
	p.read(strings.NewReader(in))
	return p, seen
}

func TestParseClaude(t *testing.T) {
	p, seen := parse(Claude, `{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"hi"},{"type":"tool_use","name":"Edit","input":{"file_path":"a.go"}}]}}
{"type":"result","is_error":false,"result":"done","session_id":"s1","permission_denials":[{"tool_name":"Bash"}]}`)
	if !p.done || p.failure != "" || p.res.Text != "done" || p.res.Session != "s1" || !slices.Equal(p.res.Files, []string{"a.go"}) {
		t.Errorf("%+v", p)
	}
	if !slices.Equal(seen, []string{"text:hi", "tool:Edit  a.go", "tool:Not allowed: Bash"}) {
		t.Error(seen)
	}
}

func TestParseCodex(t *testing.T) {
	p, _ := parse(Codex, `{"type":"thread.started","thread_id":"t1"}
{"type":"error","message":"reconnecting"}
{"type":"item.completed","item":{"id":"1","type":"file_change","status":"completed","changes":[{"path":"b.go","kind":"add"}]}}
{"type":"item.completed","item":{"id":"2","type":"agent_message","text":"done"}}
{"type":"turn.completed","usage":{}}`)
	if !p.done || p.failure != "" || p.res.Text != "done" || p.res.Session != "t1" || !slices.Equal(p.res.Files, []string{"b.go"}) {
		t.Errorf("%+v", p)
	}
	p, _ = parse(Codex, `{"type":"turn.failed","error":{"message":"no quota"}}`)
	if p.failure != "no quota" {
		t.Error(p.failure)
	}
}

func TestAPINeedsToken(t *testing.T) {
	s := newServer(newEngine((&fake{}).run), filepath.Join(t.TempDir(), "s.json"))
	for token, want := range map[string]int{"": 403, "wrong": 403, s.token: 200} {
		r := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
		r.Header.Set("X-Token", token)
		w := httptest.NewRecorder()
		s.handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("token %q: %d", token, w.Code)
		}
	}
}
