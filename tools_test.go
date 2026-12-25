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
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The test program also plays Claude Code, Codex and some browsers: a copy of it
// with one of their names acts like that tool, as far as Pairwren uses it.
func TestMain(m *testing.M) {
	playCamera(os.Args)
	how := os.Getenv("PAIRWREN_FAKE")
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe") {
	case Claude:
		os.Exit(fakeClaude(how))
	case Codex:
		os.Exit(fakeCodex(how))
	case "broken", "hanging", "blind", "good":
		os.Exit(fakeBrowser(filepath.Base(os.Args[0]), os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeTools(t *testing.T, how string) {
	t.Helper()
	dir := filepath.Dir(copies(t, both...)[0])
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PAIRWREN_FAKE", how)
}

// copies makes copies of the test program with these names.
func copies(t *testing.T, names ...string) (all []string) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		to := filepath.Join(dir, name)
		if filepath.Ext(self) == ".exe" {
			to += ".exe"
		}
		all = append(all, to)
		if os.Link(self, to) == nil {
			continue
		}
		raw, err := os.ReadFile(self)
		if err != nil || os.WriteFile(to, raw, 0o755) != nil {
			t.Fatal("no copy of the test program")
		}
	}
	return all
}

func lower(t *testing.T, v *time.Duration, to time.Duration) {
	was := *v
	*v = to
	t.Cleanup(func() { *v = was })
}

// input reads lines of JSON.
type input struct{ r *bufio.Reader }

func (in input) next() (map[string]any, bool) {
	line, err := in.r.ReadBytes('\n')
	if len(bytes.TrimSpace(line)) == 0 && err != nil {
		return nil, false
	}
	var m map[string]any
	if json.Unmarshal(line, &m) != nil {
		fmt.Fprintf(os.Stderr, "not JSON: %s", line)
		os.Exit(9)
	}
	return m, true
}

func say(v any) {
	raw, _ := json.Marshal(v)
	os.Stdout.Write(append(raw, '\n'))
}

type obj = map[string]any

func fakeClaude(how string) int {
	in := input{bufio.NewReader(os.Stdin)}
	said := func(m map[string]any) string {
		c := m["message"].(map[string]any)["content"].([]any)
		return fmt.Sprintf("%s+%d", c[0].(map[string]any)["text"], len(c)-1)
	}
	event := func(e obj) { say(obj{"type": "stream_event", "parent_tool_use_id": nil, "event": e}) }
	result := func(text string) {
		say(obj{"type": "result", "subtype": "success", "is_error": false, "result": text, "session_id": "s1"})
	}
	usage := func() {
		say(obj{"type": "control_response", "response": obj{"request_id": "2", "response": obj{"rate_limits": obj{"five_hour": obj{"utilization": 12}}}}})
	}
	first, _ := in.next()
	if slices.Contains(os.Args, "gone") {
		say(obj{"type": "result", "subtype": "error_during_execution", "is_error": true, "session_id": "gone"})
		fmt.Fprintln(os.Stderr, "No conversation found with session ID: gone")
		return 1
	}
	say(obj{"type": "system", "subtype": "init", "session_id": "s1"})
	switch how {
	case "crash":
		fmt.Fprintln(os.Stderr, "out of memory")
		return 3
	case "hang":
		time.Sleep(time.Minute)
	case "limit":
		say(obj{"type": "rate_limit_event", "rate_limit_info": obj{"status": "rejected", "unifiedWindows": obj{"five_hour": obj{"utilization": 1, "resetsAt": 5}}}})
		say(obj{"type": "result", "is_error": true, "result": "You've hit your session limit", "session_id": "s1"})
		return 1
	}
	event(obj{"type": "content_block_start", "content_block": obj{"type": "tool_use", "name": "Write"}})
	event(obj{"type": "content_block_delta", "delta": obj{"type": "input_json_delta", "partial_json": `{"file_path": "a.html", "content": "<h1>\n<p>\"x`}})
	say(obj{"type": "assistant", "parent_tool_use_id": nil, "message": obj{"content": []any{obj{"type": "tool_use", "name": "Write", "input": obj{"file_path": "a.html"}}}}})
	time.Sleep(80 * time.Millisecond) // the window sees the next one too
	event(obj{"type": "content_block_start", "content_block": obj{"type": "text"}})
	event(obj{"type": "content_block_delta", "delta": obj{"type": "text_delta", "text": "Hel"}})
	reply := "You said " + said(first)
	if how == "steer" {
		more, _ := in.next()
		reply += " and " + said(more)
	}
	say(obj{"type": "assistant", "parent_tool_use_id": nil, "message": obj{"content": []any{obj{"type": "text", "text": reply}}}})
	result(reply)
	switch how {
	case "late": // the message is there when the first answer ends
		more, _ := in.next()
		in.next() // the question about usage, which is answered at once
		usage()
		for range 4 { // longer than a tool may be quiet
			event(obj{"type": "content_block_start", "content_block": obj{"type": "text"}})
			time.Sleep(150 * time.Millisecond)
		}
		result("Late: " + said(more))
	case "mute": // does not answer, and ends when nobody talks to it any more
		io.Copy(io.Discard, in.r)
		return 0
	case "stuck": // does not end at all
		time.Sleep(time.Minute)
	}
	for {
		m, ok := in.next()
		if !ok {
			return 0
		}
		if m["type"] == "control_request" {
			usage()
		}
	}
}

func fakeCodex(how string) int {
	in := input{bufio.NewReader(os.Stdin)}
	if !slices.Contains(os.Args, "app-server") {
		text, _ := io.ReadAll(in.r)
		say(obj{"type": "thread.started", "thread_id": "e1"})
		say(obj{"type": "error", "message": "reconnecting"})
		say(obj{"type": "item.completed", "item": obj{"type": "file_change", "status": "completed", "changes": []any{obj{"path": "b.go", "kind": "add"}}}})
		say(obj{"type": "item.completed", "item": obj{"type": "agent_message", "text": "exec: " + strings.TrimSpace(string(text))}})
		say(obj{"type": "turn.completed"})
		return 0
	}
	if how == "noserver" {
		fmt.Fprintln(os.Stderr, "unrecognized subcommand 'app-server'")
		return 2
	}
	note := func(method string, params obj) { say(obj{"method": method, "params": params}) }
	said := func(m map[string]any) string {
		i := m["params"].(map[string]any)["input"].([]any)
		return fmt.Sprintf("%s+%d", i[0].(map[string]any)["text"], len(i)-1)
	}
	message := func(text string) {
		note("item/started", obj{"item": obj{"type": "agentMessage", "text": ""}})
		note("item/agentMessage/delta", obj{"delta": text[:3]})
		note("item/completed", obj{"item": obj{"type": "agentMessage", "text": text}})
	}
	reply, waiting := "", obj(nil)
	done := func() {
		note("turn/completed", obj{"turn": obj{"id": "turn1", "status": "completed"}})
		if waiting != nil {
			say(obj{"id": waiting["id"], "error": obj{"code": -32600, "message": "no active turn to steer"}})
		}
	}
	for {
		m, ok := in.next()
		if !ok {
			return 0
		}
		switch m["method"] {
		case "initialize":
			say(obj{"id": m["id"], "result": obj{}})
		case "thread/resume", "thread/start":
			p := m["params"].(map[string]any)
			if p["threadId"] == "gone" {
				say(obj{"id": m["id"], "error": obj{"code": -32600, "message": "no rollout found for thread id gone"}})
				continue
			}
			say(obj{"id": m["id"], "result": obj{"thread": obj{"id": fmt.Sprint(p["sandbox"], " ", p["approvalPolicy"], " ", p["model"])}}})
		case "turn/start":
			say(obj{"id": m["id"], "result": obj{"turn": obj{"id": "turn1"}}})
			note("turn/started", obj{"turn": obj{"id": "turn1"}})
			reply = fmt.Sprintf("You said %s with %v", said(m), m["params"].(map[string]any)["effort"])
			note("item/reasoning/summaryTextDelta", obj{"delta": "**Looking at the page**\nI will"})
			note("item/started", obj{"item": obj{"type": "commandExecution", "command": "cat a", "commandActions": []any{obj{"type": "read", "path": "a"}}}})
			note("item/completed", obj{"item": obj{"type": "commandExecution", "command": "cat a", "status": "completed"}})
			note("item/completed", obj{"item": obj{"type": "fileChange", "status": "completed", "changes": []any{obj{"path": "a.html", "kind": obj{"type": "add"}, "diff": "x"}}}})
			switch how {
			case "steer", "late": // it goes on when the message comes
			case "limit":
				note("turn/completed", obj{"turn": obj{"status": "failed", "error": obj{"message": "Try again later", "codexErrorInfo": "usageLimitExceeded"}}})
			case "asks":
				say(obj{"id": 99, "method": "item/commandExecution/requestApproval", "params": obj{}})
			case "hang":
			default:
				note("error", obj{"error": obj{"message": "stream lost"}, "willRetry": true})
				message(reply)
				done()
			}
		case "turn/steer":
			p := m["params"].(map[string]any)
			if how == "late" {
				waiting = m
				message(reply)
				done()
				continue
			}
			say(obj{"id": m["id"], "result": obj{"turnId": p["expectedTurnId"]}})
			message(reply + " and " + said(m))
			done()
		case "account/rateLimits/read":
			say(obj{"id": m["id"], "result": obj{"rateLimits": obj{"primary": obj{"usedPercent": 34, "windowDurationMins": 300, "resetsAt": 9}}}})
		case nil: // an answer to our question
			message(fmt.Sprint(reply, " and got ", m["error"] != nil))
			done()
		}
	}
}

// one runs a turn with the fake tools and returns what it reported.
func one(t *testing.T, x Turn) (Result, error, []string) {
	t.Helper()
	var seen []string
	x.Dir = t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := runCLI(ctx, x, func(kind, text string) { seen = append(seen, kind+" "+text) })
	return res, err, seen
}

func has(seen []string, want string) bool {
	return slices.ContainsFunc(seen, func(s string) bool { return strings.HasPrefix(s, want) })
}

func TestStep(t *testing.T) {
	fakeTools(t, "")
	pic := filepath.Join(t.TempDir(), "p.png")
	os.WriteFile(pic, []byte("\x89PNG\r\n\x1a\n"), 0o644)
	for _, x := range []struct {
		agent, session, text string
		seen                 []string
	}{
		{Claude, "s1", "You said hi+1", []string{`typing {"agent":"","file":"a.html","lines":2,"tail":"\u003ch1\u003e\n\u003cp\u003e\"x"}`, "tool Write  a.html", `typing {"agent":"","text":"Hel"}`, "text You said", `usage {"percent":12}`}},
		{Codex, "workspace-write never m1", "You said hi+1 with high", []string{`typing {"agent":"","doing":"Looking at the page"}`, "tool Read  a", "tool Edit (add)  a.html", "text You said", `usage {"percent":34,"resets":9}`}},
	} {
		res, err, seen := one(t, Turn{Agent: x.agent, Prompt: "hi", Pictures: []string{pic}, Write: true, Model: "m1", Effort: "high"})
		if err != nil || res.Text != x.text || res.Session != x.session || !slices.Equal(res.Files, []string{"a.html"}) {
			t.Errorf("%s: %+v %v", x.agent, res, err)
		}
		for _, want := range x.seen {
			if !has(seen, want) {
				t.Errorf("%s did not report %q, only\n%s", x.agent, want, strings.Join(seen, "\n"))
			}
		}
	}
}

func TestMessageInTheMiddleOfAStep(t *testing.T) {
	for _, how := range []string{"steer", "late"} {
		fakeTools(t, how)
		lower(t, &quietFor, 400*time.Millisecond)
		for _, agent := range both {
			var missed []message
			over := false
			res, err, _ := one(t, Turn{Agent: agent, Prompt: "hi", Missed: func(m message) { missed = append(missed, m) }, Live: func(send func(message) bool) {
				if over = send == nil; !over && !send(message{text: "make it blue"}) {
					t.Error("not taken")
				}
			}})
			want, back := "You said hi+0 and make it blue+0", 0
			if how == "late" && agent == Claude {
				want = "You said hi+0\n\nLate: make it blue+0"
			}
			if agent == Codex {
				if want = "You said hi+0 with <nil> and make it blue+0"; how == "late" {
					want, back = "You said hi+0 with <nil>", 1
				}
			}
			if err != nil || res.Text != want || len(missed) != back || !over {
				t.Errorf("%s %s: %q %v, missed %v, over %v", agent, how, res.Text, err, missed, over)
			}
		}
	}
}

func TestStepsThatGoWrong(t *testing.T) {
	try := func(how string, x Turn) (Result, error, []string) { fakeTools(t, how); return one(t, x) }
	for _, a := range both {
		if _, err, _ := try("", Turn{Agent: a, Session: "gone"}); err != errGone {
			t.Errorf("%s, session gone: %v", a, err)
		}
		_, err, _ := try("limit", Turn{Agent: a})
		var out limitError
		if !errors.As(err, &out) || out.agent != a {
			t.Errorf("%s, limit reached: %v", a, err)
		}
		fakeTools(t, "hang")
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		start := time.Now()
		res, err := runCLI(ctx, Turn{Agent: a, Dir: t.TempDir()}, func(string, string) {})
		if cancel(); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second || res.Session == "" {
			t.Errorf("%s, stopped: %v after %v, session %q", a, err, time.Since(start), res.Session)
		}
	}
	if _, err, _ := try("crash", Turn{Agent: Claude}); err == nil || err.Error() != "out of memory" {
		t.Error(err)
	}
	if res, err, _ := try("noserver", Turn{Agent: Codex, Prompt: "hi"}); err != nil || res.Text != "exec: hi" || res.Session != "e1" || !slices.Equal(res.Files, []string{"b.go"}) {
		t.Errorf("without the app server: %+v %v", res, err)
	}
	if res, err, _ := try("asks", Turn{Agent: Codex, Prompt: "hi"}); err != nil || res.Text != "You said hi+0 with <nil> and got true" {
		t.Errorf("Codex asked for something: %+v %v", res, err)
	}
	lower(t, &quietFor, 300*time.Millisecond)
	for _, how := range []string{"stuck", "mute"} {
		if how == "mute" {
			lower(t, &answerFor, 100*time.Millisecond)
			lower(t, &quietFor, 20*time.Second)
		}
		start := time.Now()
		if res, err, _ := try(how, Turn{Agent: Claude, Prompt: "hi"}); err != nil || res.Text != "You said hi+0" || time.Since(start) > 10*time.Second {
			t.Errorf("%s: %+v %v after %v", how, res, err, time.Since(start))
		}
	}
}

func TestClaudeParser(t *testing.T) {
	var seen []string
	p := claudeParser{sink: func(k, s string) { seen = append(seen, k+":"+s) }}
	for _, l := range []string{
		`{"type":"assistant","parent_tool_use_id":"x","message":{"content":[{"type":"text","text":"a helper"}]}}`,
		`{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"hi"},{"type":"tool_use","name":"Edit","input":{"file_path":"a.go"}}]}}`,
		`{"type":"result","is_error":false,"result":"done","session_id":"s1","permission_denials":[{"tool_name":"Bash"}]}`,
	} {
		p.line([]byte(l))
	}
	if !p.done || p.working || p.failure != "" || p.res.Text != "done" || p.res.Session != "s1" || !slices.Equal(p.res.Files, []string{"a.go"}) {
		t.Errorf("%+v", p)
	}
	if !slices.Equal(seen, []string{"text:hi", "tool:Edit  a.go", "tool:Not allowed: Bash"}) {
		t.Error(seen)
	}
}

func TestWriting(t *testing.T) {
	full := `{"file_path": "C:\\my \"x\"\\a.js", "content": "one\ntwo \\n still two\n\ttab \u00e5\u2028 \ud83d\ude00 end\nlast"}`
	for n := range len(full) { // whatever has arrived, it never fails or shows an escape
		if v := writing(full[:n]); strings.Contains(v.Tail, `\u`) || strings.Contains(v.File, `\\`) {
			t.Fatalf("%q gave %+v", full[:n], v)
		}
	}
	if v := writing(full); v.File != `C:\my "x"\a.js` || v.Lines != 4 || !strings.HasPrefix(v.Tail, "one\ntwo \\n still two\n\ttab å\u2028") || !strings.HasSuffix(v.Tail, "end\nlast") {
		t.Errorf("%+v", v)
	}
	long := writing(`{"file_path":"b","new_string":"` + strings.Repeat(`x\\\n`, 5000))
	if long.Lines != 5001 || strings.Count(long.Tail, "\n") != 6 || strings.HasPrefix(long.Tail, `\`) {
		t.Errorf("%+v", long)
	}
}

func TestCodexExecParser(t *testing.T) {
	p := codexExec{sink: func(string, string) {}}
	p.line([]byte(`{"type":"turn.failed","error":{"message":"no quota"}}`))
	if p.failure != "no quota" || p.done {
		t.Errorf("%+v", p)
	}
}
