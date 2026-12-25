package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Settings are what the user picks in the window. They are saved between runs.
type Settings struct {
	Dir            string `json:"dir"`
	Mode           string `json:"mode"` // "build", "race" or "discuss"
	Lead           string `json:"lead"`
	Rounds         int    `json:"rounds"` // how many reviews at most, 0 for none
	ClaudeModel    string `json:"claudeModel"`
	CodexModel     string `json:"codexModel"`
	ClaudeEffort   string `json:"claudeEffort"`
	CodexEffort    string `json:"codexEffort"`
	ClaudeCommands bool   `json:"claudeCommands"`

	// These decide how much of the usage limits a run takes.
	PlanFirst bool `json:"planFirst"` // two more steps: a plan, and a check of it
	Extras    bool `json:"extras"`    // connectors, plugins and skills
	Pause     int  `json:"pause"`     // ask after this many percent of a 5-hour limit, 0 for never

	// These are only about the window.
	Sound bool `json:"sound"` // when they finish or ask something in the background
	Split int  `json:"split"` // how much of the width the preview gets, in percent
}

func defaultSettings() Settings {
	return Settings{Mode: "build", Lead: Claude, Rounds: 2, Pause: 20, Sound: true, Split: 50}
}

// The first character may not be "-", so a model name can never act as a flag.
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,99}$`)

// efforts are the levels Pairwren offers when a model reports them. Codex also has
// "persistent", which keeps working by itself and does not suit taking turns.
var efforts = []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

func (s Settings) validate() error {
	if !slices.Contains([]string{"build", "race", "discuss"}, s.Mode) {
		return errors.New("unknown mode")
	}
	if s.Lead != Claude && s.Lead != Codex {
		return errors.New("unknown lead")
	}
	if s.Rounds < 0 || s.Rounds > 10 {
		return errors.New("rounds must be between 0 and 10")
	}
	if s.Pause < 0 || s.Pause > 100 {
		return errors.New("the pause must be between 0 and 100 percent")
	}
	if s.Split < 20 || s.Split > 80 {
		return errors.New("the preview's width must be between 20 and 80 percent")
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
	At    int64  `json:"at"`            // milliseconds since 1970
	Old   bool   `json:"old,omitempty"` // the window gets it again, so it is no news
	Type  string `json:"type"`          // user, step, text, tool, picture, ask, answer, note, notice, limit, undo, laneEnd, versions, picked, stepEnd, runEnd, clear
	Agent string `json:"agent,omitempty"`
	Text  string `json:"text,omitempty"`
	OK    bool   `json:"ok,omitempty"`

	// For "ask": who is asked ("user" or an agent) and the suggested answers.
	// For "note": the agents that got it at once.
	To      string   `json:"to,omitempty"`
	Options []string `json:"options,omitempty"`

	Pictures []string `json:"pictures,omitempty"` // ids
	Files    []string `json:"files,omitempty"`    // paths in the project
	Points   []string `json:"points,omitempty"`   // what the user pointed at
	Page     string   `json:"page,omitempty"`     // for "picture": the page it shows. For "picked": the page to show
	Errors   []string `json:"errors,omitempty"`   // what the browser said about that page
	Why      string   `json:"why,omitempty"`      // or why no browser could open it here
	Limit    *Limit   `json:"limit,omitempty"`
	Pause    bool     `json:"pause,omitempty"`    // for "ask": Pairwren asks, because of the limit
	Build    string   `json:"build,omitempty"`    // for "runEnd": the build that can be undone
	Changed  int      `json:"changed,omitempty"`  // and how many files it changed
	Ideas    []string `json:"ideas,omitempty"`    // and what to ask for next
	Versions []Entry  `json:"versions,omitempty"` // for "versions": what a race produced
	Score    *Score   `json:"score,omitempty"`    // for "picked"
	Racing   bool     `json:"racing,omitempty"`   // this is part of a race
}

// Engine passes work between the two agents and remembers their sessions, so
// follow-up messages continue the same conversation.
type Engine struct {
	run Runner

	mu       sync.Mutex
	seq      int
	history  []Event
	subs     map[chan struct{}]bool
	typing   map[string]*Typing // what each agent is in the middle of
	cancel   context.CancelFunc
	finished chan struct{}
	sessions map[string]string
	briefed  map[string]string // the session in which each agent got the rules
	dir      string
	notes    map[string][]string           // what each agent has not been told yet
	live     map[string]func(message) bool // agents that can be reached right now
	answer   chan string                   // set while someone waits for the user

	attention func() // called when the user is needed

	limit   func(context.Context, string) *Limit // nil when not known
	meter   *meter                               // of the current run
	arrived []string                             // files the user added during this run
	ideas   []string                             // from the last report of this run
	page    string                               // the page an agent showed last

	pictures *pictures
	previews *previews // nil when there is no preview
	// photograph opens a page in a browser. See previews.photograph.
	photograph func(ctx context.Context, dir, page string) ([]byte, []finding, error)
	unseen     map[string][]string // pictures each agent has not been sent yet
	undo       *undoStore          // nil turns undo and races off
	undoing    bool
	later      []string // news for both agents when the next run starts

	chats *chatStore // nil when conversations cannot be saved
	chat  *chat      // the current one, once it has begun
	races *raceStore
	race  *race // while the user can try its versions
}

func newEngine(r Runner) *Engine {
	return &Engine{run: r, unseen: map[string][]string{}, meter: newMeter(), subs: map[chan struct{}]bool{}, sessions: map[string]string{}, briefed: map[string]string{},
		notes: map[string][]string{}, live: map[string]func(message) bool{}, typing: map[string]*Typing{}, attention: func() {}}
}

func (e *Engine) emit(ev Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.emitLocked(ev)
}

func (e *Engine) emitLocked(ev Event) {
	ev.At = time.Now().UnixMilli()
	e.keep(ev)
	if ev.Agent != "" && ev.Type != "limit" {
		delete(e.typing, ev.Agent) // this is what it was in the middle of
	}
	e.place(ev)
}

// place adds an event to the transcript as it is.
func (e *Engine) place(ev Event) {
	e.seq++
	ev.Seq = e.seq
	e.history = append(e.history, ev)
	e.wake()
}

func (e *Engine) wake() {
	for c := range e.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// since returns what came after an event, and what the agents are typing.
func (e *Engine) since(seq int) ([]Event, []Typing) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Event
	for _, ev := range e.history {
		if ev.Seq > seq {
			out = append(out, ev)
		}
	}
	var now []Typing
	for _, a := range both {
		if t := e.typing[a]; t != nil {
			now = append(now, *t)
		}
	}
	return out, now
}

func (e *Engine) subscribe() (chan struct{}, func()) {
	c := make(chan struct{}, 1)
	e.mu.Lock()
	e.subs[c] = true
	e.mu.Unlock()
	return c, func() { e.mu.Lock(); delete(e.subs, c); e.mu.Unlock() }
}

var (
	errBusy    = errors.New("They are still working. Wait for them to finish, or press Stop.")
	errNoStore = errors.New("You cannot add pictures or files, because Pairwren could not make a folder for them.")
	errPaused  = errors.New("Stopped at the usage pause. The work so far is in the folder. Send a message to go on.")
)

// Attached is what comes with a message, as ids that the stores gave out.
type Attached struct {
	Pictures []string `json:"pictures"`
	Files    []string `json:"files"`
	Points   []Point  `json:"points"`
}

func (a Attached) none() bool { return len(a.Pictures)+len(a.Files)+len(a.Points) == 0 }

// Point is a part of a page that the user pointed at in the preview.
type Point struct {
	Page     string `json:"page"`
	Version  string `json:"version"`  // in a race: A or B
	Name     string `json:"name"`     // for people: button "Start"
	Selector string `json:"selector"` // for the agents
	HTML     string `json:"html"`
	Spot     string `json:"spot"` // where on it, and how large it is
}

const maxPoints = 5

func (a Attached) check() error {
	if len(a.Points) > maxPoints {
		return fmt.Errorf("You can point at up to %d things at a time.", maxPoints)
	}
	for _, p := range a.Points {
		if len(p.Page) > 400 || len(p.Version) > 1 || len(p.Name) > 400 || len(p.Selector) > 1000 || len(p.HTML) > 3000 || len(p.Spot) > 400 {
			return errors.New("That part of the page is too large to describe. Point at something smaller.")
		}
	}
	return nil
}

func (a Attached) pointNames() []string {
	var out []string
	for _, p := range a.Points {
		out = append(out, p.Name)
	}
	return out
}

// tell puts what comes with a message into words for the agents.
func (a Attached) tell(text string, files []string) string {
	return withFiles(withPictures(withPoints(text, a.Points), len(a.Pictures)), files)
}

func withPoints(text string, points []Point) string {
	if len(points) == 0 {
		return text
	}
	out := text + "\n\n(In the preview, the user pointed at "
	if len(points) == 1 {
		out += "this:"
	} else {
		out += "these, in this order:"
	}
	for _, p := range points {
		page := p.Page
		if p.Version != "" {
			page += " in version " + p.Version
		}
		out += fmt.Sprintf("\n- %s on %s. Selector: %s. HTML: %s. %s", p.Name, page, p.Selector, p.HTML, p.Spot)
	}
	return strings.TrimSpace(out + ")")
}

// Start begins a run in the background.
func (e *Engine) Start(s Settings, task string, with Attached) error {
	if err := errors.Join(s.validate(), with.check()); err != nil {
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
	if e.dir != s.Dir { // sessions and conversations belong to a folder
		if e.dir != "" && e.chat != nil {
			e.forget()
		}
		e.sessions = map[string]string{}
		e.later, e.page = nil, ""
		e.dir = s.Dir
	}
	e.meter, e.arrived, e.ideas = newMeter(), nil, nil
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.notes, e.unseen = map[string][]string{}, map[string][]string{}
	for _, a := range both {
		if len(e.later) > 0 {
			e.notes[a] = slices.Clone(e.later)
		}
		e.unseen[a] = slices.Clone(pics)
	}
	e.later = nil
	done := make(chan struct{})
	e.finished = done
	e.emitLocked(Event{Type: "user", Text: task, Pictures: with.Pictures, Files: files, Points: with.pointNames()})
	go func() {
		defer close(done)
		defer cancel()
		r := &recorder{store: e.undo, c: Checkpoint{ID: rand.Text(), Dir: filepath.Clean(s.Dir)}, off: e.undo == nil, mine: e.arrivedFiles}
		msg, err := e.workflow(context.WithValue(ctx, recorderKey{}, r), s, with.tell(task, files))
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
		end := Event{Type: "runEnd", OK: err == nil || errors.Is(err, errPaused)}
		if r.saved {
			end.Build, end.Changed = r.c.ID, len(r.changed())
		}
		e.mu.Lock()
		if used := e.meter.summary(); used != "" {
			msg += "\n" + used
		}
		if end.Text = msg; end.OK {
			end.Ideas = e.ideas
		}
		e.cancel = nil
		clear(e.live)
		clear(e.typing)
		e.emitLocked(end)
		e.mu.Unlock()
		e.attention()
	}()
	return nil
}

// Say passes on a message the user sends during a run. If someone waits for an
// answer, this is the answer. Otherwise the agent that is working gets it at
// once, and the other one at the start of its next step.
func (e *Engine) Say(text string, with Attached) error {
	if err := with.check(); err != nil {
		return err
	}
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
	told := with.tell(text, files)
	ev := Event{Type: "note", Text: text, Pictures: with.Pictures, Files: files, Points: with.pointNames()}
	if e.answer != nil {
		for _, a := range both {
			e.unseen[a] = append(e.unseen[a], pics...)
		}
		e.answer <- told // has room for one, and is cleared here
		e.answer = nil
		ev.Type = "answer"
		e.emitLocked(ev)
		return nil
	}
	var now []string
	for _, a := range both {
		if send := e.live[a]; send != nil && send(message{"The user says, while you work:" + quote("Message", told) +
			"Take it into account from here on. If you are only reviewing, let it change what you ask for.", pics}) {
			now = append(now, a)
			continue
		}
		e.unseen[a] = append(e.unseen[a], pics...)
		e.notes[a] = append(e.notes[a], "The user says: "+told)
	}
	ev.To = strings.Join(now, " ")
	e.emitLocked(ev)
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
			e.keepState()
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

// Reset begins a new conversation. The old one stays in the list, and the
// project's files stay as they are.
func (e *Engine) Reset() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel != nil || e.undoing {
		return errBusy
	}
	e.forget()
	return nil
}

// Moved starts a new conversation when the user goes to another folder, because
// a conversation belongs to one.
func (e *Engine) Moved(dir string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel == nil && !e.undoing && e.dir != "" && dir != "" && e.dir != filepath.Clean(dir) {
		e.forget()
		e.dir = ""
	}
}

func (e *Engine) forget() {
	e.sessions = map[string]string{}
	e.history, e.later, e.chat, e.page = nil, nil, nil, ""
	e.place(Event{Type: "clear", At: time.Now().UnixMilli()})
}
