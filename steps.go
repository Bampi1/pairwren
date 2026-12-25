package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// maxQuestions limits how often one step can stop to ask.
const maxQuestions = 3

// workplace is where the agents work: the project, or in a race a copy for each.
type workplace struct {
	dir      string
	sessions map[string]string // guarded by the engine's lock

	race          bool
	before, after Tree // of the copy
}

type workplaceKey struct{}

func (e *Engine) workplace(ctx context.Context, s Settings) *workplace {
	if w, ok := ctx.Value(workplaceKey{}).(*workplace); ok {
		return w
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return &workplace{dir: s.Dir, sessions: e.sessions}
}

// turn runs one step of the workflow. If the agent ends with a question, turn
// gets it answered and lets the agent carry on, so callers only see the result.
func (e *Engine) turn(ctx context.Context, s Settings, agent, title, prompt string, write bool) (Result, error) {
	racing := e.workplace(ctx, s).race
	var files []string
	for asked := 0; ; asked++ {
		res, q, err := e.step(ctx, s, agent, title, prompt, write)
		files = merge(files, res.Files) // a turn can take several steps
		res.Files = files
		if err != nil || q == nil || asked > maxQuestions {
			return res, err
		}
		if racing {
			prompt, asked = "In a race there are no questions. Use your best judgment and finish the work.", maxQuestions
			continue
		}
		if asked == maxQuestions {
			prompt = "You have used all your questions for this step. Use your best judgment and finish it now, under the same rules as before."
			continue
		}
		title = "Continue"
		var from, answer string
		if q.toUser {
			from = "The user"
			if answer, err = e.askUser(ctx, agent, *q); err != nil {
				return res, err
			}
			e.tell(other(agent), displayName(agent)+" asked the user: "+q.text+"\nThe user answered: "+answer)
		} else {
			partner := other(agent)
			from = displayName(partner)
			e.emit(Event{Type: "ask", Agent: agent, To: partner, Text: q.text, Options: q.options})
			reply, _, err := e.step(ctx, s, partner, "Answer", displayName(agent)+" asks you, in the middle of its step:"+quote("Question", q.full())+
				"Answer briefly. Do not change any files, and do not ask anything back.", false)
			var out limitError
			switch {
			case errors.As(err, &out):
				reply.Text = displayName(partner) + " cannot answer, because it has reached its usage limit. Use your best judgment."
			case err != nil:
				return res, err
			}
			answer = reply.Text
		}
		prompt = from + " answered your question:" + quote("Answer", answer) +
			"Now carry on with the step you were on and finish it, under the same rules as before."
	}
}

type recorderKey struct{}

func recorderOf(ctx context.Context) *recorder {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	return r
}

// recordUndo keeps what undo needs around a step that may change files. If it
// cannot, the build goes on, and the user is told that there is no undo.
func (e *Engine) recordUndo(ctx context.Context, f func(*recorder, context.Context) error) {
	r := recorderOf(ctx)
	if r == nil {
		return
	}
	err := f(r, ctx)
	if err == nil {
		return
	}
	e.emit(Event{Type: "notice", Text: "You cannot undo this build, because " + whyNoCopy(err)})
}

func whyNoCopy(err error) string {
	if errors.Is(err, errTooBig) {
		return "the folder is over 1 GB or 20,000 files."
	}
	return "Pairwren could not save a copy of the folder (" + err.Error() + ")."
}

// step is a single run of one agent. It returns the question the agent ended
// with, if any.
func (e *Engine) step(ctx context.Context, s Settings, agent, title, prompt string, write bool) (Result, *question, error) {
	at := e.workplace(ctx, s)
	if !at.race { // a race asks before both begin
		if err := e.checkLimit(ctx, s, agent); err != nil {
			return Result{}, nil, err
		}
	}
	e.emit(Event{Type: "step", Agent: agent, Text: title, Racing: at.race})
	e.mu.Lock()
	first := e.meter.last[agent] == nil
	e.mu.Unlock()
	read := make(chan struct{})
	go func() { // where this run starts counting from
		defer close(read)
		if first && e.limit != nil {
			e.noteLimit(agent, e.limit(ctx, agent), true)
		}
	}()
	t := Turn{Extras: s.Extras && write, Agent: agent, Dir: at.dir, Pictures: e.takePictures(agent), Prompt: e.takeNotes(agent) + prompt, Write: write, AllowCommands: s.ClaudeCommands, Model: s.ClaudeModel, Effort: s.ClaudeEffort}
	if agent == Codex {
		t.Model, t.Effort = s.CodexModel, s.CodexEffort
	}
	t.Live = func(send func(message) bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if send == nil {
			delete(e.live, agent)
		} else {
			e.live[agent] = send
		}
	}
	t.Missed = func(m message) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.notes[agent] = append(e.notes[agent], m.text)
		e.unseen[agent] = append(e.unseen[agent], m.pictures...)
	}
	e.mu.Lock()
	t.Session = at.sessions[agent]
	e.mu.Unlock()
	if write && !at.race {
		e.recordUndo(ctx, (*recorder).before)
	}
	var showings []showing
	var ideas []string
	measured := false
	sink := func(kind, text string) {
		switch kind {
		case "limit", "usage":
			var l Limit
			if json.Unmarshal([]byte(text), &l) == nil {
				measured = measured || kind == "usage"
				if kind == "usage" {
					<-read // the start of the run comes first
				}
				e.noteLimit(agent, &l, kind == "usage")
			}
			return
		case "typing":
			var now Typing
			if json.Unmarshal([]byte(text), &now) == nil {
				now.Agent, now.File = agent, shorter(at.dir, now.File)
				now.Text = hideMarks(now.Text)
				e.mu.Lock()
				e.typing[agent] = &now
				e.wake()
				e.mu.Unlock()
			}
			return
		case "text":
			var more []showing
			text, more = splitShowings(text)
			showings = append(showings, more...)
			if t, next := splitIdeas(text); next != nil {
				text, ideas = t, next
			}
			text, _ = splitQuestion(text) // the question gets its own card
			if text == "" {
				return
			}
		case "tool":
			text = shorter(at.dir, text)
		}
		e.emit(Event{Type: kind, Agent: agent, Text: text, Racing: at.race})
	}
	res, err := e.run(ctx, t, sink)
	if errors.Is(err, errGone) && t.Session != "" {
		t.Session, t.Prompt = "", e.recap()+strings.Replace(t.Prompt, reminder, intro(agent), 1)
		res, err = e.run(ctx, t, sink)
	}
	if res.Session != "" {
		e.mu.Lock()
		at.sessions[agent] = res.Session
		if err == nil && strings.Contains(t.Prompt, intro(agent)) || t.Session != "" && t.Session == e.briefed[agent] {
			e.briefed[agent] = res.Session
		}
		e.keepState()
		e.mu.Unlock()
	}
	if write && !at.race {
		// Also after Stop, so that what was changed so far can be undone.
		late, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		e.recordUndo(late, (*recorder).after)
		cancel()
	} else if write {
		if err := e.rescan(ctx, s.Dir, at); err != nil && ctx.Err() == nil {
			return res, nil, err
		}
	}
	res.Text, _ = splitShowings(res.Text)
	res.Text, _ = splitIdeas(res.Text)
	res.Ideas = ideas
	res.Views = e.show(ctx, at, agent, showings)
	e.emit(Event{Type: "stepEnd", Agent: agent, OK: err == nil, Racing: at.race})
	if <-read; !measured && e.limit != nil && ctx.Err() == nil {
		e.noteLimit(agent, e.limit(ctx, agent), true)
	}
	if err != nil {
		return res, nil, fmt.Errorf("%s could not finish: %w", displayName(agent), err)
	}
	var q *question
	res.Text, q = splitQuestion(res.Text)
	return res, q, nil
}

// shorter leaves the project's own folder out of what is shown.
func shorter(dir, text string) string {
	for _, d := range []string{dir, filepath.ToSlash(dir)} {
		if d = strings.TrimRight(d, `/\`); d != "" {
			text = strings.NewReplacer(d+`\`, "", d+"/", "").Replace(text)
		}
	}
	return text
}

type question struct {
	toUser  bool
	text    string
	options []string
}

func (q question) full() string {
	if len(q.options) == 0 {
		return q.text
	}
	return q.text + "\n- " + strings.Join(q.options, "\n- ")
}

var (
	askLine    = regexp.MustCompile(`(?m)^[ \t*_>#]*ASK (USER|PARTNER):[ \t*_]*`)
	optionLine = regexp.MustCompile(`^\s*(?:[-*•]|\d+[.)])\s+(.+)$`)
	ideaLine   = regexp.MustCompile(`(?m)^[ \t*_>#-]*NEXT:[ \t*_]*(.*?)[ \t*_]*\r?$\n?`)
	markLine   = regexp.MustCompile(`(?m)^[ \t*_>#-]*(?:(?:SHOW|NEXT|VERDICT)\b.*\n?|ASK\b(?s:.*)|(?:SH|NE|VE|AS)[A-Z]*\z)`)
)

// hideMarks leaves out what is meant for Pairwren while a message is typed. It
// gets its own place once the message is complete.
func hideMarks(text string) string { return strings.TrimSpace(markLine.ReplaceAllString(text, "")) }

// splitIdeas takes the suggestions for what to do next out of a report.
func splitIdeas(text string) (string, []string) {
	var out []string
	for _, m := range ideaLine.FindAllStringSubmatch(text, -1) {
		if idea := strings.Trim(m[1], "`\"' "); idea != "" && len(idea) <= 200 && len(out) < 3 {
			out = append(out, idea)
		}
	}
	if out == nil {
		return text, nil
	}
	return strings.TrimSpace(ideaLine.ReplaceAllString(text, "")), out
}

// splitQuestion separates a message from the question at its end. Options are
// the list items below the question. Anything after them is dropped.
func splitQuestion(text string) (string, *question) {
	all := askLine.FindAllStringSubmatchIndex(text, -1)
	if all == nil {
		return text, nil
	}
	m := all[len(all)-1]
	q := &question{toUser: text[m[2]:m[3]] == "USER"}
	var lines []string
	for _, line := range strings.Split(text[m[1]:], "\n") {
		line = strings.TrimSpace(line)
		if o := optionLine.FindStringSubmatch(line); o != nil && len(lines) > 0 {
			if len(q.options) < 5 {
				q.options = append(q.options, strings.Trim(o[1], "*_ "))
			}
		} else if line != "" {
			if len(q.options) > 0 {
				break
			}
			lines = append(lines, line)
		}
	}
	q.text = strings.Trim(strings.Join(lines, "\n"), "* ")
	if q.text == "" {
		return text, nil
	}
	return strings.TrimSpace(text[:m[0]]), q
}

func quote(label, text string) string {
	return fmt.Sprintf("\n\n--- %s ---\n%s\n--- end ---\n\n", label, strings.TrimSpace(text))
}

// approved reads only the last non-empty line, so a review that merely
// mentions the word does not count. Anything unclear counts as not approved.
func approved(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	last := strings.ToUpper(strings.Trim(lines[len(lines)-1], " \t\r*_`#."))
	return last == "VERDICT: APPROVED"
}

func merge(a, b []string) []string {
	out := append([]string{}, a...)
next:
	for _, f := range b {
		for _, have := range out {
			if have == f {
				continue next
			}
		}
		out = append(out, f)
	}
	return out
}
