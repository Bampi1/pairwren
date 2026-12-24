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
	"time"
)

const (
	Claude = "claude"
	Codex  = "codex"
)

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
}

// Result is what an agent hands back at the end of its turn.
type Result struct {
	Text    string
	Session string
	Files   []string
}

// Sink receives progress while a turn runs. kind is "text", "tool" or "limit",
// which comes with a Limit as JSON.
type Sink func(kind, text string)

// Runner runs a turn. Tests swap in a fake.
type Runner func(ctx context.Context, t Turn, sink Sink) (Result, error)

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

// buildArgs never includes prompt text: prompts go through stdin, so nothing a
// user or model writes can reach a command line.
func buildArgs(t Turn, windowsSandbox bool) []string {
	if t.Agent == Claude {
		args := []string{"-p", "--output-format", "stream-json", "--verbose"}
		// Every tool's description is sent again with each request the agent makes.
		// Connectors, skills and unused tools can be many times larger than the
		// work itself, so they are off unless the user wants them.
		tools := "Read,Grep,Glob"
		if t.Write {
			tools += ",Edit,Write"
			args = append(args, "--permission-mode", "acceptEdits")
			if t.AllowCommands {
				tools += ",Bash,PowerShell"
				args = append(args, "--allowedTools=Bash,PowerShell")
			}
		}
		if !t.Extras {
			args = append(args, "--strict-mcp-config", "--disable-slash-commands")
		}
		if t.Extras && t.Write {
			// Questions go through Pairwren, which can show them. See intro.
			args = append(args, "--disallowedTools=AskUserQuestion")
		} else {
			args = append(args, "--tools="+tools)
		}
		if t.Model != "" {
			args = append(args, "--model", t.Model)
		}
		if t.Effort != "" {
			args = append(args, "--effort", t.Effort)
		}
		if len(t.Pictures) > 0 {
			args = append(args, "--input-format", "stream-json")
		}
		if t.Session != "" {
			args = append(args, "--resume", t.Session)
		}
		return args
	}
	sandbox := "read-only"
	if t.Write {
		sandbox = "workspace-write"
	}
	args := []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", sandbox}
	if windowsSandbox {
		args = append(args, "-c", "windows.sandbox=unelevated")
	}
	if !t.Extras {
		args = append(args, "-c", "features.apps=false", "-c", "features.plugins=false", "-c", "model_auto_compact_token_limit=120000")
	}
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

// leanEnv keeps Claude Code from loading what a step does not need. A long
// conversation is summed up earlier, because all of it is read at each request.
func leanEnv() []string {
	return append(os.Environ(), "ENABLE_CLAUDEAI_MCP_SERVERS=false", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_AUTO_COMPACT_WINDOW=120000")
}

func runCLI(ctx context.Context, t Turn, sink Sink) (Result, error) {
	path, err := findAgent(t.Agent)
	if err != nil {
		return Result{}, err
	}
	cmd := exec.CommandContext(ctx, path, buildArgs(t, codexNeedsWindowsSandbox())...)
	cmd.Dir = t.Dir
	if t.Agent == Claude && !t.Extras {
		cmd.Env = leanEnv()
	}
	input := t.Prompt
	if t.Agent == Claude && len(t.Pictures) > 0 {
		if input, err = claudeInput(t.Prompt, t.Pictures); err != nil {
			return Result{}, err
		}
	}
	cmd.Stdin = strings.NewReader(input)
	var stderr tail
	cmd.Stderr = &stderr
	prepare(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	p := parser{agent: t.Agent, sink: sink}
	p.res.Session = t.Session
	readErr := p.read(stdout)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return p.res, ctx.Err()
	}
	if p.failure != "" {
		return p.res, errors.New(p.failure)
	}
	if waitErr != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return p.res, errors.New(msg)
		}
		return p.res, waitErr
	}
	if readErr != nil {
		return p.res, readErr
	}
	if !p.done {
		return p.res, fmt.Errorf("%s ended without finishing its turn", displayName(t.Agent))
	}
	return p.res, nil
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

type parser struct {
	agent   string
	sink    Sink
	res     Result
	failure string
	done    bool
}

func (p *parser) read(r io.Reader) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 && line[0] == '{' {
			if p.agent == Claude {
				p.claude(line)
			} else {
				p.codex(line)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (p *parser) addFile(f string) {
	if f == "" {
		return
	}
	for _, have := range p.res.Files {
		if have == f {
			return
		}
	}
	p.res.Files = append(p.res.Files, f)
}

func (p *parser) claude(line []byte) {
	var e struct {
		Type    string          `json:"type"`
		Parent  *string         `json:"parent_tool_use_id"`
		Session string          `json:"session_id"`
		IsError bool            `json:"is_error"`
		Subtype string          `json:"subtype"`
		Result  string          `json:"result"`
		Errors  []string        `json:"errors"`
		Message json.RawMessage `json:"message"`
		Denials []struct {
			Tool string `json:"tool_name"`
		} `json:"permission_denials"`
		Limits struct {
			Windows struct {
				FiveHour *struct {
					Used   float64 `json:"utilization"` // 0 to 1
					Resets int64   `json:"resetsAt"`
				} `json:"five_hour"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch e.Type {
	case "rate_limit_event":
		if w := e.Limits.Windows.FiveHour; w != nil {
			raw, _ := json.Marshal(Limit{Percent: w.Used * 100, Resets: w.Resets})
			p.sink("limit", string(raw))
		}
	case "assistant":
		if e.Parent != nil {
			return // a subagent's inner steps
		}
		var m struct {
			Content []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		}
		if json.Unmarshal(e.Message, &m) != nil {
			return
		}
		for _, c := range m.Content {
			switch c.Type {
			case "text":
				if strings.TrimSpace(c.Text) != "" {
					p.sink("text", c.Text)
				}
			case "tool_use":
				detail := ""
				for _, k := range []string{"file_path", "notebook_path", "command", "pattern", "query", "url", "description"} {
					if s, ok := c.Input[k].(string); ok && s != "" {
						detail = s
						break
					}
				}
				if c.Name == "Edit" || c.Name == "Write" || c.Name == "NotebookEdit" {
					p.addFile(detail)
				}
				p.sink("tool", strings.TrimSpace(c.Name+"  "+detail))
			}
		}
	case "result":
		p.done = true
		p.res.Session, p.res.Text = e.Session, e.Result
		if e.IsError {
			p.failure = e.Result
			if p.failure == "" {
				p.failure = strings.Join(e.Errors, "\n")
			}
			if p.failure == "" {
				p.failure = "Claude stopped with an error: " + e.Subtype
			}
		}
		for _, d := range e.Denials {
			p.sink("tool", "Not allowed: "+d.Tool)
		}
	}
}

func (p *parser) codex(line []byte) {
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
				p.addFile(c.Path)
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
