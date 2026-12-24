package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// waitFor returns the first event of a type, or fails.
func waitFor(t *testing.T, e *Engine, kind string) Event {
	t.Helper()
	for range 500 {
		for _, ev := range e.since(0) {
			if ev.Type == kind {
				return ev
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no %q event", kind)
	return Event{}
}

func finish(t *testing.T, e *Engine) Event {
	t.Helper()
	select {
	case <-e.finished:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not finish")
	}
	all := e.since(0)
	return all[len(all)-1]
}

func TestSplitQuestion(t *testing.T) {
	rest, q := splitQuestion("I looked around.\n\n**ASK USER:** Which colour?\n- Red\n- **Blue**\n\nThanks!")
	if rest != "I looked around." || q == nil || !q.toUser || q.text != "Which colour?" || !slices.Equal(q.options, []string{"Red", "Blue"}) {
		t.Errorf("%q %+v", rest, q)
	}
	_, q = splitQuestion("ASK PARTNER: Is this\nsafe?")
	if q == nil || q.toUser || q.text != "Is this\nsafe?" || q.options != nil {
		t.Errorf("%+v", q)
	}
	for _, plain := range []string{"I could ASK USER: but no", "ASK USER:", "no question"} {
		if rest, q := splitQuestion(plain); q != nil || rest != plain {
			t.Errorf("%q gave %+v", plain, q)
		}
	}
}

func TestQuestionToUser(t *testing.T) {
	f := &fake{replies: []string{"Looked.\nASK USER: Which colour?\n- Red\n- Blue", "plan", "fine", "built", "VERDICT: APPROVED"}}
	e := newEngine(f.run)
	flashed := false
	e.attention = func() { flashed = true }
	if err := e.Start(planned(), "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	ask := waitFor(t, e, "ask")
	if ask.Agent != Claude || ask.To != "user" || !slices.Equal(ask.Options, []string{"Red", "Blue"}) {
		t.Fatalf("%+v", ask)
	}
	if err := e.Say("Blue", Attached{}); err != nil {
		t.Fatal(err)
	}
	if end := finish(t, e); !end.OK || !flashed {
		t.Fatalf("%+v flashed=%v", end, flashed)
	}
	if len(f.turns) != 5 || f.turns[1].Agent != Claude || !strings.Contains(f.turns[1].Prompt, "Blue") || f.turns[1].Write {
		t.Errorf("the answer did not go back to the asker: %+v", f.turns[1])
	}
	if !strings.Contains(f.turns[2].Prompt, "The user answered: Blue") {
		t.Error("the partner was not told the answer")
	}
	if e.Say("late", Attached{}) == nil {
		t.Error("a message after the run was accepted")
	}
}

func TestQuestionToPartnerKeepsWriteAccess(t *testing.T) {
	f := &fake{replies: []string{"plan", "fine", "ASK PARTNER: Tabs or spaces?", "Tabs", "built", "VERDICT: APPROVED"}}
	runToEnd(t, newEngine(f.run), planned())
	if len(f.turns) != 6 {
		t.Fatalf("%d turns", len(f.turns))
	}
	if a := f.turns[3]; a.Agent != Codex || a.Write || !strings.Contains(a.Prompt, "Tabs or spaces?") {
		t.Errorf("%+v", a)
	}
	if b := f.turns[4]; b.Agent != Claude || !b.Write || !strings.Contains(b.Prompt, "Tabs") {
		t.Errorf("%+v", b)
	}
}

func TestQuestionsAreLimited(t *testing.T) {
	n := 0
	e := newEngine(func(_ context.Context, turn Turn, _ Sink) (Result, error) {
		if turn.Agent == Claude {
			n++
			return Result{Text: "ASK PARTNER: again?"}, nil
		}
		return Result{Text: "VERDICT: APPROVED"}, nil
	})
	if end := runToEnd(t, e, planned()); !end.OK {
		t.Fatal(end)
	}
	if want := 2 * (maxQuestions + 2); n != want { // the plan and the build
		t.Errorf("%d Claude turns, want %d", n, want)
	}
}

func TestStopWhileWaitingForAnswer(t *testing.T) {
	e := newEngine((&fake{replies: []string{"ASK USER: Which?"}}).run)
	if err := e.Start(planned(), "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, e, "ask")
	e.Stop()
	if end := finish(t, e); end.OK {
		t.Error("stopped run ended as OK")
	}
	if e.answer != nil {
		t.Error("still waiting after stop")
	}
}

// A message sent during the last review must not be lost to an approval.
func TestMessageDuringRunReachesBoth(t *testing.T) {
	var e *Engine
	f := &fake{replies: []string{"plan", "fine", "built", "VERDICT: APPROVED", "made it blue", "VERDICT: APPROVED"}}
	e = newEngine(func(ctx context.Context, turn Turn, sink Sink) (Result, error) {
		if len(f.turns) == 3 {
			if err := e.Say("make it blue", Attached{}); err != nil {
				t.Error(err)
			}
		}
		return f.run(ctx, turn, sink)
	})
	s := planned()
	s.Rounds = 1
	end := runToEnd(t, e, s)
	if len(f.turns) != 6 || end.Text != "ChatGPT approved Claude's work." {
		t.Fatalf("%d turns, %+v", len(f.turns), end)
	}
	for _, i := range []int{4, 5} {
		if strings.Count(f.turns[i].Prompt, "The user says: make it blue") != 1 {
			t.Errorf("turn %d was not told once", i)
		}
	}
}

func TestParseClaudeDetails(t *testing.T) {
	var d Details
	if parseClaudeDetails([]byte(`{"type":"system"}`), &d) {
		t.Error("took the wrong line")
	}
	ok := parseClaudeDetails([]byte(`{"type":"control_response","response":{"response":{"account":{"subscriptionType":"Claude Max"},"models":[
	{"value":"default","displayName":"Default (recommended)","description":"Opus","supportedEffortLevels":["low","high","new"]},{"value":"opus","displayName":"Opus 5"},{"value":"claude-old","displayName":"Old","overflow":true},{"value":"--bad"}]}}}`), &d)
	if !ok || d.Plan != "Max" || len(d.Models) != 3 || d.Models[0].ID != "" || !d.Models[2].Older ||
		!slices.Equal(d.Models[0].Efforts, []string{"low", "high"}) || d.Models[1].Efforts != nil {
		t.Errorf("%+v", d)
	}
}

func TestParseCodexDetails(t *testing.T) {
	var c codexReplies
	for i, line := range []string{
		`{"id":1,"result":{}}`,
		`{"method":"note","params":{}}`,
		`{"id":3,"result":{"data":[{"model":"gpt-a","displayName":"A","description":"best","isDefault":true},{"model":"gpt-b","displayName":"B","description":"fast","defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"xhigh"},{"reasoningEffort":"persistent"}]},{"model":"gpt-h","hidden":true}]}}`,
		`{"id":4,"result":{"config":{"model":"gpt-b","model_reasoning_effort":null}}}`,
		`{"id":2,"result":{"account":{"type":"chatgpt","planType":"plus","email":"x"}}}`,
	} {
		if done := c.add([]byte(line)); done != (i == 4) {
			t.Fatalf("line %d: done=%v", i, done)
		}
	}
	d := c.details()
	if d.Plan != "Plus" || len(d.Models) != 3 || d.Models[0].ID != "" || d.Models[0].Description != "B · fast" ||
		d.Models[0].DefaultEffort != "low" || !slices.Equal(d.Models[0].Efforts, []string{"low", "xhigh"}) {
		t.Errorf("%+v", d)
	}
	if codexPlan("chatgpt", "something_new") != "" {
		t.Error("guessed at an unknown plan")
	}
}

// Asks the real tools. Run with PAIRWREN_REAL_DETAILS=1 where they are installed.
func TestRealDetails(t *testing.T) {
	if os.Getenv("PAIRWREN_REAL_DETAILS") == "" {
		t.Skip("set PAIRWREN_REAL_DETAILS to run")
	}
	for _, agent := range []string{Claude, Codex} {
		path, err := findAgent(agent)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		d, err := agentDetails(context.Background(), agent, path)
		if err != nil || len(d.Models) < 2 || len(d.Models[0].Efforts) < 2 {
			t.Errorf("%s: %v %+v", agent, err, d)
		}
		t.Logf("%s in %v: plan %q, %d models, default %q, efforts %v", agent, time.Since(start).Round(time.Millisecond), d.Plan, len(d.Models), d.Models[0].Description, d.Models[0].Efforts)
	}
}
