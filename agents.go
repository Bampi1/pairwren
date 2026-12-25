package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	Claude = "claude"
	Codex  = "codex"
)

var both = []string{Claude, Codex}

func displayName(agent string) string {
	if agent == Codex {
		return "ChatGPT"
	}
	return "Claude"
}

func other(agent string) string {
	if agent == Claude {
		return Codex
	}
	return Claude
}

// message is something for an agent to read.
type message struct {
	text     string
	pictures []string // image files
}

// Turn is one request to one agent.
type Turn struct {
	Agent         string
	Dir           string
	Prompt        string
	Session       string   // empty starts a new session
	Model         string   // empty uses the CLI's own default
	Effort        string   // empty uses the CLI's own default
	Write         bool     // false keeps the agent read-only
	Pictures      []string // image files to send with the prompt
	AllowCommands bool     // Claude only: Codex runs commands inside its own sandbox
	Extras        bool     // load the user's connectors, plugins and skills too

	// Live gets a way to reach the agent in the middle of the step, and nil once
	// that is over. The function reports whether it took the message.
	Live func(send func(message) bool)
	// Missed gets a message back that came too late after all.
	Missed func(message)
}

func (t Turn) live(send func(message) bool) {
	if t.Live != nil {
		t.Live(send)
	}
}

// Result is what an agent hands back at the end of its turn.
type Result struct {
	Text    string
	Session string
	Files   []string
	Views   []view   // pages it showed, as they look in a browser
	Ideas   []string // what the user could ask for next
}

// Typing is what an agent is in the middle of. It is shown while it lasts and
// is not part of the conversation.
type Typing struct {
	Agent string `json:"agent"`
	Text  string `json:"text,omitempty"`  // the message so far
	File  string `json:"file,omitempty"`  // or the file it is writing
	Lines int    `json:"lines,omitempty"` // how much of that file there is
	Tail  string `json:"tail,omitempty"`  // its last lines
	Doing string `json:"doing,omitempty"` // or a few words on what it is thinking about
}

// Sink receives progress while a turn runs. kind is "text", "tool", or one of
// these, which come with JSON: "typing" with a Typing, "limit" with a Limit that
// the tool reported by itself, and "usage" with one it was asked for at the end.
type Sink func(kind, text string)

func (s Sink) json(kind string, v any) {
	raw, _ := json.Marshal(v)
	s(kind, string(raw))
}

// Runner runs a turn. Tests swap in a fake.
type Runner func(ctx context.Context, t Turn, sink Sink) (Result, error)

// errGone means that the session to continue no longer exists. The tools delete
// old ones by themselves.
var errGone = errors.New("the earlier session is no longer there")

// limitError means that the account has no usage left for now.
type limitError struct{ agent, text string }

func (e limitError) Error() string { return e.text }

var limitHit = regexp.MustCompile(`(?i)hit your [a-z0-9 -]*limit|usage limit reached|reached your usage limit|out of (usage )?credits`)

func failed(agent, text string, limited bool) error {
	if limited || limitHit.MatchString(text) {
		return limitError{agent, text}
	}
	return errors.New(text)
}

// findAgent looks on PATH, then in the installers' default folders, because a
// running app does not see PATH changes made after it started.
func findAgent(agent string) (string, error) {
	if p, err := exec.LookPath(agent); err == nil {
		return filepath.Abs(p)
	}
	home, _ := os.UserHomeDir()
	var dirs []string
	if runtime.GOOS == "windows" {
		dirs = []string{
			filepath.Join(home, ".local", "bin"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "OpenAI", "Codex", "bin"),
			filepath.Join(os.Getenv("APPDATA"), "npm"),
		}
	} else {
		dirs = []string{filepath.Join(home, ".local", "bin"), "/usr/local/bin", "/opt/homebrew/bin"}
	}
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			continue
		}
		if p, err := exec.LookPath(filepath.Join(d, agent)); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s is not installed", agent)
}

// runCLI runs a turn with the real tools.
func runCLI(ctx context.Context, t Turn, sink Sink) (Result, error) {
	if t.Agent == Claude {
		return runClaude(ctx, t, sink)
	}
	return runCodex(ctx, t, sink)
}

// tool is a running agent that reads and writes lines of JSON.
type tool struct {
	cmd    *exec.Cmd
	in     *lines
	out    *bufio.Reader
	stderr tail
	quiet  *time.Timer // ends a tool that has done its work but does not stop
}

func startTool(ctx context.Context, t Turn, args, env []string) (*tool, error) {
	path, err := findAgent(t.Agent)
	if err != nil {
		return nil, err
	}
	c := &tool{cmd: exec.CommandContext(ctx, path, args...)}
	c.cmd.Dir, c.cmd.Env = t.Dir, env // nil means unchanged
	c.cmd.Stderr = &c.stderr
	prepare(c.cmd)
	c.cmd.Cancel = func() error { return killTree(c.cmd) }
	c.cmd.WaitDelay = 5 * time.Second
	stdin, err := c.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := c.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.cmd.Start(); err != nil {
		return nil, err
	}
	c.in, c.out = writeLines(stdin), bufio.NewReader(stdout)
	return c, nil
}

// each calls f for every line of JSON until the tool ends.
func (c *tool) each(f func([]byte)) error {
	for {
		line, err := c.out.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 && line[0] == '{' {
			f(line)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// How long a tool that is done may take to say how much it used, and to end.
// Tests lower them.
var (
	answerFor = 8 * time.Second
	quietFor  = 45 * time.Second
)

// idle is told after each line whether the work is finished. If it is, the tool
// should soon end by itself.
func (c *tool) idle(finished bool) {
	switch {
	case c.quiet == nil && finished:
		c.quiet = time.AfterFunc(quietFor, func() { killTree(c.cmd) })
	case c.quiet != nil && finished:
		c.quiet.Reset(quietFor)
	case c.quiet != nil:
		c.quiet.Stop()
	}
}

// wait returns once the tool has ended. An error has the tool's own words.
func (c *tool) wait() error {
	if c.quiet != nil {
		defer c.quiet.Stop()
	}
	err := c.cmd.Wait()
	c.in.close()
	if msg := strings.TrimSpace(c.stderr.String()); err != nil && msg != "" {
		return errors.New(msg)
	}
	return err
}

// lines writes to a tool without making the caller wait for it.
type lines struct {
	mu     sync.Mutex
	more   *sync.Cond
	queue  []string
	closed bool
}

func writeLines(w io.WriteCloser) *lines {
	l := &lines{}
	l.more = sync.NewCond(&l.mu)
	go func() {
		defer w.Close()
		for {
			l.mu.Lock()
			for len(l.queue) == 0 && !l.closed {
				l.more.Wait()
			}
			if len(l.queue) == 0 {
				l.mu.Unlock()
				return
			}
			next := l.queue[0]
			l.queue = l.queue[1:]
			l.mu.Unlock()
			if _, err := io.WriteString(w, next+"\n"); err != nil {
				l.close()
				return
			}
		}
	}()
	return l
}

func (l *lines) send(line string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	l.queue = append(l.queue, line)
	l.more.Signal()
	return true
}

func (l *lines) sendJSON(v any) bool {
	raw, err := json.Marshal(v)
	return err == nil && l.send(string(raw))
}

func (l *lines) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	l.more.Signal()
}

// tail keeps the last few KB written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = t.b[len(t.b)-4096:]
	}
	return len(p), nil
}
func (t *tail) String() string { return string(t.b) }

// typist passes on what an agent is typing, but not more often than anyone can see.
type typist struct {
	sink Sink
	last time.Time
}

func (t *typist) show(v func() Typing) {
	if now := time.Now(); now.Sub(t.last) >= 70*time.Millisecond {
		t.last = now
		t.sink.json("typing", v())
	}
}
