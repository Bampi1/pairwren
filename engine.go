package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Settings are what the user picks in the sidebar. They are saved between runs.
type Settings struct {
	Dir            string `json:"dir"`
	Mode           string `json:"mode"` // "build" or "discuss"
	Lead           string `json:"lead"`
	Rounds         int    `json:"rounds"`
	ClaudeModel    string `json:"claudeModel"`
	CodexModel     string `json:"codexModel"`
	ClaudeCommands bool   `json:"claudeCommands"`
}

func defaultSettings() Settings {
	return Settings{Mode: "build", Lead: Claude, Rounds: 3}
}

// The first character may not be "-", so a model name can never act as a flag.
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,99}$`)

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
	return nil
}

// Event is one line of the transcript the window shows.
type Event struct {
	Seq   int    `json:"seq"`
	Type  string `json:"type"` // user, step, text, tool, stepEnd, runEnd, clear
	Agent string `json:"agent,omitempty"`
	Text  string `json:"text,omitempty"`
	OK    bool   `json:"ok,omitempty"`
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
}

func newEngine(r Runner) *Engine {
	return &Engine{run: r, subs: map[chan struct{}]bool{}, sessions: map[string]string{}}
}

func (e *Engine) emit(ev Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.emitLocked(ev)
}

func (e *Engine) emitLocked(ev Event) {
	e.seq++
	ev.Seq = e.seq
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

func (e *Engine) turn(ctx context.Context, s Settings, agent, title, prompt string, write bool) (Result, error) {
	e.emit(Event{Type: "step", Agent: agent, Text: title})
	t := Turn{Agent: agent, Dir: s.Dir, Prompt: prompt, Write: write, AllowCommands: s.ClaudeCommands, Model: s.ClaudeModel}
	if agent == Codex {
		t.Model = s.CodexModel
	}
	e.mu.Lock()
	t.Session = e.sessions[agent]
	e.mu.Unlock()
	res, err := e.run(ctx, t, func(kind, text string) {
		e.emit(Event{Type: kind, Agent: agent, Text: text})
	})
	if res.Session != "" {
		e.mu.Lock()
		e.sessions[agent] = res.Session
		e.mu.Unlock()
	}
	e.emit(Event{Type: "stepEnd", Agent: agent, OK: err == nil})
	if err != nil {
		return res, fmt.Errorf("%s could not finish: %w", displayName(agent), err)
	}
	return res, nil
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
		"Nobody can answer questions or approve commands while you work, so make sensible choices and say what you chose.\n\n",
		displayName(self), displayName(other(self)))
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
	for round := 1; ; round++ {
		changed := "No file edits were recorded, so check the project itself."
		if len(files) > 0 {
			changed = "Files edited so far:\n- " + strings.Join(files, "\n- ")
		}
		review, err := e.turn(ctx, s, partner, fmt.Sprintf("Review %d of %d", round, s.Rounds),
			leadName+" has done this work:"+quote(leadName+"'s report", work.Text)+changed+
				"\n\nRead the actual files and check them against the user's request. Do not change any files. "+
				"List only problems worth fixing, with file names.\n\n"+
				"End with exactly one of these as the last line:\nVERDICT: APPROVED\nVERDICT: CHANGES NEEDED", false)
		if err != nil {
			return "", err
		}
		if approved(review.Text) {
			return partnerName + " approved " + leadName + "'s work.", nil
		}
		if round == s.Rounds {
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
