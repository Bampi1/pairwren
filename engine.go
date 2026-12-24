package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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

	// These decide how much of the usage limits a run takes.
	PlanFirst bool `json:"planFirst"` // two more steps: a plan, and a check of it
	Extras    bool `json:"extras"`    // connectors, plugins and skills
	Pause     int  `json:"pause"`     // ask after this many percent of a 5-hour limit, 0 for never
}

func defaultSettings() Settings {
	return Settings{Mode: "build", Lead: Claude, Rounds: 2, Pause: 20}
}

// The first character may not be "-", so a model name can never act as a flag.
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,99}$`)

// efforts are the levels Pairwren offers when a model reports them. Codex also has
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
	if s.Pause < 0 || s.Pause > 100 {
		return errors.New("the pause must be between 0 and 100 percent")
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
	Type  string `json:"type"` // user, step, text, tool, picture, ask, answer, note, notice, limit, undo, stepEnd, runEnd, clear
	Agent string `json:"agent,omitempty"`
	Text  string `json:"text,omitempty"`
	OK    bool   `json:"ok,omitempty"`

	// For "ask": who is asked ("user" or an agent) and the suggested answers.
	To      string   `json:"to,omitempty"`
	Options []string `json:"options,omitempty"`

	Pictures []string `json:"pictures,omitempty"` // ids
	Files    []string `json:"files,omitempty"`    // paths in the project
	Limit    *Limit   `json:"limit,omitempty"`
	Pause    bool     `json:"pause,omitempty"` // for "ask": Pairwren asks, because of the limit
	Undo     bool     `json:"undo,omitempty"`  // for "runEnd": this build can be undone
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

	limit   func(context.Context, string) *Limit // nil when not known
	meter   *meter                               // of the current run
	arrived []string                             // files the user added during this run

	pictures *pictures
	unseen   map[string][]string // pictures each agent has not been sent yet
	undo     *undoStore          // nil turns undo off
	undoing  bool
	later    []string // news for both agents when the next run starts
}

func newEngine(r Runner) *Engine {
	return &Engine{run: r, unseen: map[string][]string{}, meter: newMeter(), subs: map[chan struct{}]bool{}, sessions: map[string]string{}, notes: map[string][]string{}, attention: func() {}}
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

var (
	errBusy    = errors.New("a run is already in progress")
	errNoStore = errors.New("You cannot add pictures or files, because Pairwren could not make a folder for them.")
	errPaused  = errors.New("Stopped at the usage pause. The work so far is in the folder. Send a message to go on.")
)

// Attached is what comes with a message, as ids that the stores gave out.
type Attached struct {
	Pictures []string `json:"pictures"`
	Files    []string `json:"files"`
}

func (a Attached) none() bool { return len(a.Pictures)+len(a.Files) == 0 }

// Start begins a run in the background.
func (e *Engine) Start(s Settings, task string, with Attached) error {
	if err := s.validate(); err != nil {
		return err
	}
	pics, err := e.pictureFiles(with.Pictures)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil || e.undoing {
		return errBusy
	}
	files, err := e.placeFiles(s.Dir, with.Files, func(string) {})
	if err != nil {
		return err
	}
	e.meter, e.arrived = newMeter(), nil
	if e.dir != s.Dir { // sessions belong to a folder
		e.sessions = map[string]string{}
		e.dir = s.Dir
		e.later = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.notes, e.unseen = map[string][]string{}, map[string][]string{}
	for _, a := range []string{Claude, Codex} {
		if len(e.later) > 0 && e.sessions[a] != "" {
			e.notes[a] = slices.Clone(e.later)
		}
		e.unseen[a] = slices.Clone(pics)
	}
	e.later = nil
	done := make(chan struct{})
	e.finished = done
	e.emitLocked(Event{Type: "user", Text: task, Pictures: with.Pictures, Files: files})
	go func() {
		defer close(done)
		defer cancel()
		r := &recorder{store: e.undo, c: Checkpoint{Dir: filepath.Clean(s.Dir)}, off: e.undo == nil, mine: e.arrivedFiles}
		msg, err := e.workflow(context.WithValue(ctx, recorderKey{}, r), s, withFiles(withPictures(task, len(pics)), files))
		if e.undo != nil {
			r.end()
		}
		switch {
		case ctx.Err() != nil:
			msg = "Stopped. Any file changes made so far are still in the folder."
			if r.saved {
				msg += " You can undo them."
			}
		case err != nil:
			msg = err.Error()
		}
		e.mu.Lock()
		if used := e.meter.summary(); used != "" {
			msg += "\n" + used
		}
		e.cancel = nil
		e.emitLocked(Event{Type: "runEnd", Text: msg, OK: err == nil || errors.Is(err, errPaused), Undo: r.saved})
		e.mu.Unlock()
	}()
	return nil
}

// Say passes on a message the user sends during a run. If an agent is waiting
// for an answer, this is the answer. Otherwise both agents get it at the start
// of their next step.
func (e *Engine) Say(text string, with Attached) error {
	pics, err := e.pictureFiles(with.Pictures)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel == nil {
		return errors.New("The run has already finished. Send it again to start a new one.")
	}
	files, err := e.placeFiles(e.dir, with.Files, func(p string) { e.arrived = append(e.arrived, p) })
	if err != nil {
		return err
	}
	for _, a := range []string{Claude, Codex} {
		e.unseen[a] = append(e.unseen[a], pics...)
	}
	told := withFiles(withPictures(text, len(pics)), files)
	if e.answer != nil {
		e.answer <- told // has room for one, and is cleared here
		e.answer = nil
		e.emitLocked(Event{Type: "answer", Text: text, Pictures: with.Pictures, Files: files})
		return nil
	}
	for _, a := range []string{Claude, Codex} {
		e.notes[a] = append(e.notes[a], "The user says: "+told)
	}
	e.emitLocked(Event{Type: "note", Text: text, Pictures: with.Pictures, Files: files})
	return nil
}

func (e *Engine) pictureFiles(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if e.pictures == nil {
		return nil, errNoStore
	}
	return e.pictures.paths(ids)
}

func (e *Engine) placeFiles(dir string, ids []string, claim func(string)) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if e.pictures == nil {
		return nil, errNoStore
	}
	return e.pictures.uploads.place(dir, ids, claim)
}

func (e *Engine) arrivedFiles() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.arrived)
}

// noteLimit takes a new reading of an account's limit and shows it. asked is
// false for one that a step reported by itself, which it does as it begins.
func (e *Engine) noteLimit(agent string, l *Limit, asked bool) {
	if l == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if asked {
		e.meter.readings[agent]++
	}
	e.meter.add(agent, *l)
	e.emitLocked(Event{Type: "limit", Agent: agent, Limit: l})
}

// checkLimit pauses a run that has used a lot, before it starts another step.
func (e *Engine) checkLimit(ctx context.Context, s Settings, agent string) error {
	e.mu.Lock()
	m := e.meter
	over, used, last := m.over(agent, s.Pause), m.used[agent], m.last[agent]
	e.mu.Unlock()
	if !over {
		return nil
	}
	name := displayName(agent)
	const stop = "Stop here"
	answer, err := e.ask(ctx, Event{Type: "ask", Agent: agent, To: "user", Pause: true, Options: []string{"Keep going", stop},
		Text: fmt.Sprintf("This run has used about %.0f%% of %s's 5-hour limit, and %.0f%% of it is used in total. The next step uses more. Do you want to keep going?", used, name, last.Percent)})
	if err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(answer), stop) {
		return errPaused
	}
	e.mu.Lock()
	m.asked[agent] = used
	e.mu.Unlock()
	if !strings.EqualFold(strings.TrimSpace(answer), "Keep going") { // they typed something else
		e.tell(agent, "The user says: "+answer)
		e.tell(other(agent), "The user says: "+answer)
	}
	return nil
}

// withPictures tells the agents that images come with a message.
func withPictures(text string, n int) string {
	switch n {
	case 0:
		return text
	case 1:
		return strings.TrimSpace(text + "\n\n(The user attached a picture. You can see it in this message.)")
	}
	return strings.TrimSpace(fmt.Sprintf("%s\n\n(The user attached %d pictures. You can see them in this message.)", text, n))
}

func (e *Engine) takePictures(agent string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	files := e.unseen[agent]
	delete(e.unseen, agent)
	return files
}

// exclusive runs f while no run is going on, and keeps a run from starting.
func (e *Engine) exclusive(f func() error) error {
	e.mu.Lock()
	if e.undo == nil {
		e.mu.Unlock()
		return errors.New("Undo is not available, because Pairwren has no folder to keep copies in.")
	}
	if e.cancel != nil || e.undoing {
		e.mu.Unlock()
		return errBusy
	}
	e.undoing = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.undoing = false
		e.mu.Unlock()
	}()
	return f()
}

// UndoPlan says what an undo would do, without doing it.
func (e *Engine) UndoPlan(ctx context.Context, dir string) (pl Plan, err error) {
	err = e.exclusive(func() error { pl, err = e.undo.plan(ctx, dir); return err })
	return pl, err
}

// Undo carries out the plan with this id.
func (e *Engine) Undo(dir, id string) error {
	return e.exclusive(func() error {
		pl, err := e.undo.undo(context.Background(), dir, id)
		if err != nil {
			return err
		}
		did, news := "Undid the last build", "The user undid your last build. These files are back to how they were before it:"
		if pl.Redo {
			did, news = "Put the last build back", "The user put your last build back after undoing it. These files are as you left them again:"
		}
		for _, ch := range pl.Changes {
			news += "\n- " + ch.Path + map[string]string{"remove": " (removed)", "create": " (back again)"}[ch.Kind]
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if filepath.Clean(e.dir) == filepath.Clean(dir) {
			e.later = append(e.later, news+"\nRead files again before you rely on what you remember of them.")
		}
		e.emitLocked(Event{Type: "undo", Text: did + ". " + count(len(pl.Changes), "file") + " changed.", OK: true})
		return nil
	})
}

func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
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
	return e.ask(ctx, Event{Type: "ask", Agent: agent, To: "user", Text: q.text, Options: q.options})
}

func (e *Engine) ask(ctx context.Context, ev Event) (string, error) {
	c := make(chan string, 1)
	e.mu.Lock()
	e.answer = c
	e.emitLocked(ev)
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
	if e.cancel != nil || e.undoing {
		return errBusy
	}
	e.sessions = map[string]string{}
	e.history, e.later = nil, nil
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

type recorderKey struct{}

// recordUndo keeps what undo needs around a step that may change files. If it
// cannot, the build goes on, and the user is told that there is no undo.
func (e *Engine) recordUndo(ctx context.Context, f func(*recorder, context.Context) error) {
	r, _ := ctx.Value(recorderKey{}).(*recorder)
	if r == nil {
		return
	}
	err := f(r, ctx)
	if err == nil {
		return
	}
	why := "Pairwren could not save a copy of the folder (" + err.Error() + ")."
	if errors.Is(err, errTooBig) {
		why = "the folder is over 1 GB or 20,000 files."
	}
	e.emit(Event{Type: "notice", Text: "You cannot undo this build, because " + why})
}

// show puts the pictures an agent asked for in the transcript.
func (e *Engine) show(ctx context.Context, dir, agent string, all []showing) {
	seen := map[showing]bool{}
	for _, s := range all {
		if seen[s] || len(seen) == maxPicturesInStep || e.pictures == nil || ctx.Err() != nil {
			continue
		}
		seen[s] = true
		id, name, err := e.pictures.show(ctx, dir, s)
		if err != nil {
			e.emit(Event{Type: "tool", Agent: agent, Text: "Could not show " + name + ": " + err.Error()})
			continue
		}
		e.emit(Event{Type: "picture", Agent: agent, Text: name, Pictures: []string{id}})
	}
}

// step is a single run of one agent. It returns the question the agent ended
// with, if any.
func (e *Engine) step(ctx context.Context, s Settings, agent, title, prompt string, write bool) (Result, *question, error) {
	if err := e.checkLimit(ctx, s, agent); err != nil {
		return Result{}, nil, err
	}
	e.emit(Event{Type: "step", Agent: agent, Text: title})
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
	t := Turn{Extras: s.Extras && write, Agent: agent, Dir: s.Dir, Pictures: e.takePictures(agent), Prompt: e.takeNotes(agent) + prompt, Write: write, AllowCommands: s.ClaudeCommands, Model: s.ClaudeModel, Effort: s.ClaudeEffort}
	if agent == Codex {
		t.Model, t.Effort = s.CodexModel, s.CodexEffort
	}
	e.mu.Lock()
	t.Session = e.sessions[agent]
	e.mu.Unlock()
	if write {
		e.recordUndo(ctx, (*recorder).before)
	}
	var showings []showing
	res, err := e.run(ctx, t, func(kind, text string) {
		if kind == "limit" {
			var l Limit
			if json.Unmarshal([]byte(text), &l) == nil {
				e.noteLimit(agent, &l, false)
			}
			return
		}
		if kind == "text" {
			var more []showing
			text, more = splitShowings(text)
			showings = append(showings, more...)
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
	if write {
		// Also after Stop, so that what was changed so far can be undone.
		late, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		e.recordUndo(late, (*recorder).after)
		cancel()
	}
	res.Text, _ = splitShowings(res.Text)
	e.show(ctx, s.Dir, agent, showings)
	e.emit(Event{Type: "stepEnd", Agent: agent, OK: err == nil})
	if <-read; e.limit != nil && ctx.Err() == nil {
		e.noteLimit(agent, e.limit(ctx, agent), true)
	}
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
		"A program called Pairwren passes messages between you. Judge your partner's points on their merits: "+
		"agree when they are right and say why when they are not. Keep messages short and specific. "+
		"Both of you work within the user's usage limits, so do only what the request needs: open only the files that matter, "+
		"do not read or check the same thing twice, and do not add extras nobody asked for. "+
		"Nobody can approve commands while you work.\n\n"+
		"You can ask one question at a time, of the user or of %s. Ask when the answer would change what you do and the request and the project do not settle it, "+
		"such as a choice of look, scope or behaviour that belongs to the user. Do not ask for permission to go on. "+
		"To ask, stop working and end your message with one of these, and nothing after it:\n"+
		"ASK USER: your question\n- a suggested answer\n- another suggested answer\n"+
		"or\nASK PARTNER: your question\n"+
		"Suggested answers are optional, short, and at most four. You will get the answer and then carry on. "+
		"The user may also send messages while you work. Follow them, as they come from the person you both work for.\n\n"+
		"You can show the user pictures of the work when seeing it helps more than words, such as a finished page or a choice between designs. "+
		"Put either of these on a line of its own, with a path inside the project folder:\n"+
		"SHOW PAGE: index.html (Pairwren opens this HTML page in a browser without internet access and shows the user a picture of it)\n"+
		"SHOW PICTURE: images/logo.png (an existing PNG, JPEG, GIF, WebP or SVG file)\n"+
		"When you build or change something with an HTML page, show the page when you are done.\n\n",
		displayName(self), displayName(other(self)), displayName(other(self)))
}

func quote(label, text string) string {
	return fmt.Sprintf("\n\n--- %s ---\n%s\n--- end ---\n\n", label, strings.TrimSpace(text))
}

func (e *Engine) build(ctx context.Context, s Settings, task string) (string, error) {
	lead, partner := s.Lead, other(s.Lead)
	leadName, partnerName := displayName(lead), displayName(partner)
	request := quote("The user's request", task)

	report := "Finish with a short report, at most eight lines: what you changed, what you tested, and what you could not test."
	job := intro(lead) + "You lead this task." + request + "Look at what you need in the project, then do the work in the project folder. " + report
	reviewer := intro(partner) + leadName + " leads this task and you review it." + request
	if s.PlanFirst {
		brief, err := e.checkedPlan(ctx, s, lead, partner, request)
		if err != nil {
			return "", err
		}
		job, reviewer = brief+report, ""
	}
	work, err := e.turn(ctx, s, lead, "Build", job, true)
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
			reviewer+leadName+" has done this work:"+quote(leadName+"'s report", work.Text)+changed+
				"\n\nRead the actual files and check them against the user's request. Do not change any files. "+
				"List only problems that break the request or would trouble the user, with file names. Matters of taste are not a reason for another round.\n\n"+
				"End with exactly one of these as the last line:\nVERDICT: APPROVED\nVERDICT: CHANGES NEEDED", false)
		if err != nil {
			return "", err
		}
		reviewer = "" // from now on it is in the reviewer's session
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
			"Fix the points you agree with. For any you disagree with, say why in a line. Finish by saying what you changed, in at most eight lines.", true)
		if err != nil {
			return "", err
		}
		files = merge(files, work.Files)
	}
}

// checkedPlan is the optional start of a build. It returns the beginning of the
// lead's next prompt.
func (e *Engine) checkedPlan(ctx context.Context, s Settings, lead, partner, request string) (string, error) {
	leadName, partnerName := displayName(lead), displayName(partner)
	plan, err := e.turn(ctx, s, lead, "Plan", intro(lead)+"You lead this task."+request+
		"Look at the project and write a short plan, at most 15 lines. Do not change any files yet.", false)
	if err != nil {
		return "", err
	}
	critique, err := e.turn(ctx, s, partner, "Check the plan", intro(partner)+leadName+" leads this task and you review it."+request+
		"Here is the plan:"+quote(leadName+"'s plan", plan.Text)+
		"Look at the project and say what is wrong, risky or missing in the plan. If it is good, say so in one line. Do not change any files.", false)
	if err != nil {
		return "", err
	}
	return partnerName + " reviewed your plan:" + quote(partnerName+"'s review", critique.Text) +
		"Now do the work in the project folder, taking on the points you agree with. ", nil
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
