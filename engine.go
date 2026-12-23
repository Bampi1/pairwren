package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Settings are what the user picks in the sidebar. They are saved between runs.
type Settings struct {
	Dir            string `json:"dir"`
	Mode           string `json:"mode"` // "build" or "discuss"
	Lead           string `json:"lead"`
	Rounds         int    `json:"rounds"`
	ClaudeModel    string `json:"claudeModel"`
	CodexModel     string `json:"codexModel"`
	ClaudeEffort   string `json:"claudeEffort"`
	CodexEffort    string `json:"codexEffort"`
	ClaudeCommands bool   `json:"claudeCommands"`
}

func defaultSettings() Settings {
	return Settings{Mode: "build", Lead: Claude, Rounds: 3}
}

// The first character may not be "-", so a model name can never act as a flag.
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,99}$`)

// efforts are the levels Tandem offers when a model reports them. Codex also has
// "persistent", which keeps working by itself and does not suit taking turns.
var efforts = []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

func (s Settings) validate() error {
	if s.Mode != "build" && s.Mode != "discuss" {
		return errors.New("unknown mode")
	}
	if s.Lead != Claude && s.Lead != Codex {
		return errors.New("unknown lead")
	}
	if s.Rounds < 1 || s.Rounds > 10 {
		return errors.New("rounds must be between 1 and 10")
	}
	for _, m := range []string{s.ClaudeModel, s.CodexModel} {
		if m != "" && !modelName.MatchString(m) {
			return fmt.Errorf("%q is not a valid model name", m)
		}
	}
	for _, e := range []string{s.ClaudeEffort, s.CodexEffort} {
		if e != "" && !slices.Contains(efforts, e) {
			return fmt.Errorf("%q is not a known effort level", e)
		}
	}
	return nil
}

// Event is one line of the transcript the window shows.
type Event struct {
	Seq   int    `json:"seq"`
	At    int64  `json:"at"`   // milliseconds since 1970
	Type  string `json:"type"` // user, step, text, tool, ask, answer, note, stepEnd, runEnd, clear
	Agent string `json:"agent,omitempty"`
	Text  string `json:"text,omitempty"`
	OK    bool   `json:"ok,omitempty"`

	// For "ask": who is asked ("user" or an agent) and the suggested answers.
	To      string   `json:"to,omitempty"`
	Options []string `json:"options,omitempty"`
}

// Engine passes work between the two agents and remembers their sessions, so
// follow-up messages continue the same conversation.
type Engine struct {
	run Runner

	mu       sync.Mutex
	seq      int
	history  []Event
	subs     map[chan struct{}]bool
	cancel   context.CancelFunc
	finished chan struct{}
	sessions map[string]string
	dir      string
	notes    map[string][]string // what each agent has not been told yet
	answer   chan string         // set while an agent waits for the user

	attention func() // called when an agent needs the user
}

func newEngine(r Runner) *Engine {
	return &Engine{run: r, subs: map[chan struct{}]bool{}, sessions: map[string]string{}, notes: map[string][]string{}, attention: func() {}}
}

func (e *Engine) emit(ev Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.emitLocked(ev)
}

func (e *Engine) emitLocked(ev Event) {
	e.seq++
	ev.Seq, ev.At = e.seq, time.Now().UnixMilli()
	e.history = append(e.history, ev)
	for c := range e.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) since(seq int) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Event
	for _, ev := range e.history {
		if ev.Seq > seq {
			out = append(out, ev)
		}
	}
	return out
}

func (e *Engine) subscribe() (chan struct{}, func()) {
	c := make(chan struct{}, 1)
	e.mu.Lock()
	e.subs[c] = true
	e.mu.Unlock()
	return c, func() { e.mu.Lock(); delete(e.subs, c); e.mu.Unlock() }
}

var errBusy = errors.New("a run is already in progress")

// Start begins a run in the background.
func (e *Engine) Start(s Settings, task string) error {
	if err := s.validate(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		return errBusy
	}
	if e.dir != s.Dir { // sessions belong to a folder
		e.sessions = map[string]string{}
		e.dir = s.Dir
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.notes = map[string][]string{}
	done := make(chan struct{})
	e.finished = done
	e.emitLocked(Event{Type: "user", Text: task})
	go func() {
		defer close(done)
		defer cancel()
		msg, err := e.workflow(ctx, s, task)
		switch {
		case ctx.Err() != nil:
			msg = "Stopped. Any file changes made so far are still in the folder."
		case err != nil:
			msg = err.Error()
		}
		e.mu.Lock()
		e.cancel = nil
		e.emitLocked(Event{Type: "runEnd", Text: msg, OK: err == nil})
		e.mu.Unlock()
	}()
	return nil
}

// Say passes on a message the user sends during a run. If an agent is waiting
// for an answer, this is the answer. Otherwise both agents get it at the start
// of their next step.
func (e *Engine) Say(text string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel == nil {
		return errors.New("The run has already finished. Send it again to start a new one.")
	}
	if e.answer != nil {
		e.answer <- text // has room for one, and is cleared here
		e.answer = nil
		e.emitLocked(Event{Type: "answer", Text: text})
		return nil
	}
	for _, a := range []string{Claude, Codex} {
		e.notes[a] = append(e.notes[a], "The user says: "+text)
	}
	e.emitLocked(Event{Type: "note", Text: text})
	return nil
}

func (e *Engine) tell(agent, note string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.notes[agent] = append(e.notes[agent], note)
}

func (e *Engine) hasNotes(agent string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.notes[agent]) > 0
}

// takeNotes returns what the agent has not seen yet, ready to put before a prompt.
func (e *Engine) takeNotes(agent string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	notes := e.notes[agent]
	delete(e.notes, agent)
	if len(notes) == 0 {
		return ""
	}
	return "Since your last step:" + quote("News", strings.Join(notes, "\n\n"))
}

// askUser shows a question and waits, however long it takes, for the answer.
func (e *Engine) askUser(ctx context.Context, agent string, q question) (string, error) {
	c := make(chan string, 1)
	e.mu.Lock()
	e.answer = c
	e.emitLocked(Event{Type: "ask", Agent: agent, To: "user", Text: q.text, Options: q.options})
	e.mu.Unlock()
	e.attention()
	select {
	case a := <-c:
		return a, nil
	case <-ctx.Done():
		e.mu.Lock()
		e.answer = nil
		e.mu.Unlock()
		return "", ctx.Err()
	}
}

// Stop cancels the current run and waits for its processes to end.
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel, done := e.cancel, e.finished
	e.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// Reset forgets the conversation. It does not touch the project's files.
func (e *Engine) Reset() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil {
		return errBusy
	}
	e.sessions = map[string]string{}
	e.history = nil
	e.emitLocked(Event{Type: "clear"})
	return nil
}

// maxQuestions limits how often one step can stop to ask.
const maxQuestions = 3

// turn runs one step of the workflow. If the agent ends with a question, turn
// gets it answered and lets the agent carry on, so callers only see the result.
func (e *Engine) turn(ctx context.Context, s Settings, agent, title, prompt string, write bool) (Result, error) {
	var files []string
	for asked := 0; ; asked++ {
		res, q, err := e.step(ctx, s, agent, title, prompt, write)
		files = merge(files, res.Files)
		res.Files = files
		if err != nil || q == nil || asked > maxQuestions {
			return res, err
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
			if err != nil {
				return res, err
			}
			answer = reply.Text
		}
		prompt = from + " answered your question:" + quote("Answer", answer) +
			"Now carry on with the step you were on and finish it, under the same rules as before."
	}
}

// step is a single run of one agent. It returns the question the agent ended
// with, if any.
func (e *Engine) step(ctx context.Context, s Settings, agent, title, prompt string, write bool) (Result, *question, error) {
	e.emit(Event{Type: "step", Agent: agent, Text: title})
	t := Turn{Agent: agent, Dir: s.Dir, Prompt: e.takeNotes(agent) + prompt, Write: write, AllowCommands: s.ClaudeCommands, Model: s.ClaudeModel, Effort: s.ClaudeEffort}
	if agent == Codex {
		t.Model, t.Effort = s.CodexModel, s.CodexEffort
	}
	e.mu.Lock()
	t.Session = e.sessions[agent]
	e.mu.Unlock()
	res, err := e.run(ctx, t, func(kind, text string) {
		if kind == "text" {
			text, _ = splitQuestion(text) // the question gets its own card
			if text == "" {
				return
			}
		}
		e.emit(Event{Type: kind, Agent: agent, Text: text})
	})
	if res.Session != "" {
		e.mu.Lock()
		e.sessions[agent] = res.Session
		e.mu.Unlock()
	}
	e.emit(Event{Type: "stepEnd", Agent: agent, OK: err == nil})
	if err != nil {
		return res, nil, fmt.Errorf("%s could not finish: %w", displayName(agent), err)
	}
	var q *question
	res.Text, q = splitQuestion(res.Text)
	return res, q, nil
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
)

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

func (e *Engine) workflow(ctx context.Context, s Settings, task string) (string, error) {
	if s.Mode == "discuss" {
		return e.discuss(ctx, s, task)
	}
	return e.build(ctx, s, task)
}

func intro(self string) string {
	return fmt.Sprintf("You are %s, working with %s, another AI model, on the project in the current folder. "+
		"A program called Tandem passes messages between you. Judge your partner's points on their merits: "+
		"agree when they are right and say why when they are not. Keep messages short and specific. "+
		"Nobody can approve commands while you work.\n\n"+
		"You can ask one question at a time, of the user or of %s. Ask when the answer would change what you do and the request and the project do not settle it, "+
		"such as a choice of look, scope or behaviour that belongs to the user. Do not ask for permission to go on. "+
		"To ask, stop working and end your message with one of these, and nothing after it:\n"+
		"ASK USER: your question\n- a suggested answer\n- another suggested answer\n"+
		"or\nASK PARTNER: your question\n"+
		"Suggested answers are optional, short, and at most four. You will get the answer and then carry on. "+
		"The user may also send messages while you work. Follow them, as they come from the person you both work for.\n\n",
		displayName(self), displayName(other(self)), displayName(other(self)))
}

func quote(label, text string) string {
	return fmt.Sprintf("\n\n--- %s ---\n%s\n--- end ---\n\n", label, strings.TrimSpace(text))
}

func (e *Engine) build(ctx context.Context, s Settings, task string) (string, error) {
	lead, partner := s.Lead, other(s.Lead)
	leadName, partnerName := displayName(lead), displayName(partner)
	request := quote("The user's request", task)

	plan, err := e.turn(ctx, s, lead, "Plan", intro(lead)+"You lead this task."+request+
		"Look at the project and write a short plan. Do not change any files yet.", false)
	if err != nil {
		return "", err
	}
	critique, err := e.turn(ctx, s, partner, "Check the plan", intro(partner)+leadName+" leads this task and you review it."+request+
		"Here is the plan:"+quote(leadName+"'s plan", plan.Text)+
		"Look at the project and say what is wrong, risky or missing in the plan. If it is good, say so in one line. Do not change any files.", false)
	if err != nil {
		return "", err
	}
	work, err := e.turn(ctx, s, lead, "Build", partnerName+" reviewed your plan:"+quote(partnerName+"'s review", critique.Text)+
		"Now do the work in the project folder, taking on the points you agree with. "+
		"Finish by saying what you changed, what you tested, and what you could not test.", true)
	if err != nil {
		return "", err
	}
	files := work.Files
	limit := s.Rounds
	for round := 1; ; round++ {
		changed := "No file edits were recorded, so check the project itself."
		if len(files) > 0 {
			changed = "Files edited so far:\n- " + strings.Join(files, "\n- ")
		}
		review, err := e.turn(ctx, s, partner, fmt.Sprintf("Review %d of %d", round, limit),
			leadName+" has done this work:"+quote(leadName+"'s report", work.Text)+changed+
				"\n\nRead the actual files and check them against the user's request. Do not change any files. "+
				"List only problems worth fixing, with file names.\n\n"+
				"End with exactly one of these as the last line:\nVERDICT: APPROVED\nVERDICT: CHANGES NEEDED", false)
		if err != nil {
			return "", err
		}
		// A message from the user that the lead has not seen always gets handled,
		// even after an approval or at the limit.
		if e.hasNotes(lead) && (approved(review.Text) || round == limit) {
			limit = round + 1
		} else if approved(review.Text) {
			return partnerName + " approved " + leadName + "'s work.", nil
		} else if round == limit {
			return fmt.Sprintf("Review limit reached. %s's last review still has open points, so read it before you use the result. Send a message to keep going.", partnerName), nil
		}
		work, err = e.turn(ctx, s, lead, "Fix", partnerName+" reviewed your work:"+quote(partnerName+"'s review", review.Text)+
			"Fix the points you agree with. For any you disagree with, explain why. Finish by saying what you changed.", true)
		if err != nil {
			return "", err
		}
		files = merge(files, work.Files)
	}
}

func (e *Engine) discuss(ctx context.Context, s Settings, task string) (string, error) {
	lead, partner := s.Lead, other(s.Lead)
	request := quote("The user's request", task)
	rules := "This is a discussion: do not change any files."
	last, err := e.turn(ctx, s, lead, "Opening view", intro(lead)+rules+request+"Give your view.", false)
	if err != nil {
		return "", err
	}
	for round := 1; round <= s.Rounds; round++ {
		prompt := displayName(lead) + " says:" + quote(displayName(lead), last.Text) + "Reply: what do you agree with, what would you change, and why?"
		if round == 1 {
			prompt = intro(partner) + rules + request + prompt
		}
		if last, err = e.turn(ctx, s, partner, "Reply", prompt, false); err != nil {
			return "", err
		}
		title, ask := "Reply", "Reply to these points."
		if round == s.Rounds {
			title, ask = "Conclusion", "Write the conclusion for the user: the answer, what you both agree on, and any point still in dispute."
		}
		if last, err = e.turn(ctx, s, lead, title, displayName(partner)+" says:"+quote(displayName(partner), last.Text)+ask, false); err != nil {
			return "", err
		}
	}
	for e.hasNotes(lead) {
		if last, err = e.turn(ctx, s, lead, "Reply", "The user added something. Reply to it, taking the discussion into account.", false); err != nil {
			return "", err
		}
	}
	return "Discussion finished.", nil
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
