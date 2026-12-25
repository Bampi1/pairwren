package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var windowsSandboxSetting = regexp.MustCompile(`(?m)^\s*(windows\.)?sandbox\s*=`)

// codexNeedsWindowsSandbox reports whether the user has not picked a Windows
// sandbox themselves, in which case we ask for the one that needs no admin.
func codexNeedsWindowsSandbox() bool {
	if runtime.GOOS != "windows" {
		return false
	}
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".codex")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	return !windowsSandboxSetting.Match(b)
}

func codexConfig(t Turn, windowsSandbox bool) []string {
	var args []string
	if windowsSandbox {
		args = append(args, "-c", "windows.sandbox=unelevated")
	}
	if !t.Extras {
		// Each of these adds to every request the agent makes. Subagents would
		// also use more of the limits than one step should.
		for _, f := range []string{"apps", "plugins", "multi_agent", "goals"} {
			args = append(args, "-c", "features."+f+"=false")
		}
		args = append(args, "-c", "model_auto_compact_token_limit=120000")
	}
	return args
}

func codexSandbox(t Turn) string {
	if t.Write {
		return "workspace-write"
	}
	return "read-only"
}

// runCodex uses Codex's app server, as its own apps do. It shows text while it
// is written and takes messages in the middle of a step. Should it not get
// going, "codex exec" does the same job without those two.
func runCodex(ctx context.Context, t Turn, sink Sink) (Result, error) {
	// On Windows it runs no commands in a folder that it is given by another of
	// its names, such as one below C:\Users\LONGNA~1.
	if full, err := filepath.EvalSymlinks(t.Dir); err == nil {
		t.Dir = full
	}
	res, err := runCodexServer(ctx, t, sink)
	if errors.Is(err, errNoServer) {
		return runCodexExec(ctx, t, sink)
	}
	return res, err
}

var errNoServer = errors.New("Codex's app server did not start the step")

// The numbers of our requests. Messages in the middle of a step count up from the last.
const (
	reqInit = iota + 1
	reqThread
	reqTurn
	reqUsage
	reqSteer
)

func runCodexServer(ctx context.Context, t Turn, sink Sink) (Result, error) {
	c, err := startTool(ctx, t, append([]string{"app-server"}, codexConfig(t, codexNeedsWindowsSandbox())...), nil)
	if err != nil {
		return Result{}, err
	}
	p := codexServer{turn: t, sink: sink, typist: typist{sink: sink}, in: c.in, sent: map[int]message{}, next: reqSteer, res: Result{Session: t.Session}}
	p.request(reqInit, "initialize", map[string]any{"clientInfo": map[string]string{"name": "pairwren", "title": "Pairwren", "version": version}})
	c.in.send(`{"method":"initialized"}`)
	thread := map[string]any{"cwd": t.Dir, "approvalPolicy": "never", "sandbox": codexSandbox(t)}
	if t.Model != "" {
		thread["model"] = t.Model
	}
	if t.Session != "" {
		thread["threadId"], thread["excludeTurns"] = t.Session, true
		p.request(reqThread, "thread/resume", thread)
	} else {
		p.request(reqThread, "thread/start", thread)
	}
	readErr := c.each(func(line []byte) {
		p.line(line)
		c.idle(p.done)
	})
	t.live(nil)
	waitErr := c.wait()
	for _, m := range p.unanswered() {
		p.missed(m)
	}
	switch {
	case ctx.Err() != nil:
		return p.res, ctx.Err()
	case p.gone:
		return Result{}, errGone
	case !p.begun:
		return Result{}, errNoServer
	case p.failure != "":
		return p.res, failed(Codex, p.failure, p.limited)
	case p.done:
		return p.res, nil
	case waitErr != nil:
		return p.res, waitErr
	case readErr != nil:
		return p.res, readErr
	}
	return p.res, fmt.Errorf("%s ended without finishing its turn", displayName(Codex))
}

type codexServer struct {
	turn    Turn
	sink    Sink
	typist  typist
	in      *lines
	res     Result
	id      string // of the turn
	begun   bool   // the step has started
	done    bool
	gone    bool
	failure string
	limited bool
	usage   bool // has been answered

	text    string // the message it is writing
	thought string // the summary of what it is thinking

	mu   sync.Mutex
	sent map[int]message // messages Codex has not confirmed yet
	next int
}

func (p *codexServer) request(id int, method string, params map[string]any) bool {
	m := map[string]any{"id": id, "method": method}
	if params != nil {
		m["params"] = params
	}
	return p.in.sendJSON(m)
}

func codexInput(m message) []any {
	in := []any{map[string]any{"type": "text", "text": m.text, "text_elements": []any{}}}
	for _, f := range m.pictures {
		in = append(in, map[string]any{"type": "localImage", "path": f})
	}
	return in
}

// steer adds a message to the running step.
func (p *codexServer) steer(m message) bool {
	p.mu.Lock()
	id := p.next
	p.next++
	p.sent[id] = m
	p.mu.Unlock()
	if p.request(id, "turn/steer", map[string]any{"threadId": p.res.Session, "expectedTurnId": p.id, "input": codexInput(m)}) {
		return true
	}
	p.mu.Lock()
	delete(p.sent, id)
	p.mu.Unlock()
	return false
}

func (p *codexServer) unanswered() []message {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []message
	for id := reqSteer; id < p.next; id++ {
		if m, ok := p.sent[id]; ok {
			out = append(out, m)
		}
	}
	clear(p.sent)
	return out
}

func (p *codexServer) missed(m message) {
	if p.turn.Missed != nil {
		p.turn.Missed(m)
	}
}

func (p *codexServer) line(line []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &m) != nil {
		return
	}
	switch {
	case m.Method != "" && len(m.ID) > 0:
		// It asks us for something, such as an approval. Nobody is there to give
		// it, and without an answer it would wait forever.
		p.in.sendJSON(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "Not available in Pairwren"}})
	case m.Method != "":
		p.news(m.Method, m.Params)
	default:
		var id int
		if json.Unmarshal(m.ID, &id) != nil {
			return
		}
		problem := ""
		if m.Error != nil {
			problem = m.Error.Message
		}
		p.answer(id, m.Result, problem, line)
	}
	if p.done && p.usage {
		p.mu.Lock()
		waiting := len(p.sent)
		p.mu.Unlock()
		if waiting == 0 {
			p.in.close()
		}
	}
}

// answer handles the reply to one of our requests.
func (p *codexServer) answer(id int, result json.RawMessage, problem string, line []byte) {
	switch {
	case id == reqThread && problem == "":
		var r struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if json.Unmarshal(result, &r); r.Thread.ID == "" {
			p.in.close()
			return
		}
		p.res.Session = r.Thread.ID
		turn := map[string]any{"threadId": r.Thread.ID, "input": codexInput(message{p.turn.Prompt, p.turn.Pictures})}
		if p.turn.Effort != "" {
			turn["effort"] = p.turn.Effort
		}
		p.request(reqTurn, "turn/start", turn)
	case id == reqTurn && problem == "":
		var r struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		json.Unmarshal(result, &r)
		p.begin(r.Turn.ID)
	case id == reqInit && problem == "":
	case id == reqUsage:
		p.usage = true
		if l := codexLimitFrom(result); l != nil {
			p.sink.json("usage", l)
		}
	case id >= reqSteer:
		p.mu.Lock()
		m, ok := p.sent[id]
		delete(p.sent, id)
		p.mu.Unlock()
		if ok && problem != "" {
			p.missed(m)
		}
	default: // one of the first three failed
		p.gone = p.turn.Session != "" && regexp.MustCompile(`(?i)no rollout found|thread not found`).MatchString(problem)
		p.in.close()
	}
}

func (p *codexServer) begin(id string) {
	if id == "" || p.begun {
		return
	}
	p.id, p.begun = id, true
	p.turn.live(p.steer)
}

func (p *codexServer) news(method string, params json.RawMessage) {
	switch method {
	case "turn/started":
		var n struct{ Turn struct{ ID string } }
		json.Unmarshal(params, &n)
		p.begin(n.Turn.ID)
	case "item/agentMessage/delta":
		var n struct{ Delta string }
		json.Unmarshal(params, &n)
		p.text += n.Delta
		p.typist.show(func() Typing { return Typing{Text: p.text} })
	case "item/reasoning/summaryTextDelta":
		var n struct{ Delta string }
		json.Unmarshal(params, &n)
		p.thought += n.Delta
		if h := lastHeading(p.thought); h != "" {
			p.typist.show(func() Typing { return Typing{Doing: h} })
		}
	case "item/fileChange/patchUpdated":
		var n struct{ Changes []codexChange }
		if json.Unmarshal(params, &n); len(n.Changes) > 0 {
			c := n.Changes[len(n.Changes)-1]
			p.typist.show(func() Typing {
				return Typing{File: c.Path, Lines: strings.Count(c.Diff, "\n") + 1, Tail: lastLines(c.Diff, 7)}
			})
		}
	case "item/started", "item/completed":
		var n struct{ Item codexItem }
		if json.Unmarshal(params, &n) == nil {
			p.item(n.Item, method == "item/completed")
		}
	case "error":
		var n struct {
			Error     codexError
			WillRetry bool
		}
		if json.Unmarshal(params, &n); n.WillRetry {
			p.typist.show(func() Typing { return Typing{Doing: "Connecting again"} })
		} else {
			p.fail(n.Error)
		}
	case "turn/completed":
		var n struct {
			Turn struct {
				Status string
				Error  *codexError
			}
		}
		json.Unmarshal(params, &n)
		p.done = true
		switch {
		case n.Turn.Status == "completed":
			p.failure, p.limited = "", false // earlier errors were retried successfully
		case n.Turn.Error != nil:
			p.fail(*n.Turn.Error)
		case p.failure == "":
			p.failure = "ChatGPT's turn ended early"
		}
		p.turn.live(nil)
		p.request(reqUsage, "account/rateLimits/read", nil)
		time.AfterFunc(answerFor, p.in.close)
	}
}

type codexError struct {
	Message string          `json:"message"`
	Info    json.RawMessage `json:"codexErrorInfo"`
}

func (p *codexServer) fail(e codexError) {
	if p.failure = e.Message; p.failure == "" {
		p.failure = "ChatGPT's turn failed"
	}
	p.limited = string(e.Info) == `"usageLimitExceeded"`
}

type codexChange struct {
	Path string `json:"path"`
	Kind struct {
		Type string `json:"type"`
	} `json:"kind"`
	Diff string `json:"diff"`
}

type codexItem struct {
	Type    string        `json:"type"`
	Text    string        `json:"text"`
	Command string        `json:"command"`
	Status  string        `json:"status"`
	Query   string        `json:"query"`
	Tool    string        `json:"tool"`
	Changes []codexChange `json:"changes"`
	Actions []struct {
		Type  string `json:"type"`
		Path  string `json:"path"`
		Query string `json:"query"`
	} `json:"commandActions"`
}

func (p *codexServer) item(it codexItem, completed bool) {
	if !completed {
		switch it.Type {
		case "agentMessage":
			p.text = ""
		case "reasoning":
			p.thought = ""
		case "commandExecution":
			p.sink("tool", it.what())
		}
		return
	}
	switch it.Type {
	case "agentMessage":
		p.text = ""
		if strings.TrimSpace(it.Text) != "" {
			p.res.Text = it.Text
			p.sink("text", it.Text)
		}
	case "commandExecution":
		if it.Status == "declined" {
			p.sink("tool", "Not allowed: "+it.Command)
		}
	case "fileChange":
		for _, c := range it.Changes {
			if it.Status == "failed" || it.Status == "declined" {
				p.sink("tool", "Edit failed  "+c.Path)
				continue
			}
			p.res.Files = merge(p.res.Files, []string{c.Path})
			p.sink("tool", "Edit ("+c.Kind.Type+")  "+c.Path)
		}
	case "webSearch":
		p.sink("tool", strings.TrimSpace("Search  "+it.Query))
	case "mcpToolCall", "dynamicToolCall":
		p.sink("tool", "Tool  "+it.Tool)
	}
}

// what describes a command. Codex says itself which ones only look at files.
func (it codexItem) what() string {
	var out []string
	for _, a := range it.Actions {
		switch a.Type {
		case "read":
			out = append(out, "Read  "+a.Path)
		case "listFiles":
			out = append(out, strings.TrimSpace("List files  "+a.Path))
		case "search":
			out = append(out, strings.TrimSpace("Search  "+a.Query+"  "+a.Path))
		default:
			return "Run  " + it.Command
		}
	}
	if out == nil {
		return "Run  " + it.Command
	}
	return strings.Join(out, "\n")
}

var heading = regexp.MustCompile(`\*\*([^*\n]{2,80})\*\*`)

func lastHeading(s string) string {
	all := heading.FindAllStringSubmatch(s, -1)
	if all == nil {
		return ""
	}
	return strings.TrimSpace(all[len(all)-1][1])
}

// ---- codex exec ----

// codexExecArgs never includes prompt text, for the same reason as claudeArgs.
func codexExecArgs(t Turn, windowsSandbox bool) []string {
	args := append([]string{"exec", "--json", "--skip-git-repo-check", "--sandbox", codexSandbox(t)}, codexConfig(t, windowsSandbox)...)
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	if t.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+t.Effort)
	}
	if t.Session != "" {
		args = append(args, "resume", t.Session)
	}
	for _, p := range t.Pictures {
		args = append(args, "--image="+p)
	}
	return append(args, "-")
}

func runCodexExec(ctx context.Context, t Turn, sink Sink) (Result, error) {
	c, err := startTool(ctx, t, codexExecArgs(t, codexNeedsWindowsSandbox()), nil)
	if err != nil {
		return Result{}, err
	}
	c.in.send(t.Prompt)
	c.in.close()
	p := codexExec{sink: sink, res: Result{Session: t.Session}}
	readErr := c.each(func(line []byte) {
		p.line(line)
		c.idle(p.done)
	})
	waitErr := c.wait()
	switch {
	case ctx.Err() != nil:
		return p.res, ctx.Err()
	case p.failure != "":
		return p.res, failed(Codex, p.failure, false)
	case p.done:
		return p.res, nil
	case waitErr != nil:
		if t.Session != "" && strings.Contains(waitErr.Error(), "no rollout found") {
			return Result{}, errGone
		}
		return p.res, failed(Codex, waitErr.Error(), false)
	case readErr != nil:
		return p.res, readErr
	}
	return p.res, fmt.Errorf("%s ended without finishing its turn", displayName(Codex))
}

type codexExec struct {
	sink    Sink
	res     Result
	failure string
	done    bool
}

func (p *codexExec) line(line []byte) {
	var e struct {
		Type    string `json:"type"`
		Thread  string `json:"thread_id"`
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
		Item struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Command string `json:"command"`
			Message string `json:"message"`
			Query   string `json:"query"`
			Tool    string `json:"tool"`
			Status  string `json:"status"`
			Changes []struct {
				Path string `json:"path"`
				Kind string `json:"kind"`
			} `json:"changes"`
		} `json:"item"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch e.Type {
	case "thread.started":
		p.res.Session = e.Thread
	case "turn.completed":
		p.done, p.failure = true, "" // earlier errors were retried successfully
	case "turn.failed":
		p.failure = e.Error.Message
		if p.failure == "" {
			p.failure = "ChatGPT's turn failed"
		}
	case "error":
		p.failure = e.Message
	case "item.started":
		if e.Item.Type == "command_execution" {
			p.sink("tool", "Run  "+e.Item.Command)
		}
	case "item.completed":
		switch e.Item.Type {
		case "agent_message":
			p.res.Text = e.Item.Text
			p.sink("text", e.Item.Text)
		case "command_execution":
			if e.Item.Status == "declined" {
				p.sink("tool", "Not allowed: "+e.Item.Command)
			}
		case "file_change":
			for _, c := range e.Item.Changes {
				if e.Item.Status == "failed" {
					p.sink("tool", "Edit failed  "+c.Path)
					continue
				}
				p.res.Files = merge(p.res.Files, []string{c.Path})
				p.sink("tool", "Edit ("+c.Kind+")  "+c.Path)
			}
		case "web_search":
			p.sink("tool", "Search  "+e.Item.Query)
		case "mcp_tool_call", "tool_call":
			p.sink("tool", "Tool  "+e.Item.Tool)
		case "error":
			p.sink("tool", "Note: "+e.Item.Message)
		}
	}
}
