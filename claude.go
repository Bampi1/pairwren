package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// claudeArgs never includes prompt text: prompts go through stdin, so nothing a
// user or model writes can reach a command line.
func claudeArgs(t Turn) []string {
	args := []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--include-partial-messages", "--verbose"}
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
	if t.Session != "" {
		args = append(args, "--resume", t.Session)
	}
	return args
}

// leanEnv keeps Claude Code from loading what a step does not need. A long
// conversation is summed up earlier, because all of it is read at each request.
func leanEnv() []string {
	return append(os.Environ(), "ENABLE_CLAUDEAI_MCP_SERVERS=false", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_AUTO_COMPACT_WINDOW=120000")
}

const claudeUsage = `{"type":"control_request","request_id":"2","request":{"subtype":"get_usage","skip_behaviors":true}}`

func runClaude(ctx context.Context, t Turn, sink Sink) (Result, error) {
	first, err := claudeInput(t.Prompt, t.Pictures)
	if err != nil {
		return Result{}, err
	}
	var env []string
	if !t.Extras {
		env = leanEnv()
	}
	c, err := startTool(ctx, t, claudeArgs(t), env)
	if err != nil {
		return Result{}, err
	}
	p := claudeParser{sink: sink, typist: typist{sink: sink}, res: Result{Session: t.Session}}
	c.in.send(first)
	t.live(func(m message) bool {
		line, err := claudeInput(m.text, m.pictures)
		return err == nil && c.in.send(line)
	})
	finishing := false
	readErr := c.each(func(line []byte) {
		if l, answered := claudeLimit(line); answered {
			if l != nil {
				sink.json("usage", l)
			}
			c.in.close()
			return
		}
		p.line(line)
		if p.done && !finishing {
			// A message that came just before this is answered next. Claude Code
			// takes what is waiting before it ends.
			finishing = true
			t.live(nil)
			c.in.send(claudeUsage)
			time.AfterFunc(answerFor, c.in.close)
		}
		c.idle(p.done && !p.working)
	})
	t.live(nil)
	waitErr := c.wait()
	switch {
	case ctx.Err() != nil:
		return p.res, ctx.Err()
	case t.Session != "" && !p.done || p.failure != "":
		text := p.failure + " " + c.stderr.String()
		if t.Session != "" && strings.Contains(text, "No conversation found") {
			return Result{}, errGone
		}
		if p.failure != "" {
			return p.res, failed(Claude, p.failure, p.limited)
		}
	}
	switch {
	case p.done:
		return p.res, nil
	case waitErr != nil:
		return p.res, failed(Claude, waitErr.Error(), p.limited)
	case readErr != nil:
		return p.res, readErr
	}
	return p.res, fmt.Errorf("%s ended without finishing its turn", displayName(Claude))
}

type claudeParser struct {
	sink    Sink
	typist  typist
	res     Result
	failure string
	limited bool
	done    bool // there is a result
	working bool // it is on something, which can also be after a first result

	// What it is in the middle of.
	text  strings.Builder
	input strings.Builder // of a tool that writes a file, as unfinished JSON
	file  bool
}

func (p *claudeParser) addFile(f string) { p.res.Files = merge(p.res.Files, []string{f}) }

func (p *claudeParser) line(line []byte) {
	var e struct {
		Type    string          `json:"type"`
		Parent  *string         `json:"parent_tool_use_id"`
		Session string          `json:"session_id"`
		IsError bool            `json:"is_error"`
		Subtype string          `json:"subtype"`
		Result  string          `json:"result"`
		Errors  []string        `json:"errors"`
		Message json.RawMessage `json:"message"`
		Event   json.RawMessage `json:"event"`
		Denials []struct {
			Tool string `json:"tool_name"`
		} `json:"permission_denials"`
		Limits struct {
			Status  string `json:"status"`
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
	p.working = e.Type != "result" && (p.working || e.Type == "assistant" || e.Type == "stream_event")
	switch e.Type {
	case "system":
		if e.Subtype == "init" && e.Session != "" {
			p.res.Session = e.Session // known early, so that a stopped step can be continued
		}
	case "rate_limit_event":
		p.limited = e.Limits.Status == "rejected"
		if w := e.Limits.Windows.FiveHour; w != nil {
			p.sink.json("limit", Limit{Percent: w.Used * 100, Resets: w.Resets})
		}
	case "stream_event":
		if e.Parent == nil {
			p.partial(e.Event)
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
		// There can be a second one, when a message came in at the last moment.
		p.done, p.failure = true, ""
		p.res.Session = e.Session
		p.res.Text = strings.TrimSpace(p.res.Text + "\n\n" + e.Result)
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

// partial follows a message or a file while Claude writes it.
func (p *claudeParser) partial(raw json.RawMessage) {
	var e struct {
		Type  string `json:"type"`
		Block struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta struct {
			Text string `json:"text"`
			JSON string `json:"partial_json"`
		} `json:"delta"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	switch e.Type {
	case "content_block_start":
		p.text.Reset()
		p.input.Reset()
		p.file = e.Block.Name == "Write" || e.Block.Name == "Edit"
	case "content_block_delta":
		if e.Delta.Text != "" {
			p.text.WriteString(e.Delta.Text)
			p.typist.show(func() Typing { return Typing{Text: p.text.String()} })
		} else if p.file && e.Delta.JSON != "" {
			p.input.WriteString(e.Delta.JSON)
			p.typist.show(func() Typing { return writing(p.input.String()) })
		}
	}
}

var (
	pathSoFar    = regexp.MustCompile(`"file_path"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	contentSoFar = regexp.MustCompile(`"(?:content|new_string)"\s*:\s*"`)
)

// writing reads the unfinished JSON of a tool that writes a file.
func writing(raw string) Typing {
	var t Typing
	if m := pathSoFar.FindStringSubmatch(raw); m != nil {
		t.File = unescape(m[1])
	}
	if at := contentSoFar.FindStringIndex(raw); at != nil {
		body := raw[at[1]:]
		t.Lines = strings.Count(strings.ReplaceAll(body, `\\`, ""), `\n`) + 1
		t.Tail = lastLines(unescape(lastPart(body, 2000)), 7)
	}
	return t
}

// lastPart cuts escaped text without cutting an escape in two.
func lastPart(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if i := strings.Index(s[len(s)-n:], `\n`); i >= 0 {
		return s[len(s)-n+i:]
	}
	return ""
}

func lastLines(s string, n int) string {
	l := strings.Split(s, "\n")
	return strings.Join(l[max(0, len(l)-n):], "\n")
}

// unescape reads the inside of a JSON string that may stop anywhere.
func unescape(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			break // the end of the value
		}
		if s[i] != '\\' {
			out.WriteByte(s[i])
			continue
		}
		if i++; i >= len(s) {
			break
		}
		switch s[i] {
		case 'n':
			out.WriteByte('\n')
		case 't':
			out.WriteByte('\t')
		case 'u':
			if i+4 < len(s) {
				if r, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil && (r < 0xD800 || r > 0xDFFF) {
					out.WriteRune(rune(r))
				}
			}
			i += 4
		case 'r', 'b', 'f':
		default:
			out.WriteByte(s[i])
		}
	}
	return strings.ToValidUTF8(out.String(), "")
}
