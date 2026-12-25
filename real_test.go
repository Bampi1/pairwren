package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// openAI stands in for OpenAI's servers, so that the real Codex can be tested
// without an account.
type openAI struct {
	answer func(asked) []map[string]any // what the model does next, nil for "limit reached"

	mu  sync.Mutex
	all []asked
}

// asked is one request from Codex.
type asked struct {
	tools    []string
	done     int      // commands it has run since the user's last message
	results  []string // what those commands gave
	said     []string // by the user
	pictures int
	model    string
	effort   string
	size     int
}

func (o *openAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fmt.Fprint(w, `{"models":[],"data":[]}`)
		return
	}
	var in struct {
		Model     string `json:"model"`
		Reasoning struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
		Tools []struct{ Name string } `json:"tools"`
		Input []struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
			Output  json.RawMessage `json:"output"`
		} `json:"input"`
	}
	var raw json.RawMessage
	json.NewDecoder(r.Body).Decode(&raw)
	json.Unmarshal(raw, &in)
	a := asked{model: in.Model, effort: in.Reasoning.Effort, size: len(raw), pictures: strings.Count(string(raw), "data:image/")}
	for _, t := range in.Tools {
		a.tools = append(a.tools, t.Name)
	}
	for _, i := range in.Input {
		if strings.HasSuffix(i.Type, "_output") {
			a.done++
			a.results = append(a.results, string(i.Output))
		}
		var parts []struct{ Text string }
		if i.Role == "user" && json.Unmarshal(i.Content, &parts) == nil {
			for _, p := range parts {
				a.said = append(a.said, p.Text)
				if strings.HasPrefix(p.Text, "Step ") {
					a.done, a.results = 0, nil
				}
			}
		}
	}
	o.mu.Lock()
	o.all = append(o.all, a)
	o.mu.Unlock()
	items := o.answer(a)
	if items == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintf(w, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"plus","resets_at":%d}}`, time.Now().Add(time.Hour).Unix())
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind string, v map[string]any) {
		v["type"] = kind
		raw, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
		w.(http.Flusher).Flush()
	}
	event("response.created", map[string]any{"response": map[string]any{"id": "r1"}})
	for _, item := range items {
		if item["type"] == "message" {
			event("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"type": "message", "role": "assistant", "id": "m1", "content": []any{}}})
			for _, word := range strings.SplitAfter(item["text"].(string), " ") {
				event("response.output_text.delta", map[string]any{"item_id": "m1", "output_index": 0, "content_index": 0, "delta": word})
				time.Sleep(20 * time.Millisecond)
			}
			item = map[string]any{"type": "message", "role": "assistant", "id": "m1", "content": []any{map[string]any{"type": "output_text", "text": item["text"]}}}
		}
		event("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	}
	event("response.completed", map[string]any{"response": map[string]any{"id": "r1", "usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}})
}

func says(text string) []map[string]any {
	return []map[string]any{{"type": "message", "text": text}}
}

// runs makes Codex run a command with the tool it has for that.
func (a asked) runs(command string) []map[string]any {
	name, key := "shell_command", "command"
	if slices.Contains(a.tools, "exec_command") {
		name, key = "exec_command", "cmd"
	}
	args, _ := json.Marshal(map[string]string{key: command})
	return []map[string]any{{"type": "function_call", "id": fmt.Sprint("f", a.done), "call_id": fmt.Sprint("c", a.done), "name": name, "arguments": string(args)}}
}

// Uses the real Codex. Run with PAIRWREN_REAL_CODEX=1 where it is installed.
func TestRealCodex(t *testing.T) {
	if os.Getenv("PAIRWREN_REAL_CODEX") == "" {
		t.Skip("set PAIRWREN_REAL_CODEX to run")
	}
	api := &openAI{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	home := t.TempDir()
	write(t, home, map[string]string{"config.toml": "model_provider = \"mock\"\nmodel = \"gpt-5.6\"\n[model_providers.mock]\nname = \"mock\"\nbase_url = \"" + srv.URL + "/v1\"\nwire_api = \"responses\"\nenv_key = \"PAIRWREN_MOCK_KEY\"\n"})
	t.Setenv("CODEX_HOME", home)
	t.Setenv("PAIRWREN_MOCK_KEY", "x")
	dir := t.TempDir()

	type seen struct {
		mu     sync.Mutex
		lines  []string
		typing []Typing
	}
	step := func(turn Turn, onTool func(string), run Runner) (Result, *seen, error) {
		t.Helper()
		turn.Agent, turn.Dir = Codex, dir
		s := &seen{}
		start := time.Now()
		res, err := run(bg, turn, func(kind, text string) {
			s.mu.Lock()
			if kind == "typing" {
				var v Typing
				json.Unmarshal([]byte(text), &v)
				s.typing = append(s.typing, v)
			} else {
				s.lines = append(s.lines, kind+": "+text)
			}
			s.mu.Unlock()
			if kind == "tool" && onTool != nil {
				onTool(text)
			}
		})
		t.Logf("%.1f s, %v\n%s", time.Since(start).Seconds(), err, strings.Join(s.lines, "\n"))
		for _, r := range api.all[len(api.all)-1].results {
			t.Logf("gave %.600s", r)
		}
		return res, s, err
	}

	// It edits a file, runs a command and reports.
	api.answer = func(a asked) []map[string]any {
		switch a.done {
		case 0:
			return a.runs("apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: page.html\n+<h1>hello</h1>\n*** End Patch\nEOF")
		case 1:
			return a.runs("echo made > made.txt")
		}
		return says("I made the page you asked for.\n\nSHOW PAGE: page.html")
	}
	res, s, err := step(Turn{Prompt: "Step one", Write: true, Effort: "high"}, nil, runCodexServer)
	if err != nil || res.Session == "" || res.Text != "I made the page you asked for.\n\nSHOW PAGE: page.html" || len(res.Files) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := read(t, dir); !strings.Contains(got["page.html"], "hello") || got["made.txt"] == "" {
		t.Errorf("%q", got)
	}
	if !slices.ContainsFunc(s.typing, func(v Typing) bool { return strings.HasPrefix(v.Text, "I made") }) {
		t.Errorf("no typing: %+v", s.typing)
	}
	if a := api.all[0]; a.effort != "high" || a.size > 45_000 {
		t.Errorf("effort %q, %d bytes, tools %q", a.effort, a.size, a.tools)
	}
	t.Logf("a request has %d bytes, tools %q", api.all[0].size, api.all[0].tools)
	session := res.Session

	// It goes on in the same session, sees a picture, and hears a message in the
	// middle. It may not change files here.
	picture := filepath.Join(t.TempDir(), "p.png")
	os.WriteFile(picture, testPNG(color.White), 0o600)
	wait := "sleep 2; echo no > denied.txt"
	api.answer = func(a asked) []map[string]any {
		if a.done == 0 {
			return a.runs(wait)
		}
		if strings.Contains(strings.Join(a.said, "\n"), "BANANA") {
			return says("Heard it.")
		}
		return says("Heard nothing.")
	}
	at := len(api.all)
	var live func(message) bool
	var once sync.Once
	res, _, err = step(Turn{Prompt: "Step two", Session: session, Pictures: []string{picture}, Live: func(f func(message) bool) {
		if f != nil {
			live = f
		}
	}, Missed: func(message) { t.Error("the message was missed") }}, func(string) {
		once.Do(func() {
			if !live(message{text: "Say BANANA"}) {
				t.Error("nobody there")
			}
		})
	}, runCodexServer)
	if err != nil || res.Text != "Heard it." || res.Session != session {
		t.Errorf("%+v %v", res, err)
	}
	if a := api.all[at]; a.pictures != 1 || !slices.Contains(a.said, "Step one") {
		t.Errorf("%+v", a)
	}
	if _, bad := read(t, dir)["denied.txt"]; bad {
		t.Error("it changed a file in a step that only reads")
	}

	if _, _, err = step(Turn{Prompt: "Step x", Session: "01999999-0000-7000-8000-000000000000"}, nil, runCodexServer); !errors.Is(err, errGone) {
		t.Error("a session that is gone:", err)
	}
	api.answer = func(asked) []map[string]any { return nil }
	var limit limitError
	if _, _, err = step(Turn{Prompt: "Step y"}, nil, runCodexServer); !errors.As(err, &limit) {
		t.Error("the limit:", err)
	}
	api.answer = func(asked) []map[string]any { return says("From exec.") }
	if res, _, err = step(Turn{Prompt: "Step z", Session: session, Pictures: []string{picture}}, nil, runCodexExec); err != nil || res.Text != "From exec." {
		t.Errorf("%+v %v", res, err)
	}
}
