package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// restart is the app after it was closed and opened again.
func restart(t *testing.T, e *Engine, r Runner) *Engine {
	t.Helper()
	if e.pictures != nil {
		e.pictures.close()
	}
	next := withStores(t, r)
	next.chats, next.undo = e.chats, e.undo
	return next
}

func withChats(t *testing.T, f *fake) (*Engine, Settings) {
	t.Helper()
	s := defaultSettings()
	s.Dir = t.TempDir()
	e := withStores(t, f.builds(s.Dir))
	e.chats = &chatStore{filepath.Join(t.TempDir(), "chats")}
	return e, s
}

func types(all []Event) []string {
	var out []string
	for _, ev := range all {
		out = append(out, ev.Type)
	}
	return out
}

func TestConversationIsKept(t *testing.T) {
	f := &fake{replies: []string{"Built.\nSHOW PICTURE: art.png\nNEXT: Add sound", "VERDICT: APPROVED"}}
	e, s := withChats(t, f)
	put(s.Dir, "art.png", string(testPNG(color.Black)))
	id, _ := e.pictures.add(testPNG(color.White), false)
	if err := e.Start(s, "make  a thing\nwith details", Attached{Pictures: []string{id}}); err != nil {
		t.Fatal(err)
	}
	finish(t, e)
	was := history(e)
	if want := []string{"user", "step", "text", "picture", "stepEnd", "step", "text", "stepEnd", "runEnd"}; !slices.Equal(types(was), want) {
		t.Fatal(types(was))
	}

	f.replies = append(f.replies, "blue now", "VERDICT: APPROVED")
	e = restart(t, e, f.builds(s.Dir))
	all := e.chats.list()
	if len(all) != 1 || all[0].Title != "make a thing" || all[0].Dir != s.Dir || e.currentChat() != "" {
		t.Fatalf("%+v", all)
	}
	if _, err := e.OpenChat(all[0].ID); err != nil {
		t.Fatal(err)
	}
	now := history(e)
	if now[0].Type != "clear" || e.currentChat() != all[0].ID {
		t.Error(now[0])
	}
	if now = now[1:]; len(now) != len(was) {
		t.Fatalf("%v", types(now))
	}
	for i := range now {
		a, b := was[i], now[i]
		if a.Old || !b.Old {
			t.Errorf("%s: old %v, then %v", a.Type, a.Old, b.Old)
		}
		a.Seq, b.Seq, b.Old = 0, 0, false
		x, _ := json.Marshal(a)
		if y, _ := json.Marshal(b); string(x) != string(y) {
			t.Errorf("%s became %s", x, y)
		}
		for _, p := range b.Pictures {
			if file, _, ok := e.pictures.find(p); !ok {
				t.Error("a picture is gone")
			} else if raw, _ := os.ReadFile(file); !strings.HasPrefix(string(raw), "\x89PNG") {
				t.Error("a picture is broken")
			}
		}
	}
	if len(now[0].Pictures) != 1 || len(now[3].Pictures) != 1 {
		t.Error("no pictures to check")
	}

	// It goes on where it was.
	if end := runToEnd(t, e, s); !end.OK || f.turns[2].Session != "claude-session" || f.turns[3].Session != "codex-session" {
		t.Errorf("%+v %+v", end, f.turns[2:])
	}
	if all = e.chats.list(); len(all) != 1 {
		t.Errorf("%d conversations", len(all))
	}
	if saved, _ := e.chats.events(all[0].ID); len(saved) != len(was)+8 {
		t.Error(types(saved))
	}

	// Another folder is another conversation.
	e.Moved(s.Dir)
	if e.currentChat() == "" {
		t.Error("the same folder ended the conversation")
	}
	e.Moved(t.TempDir())
	if e.currentChat() != "" || !slices.Equal(types(history(e)), []string{"clear"}) {
		t.Error("another folder did not end the conversation")
	}
	runToEnd(t, e, s)
	if all = e.chats.list(); len(all) != 2 || f.turns[4].Session != "" {
		t.Errorf("%d conversations", len(all))
	}

	// Deleting.
	first, second := all[1].ID, all[0].ID
	if e.currentChat() != second && e.currentChat() != first {
		t.Error(e.currentChat())
	}
	for _, bad := range []string{"", "..", "../undo", first + "/.."} {
		if e.DeleteChat(bad) == nil {
			t.Errorf("deleted %q", bad)
		}
	}
	for _, c := range all {
		if err := e.DeleteChat(c.ID); err != nil {
			t.Error(err)
		}
	}
	if len(e.chats.list()) != 0 || e.currentChat() != "" || !slices.Equal(types(history(e)), []string{"clear"}) {
		t.Error("not deleted")
	}
	if _, err := e.OpenChat(first); err == nil {
		t.Error("opened a deleted conversation")
	}
}

func TestConversationCutOff(t *testing.T) {
	f := &fake{replies: []string{"half a j"}}
	e, s := withChats(t, f)
	runToEnd(t, e, s)
	id := e.currentChat()
	file := filepath.Join(e.chats.folder(id), "events.jsonl")
	raw, _ := os.ReadFile(file)
	lines := strings.Split(string(raw), "\n")
	os.WriteFile(file, []byte(strings.Join(lines[:4], "\n")+"\n"+`{"type":"te`), 0o600) // the PC lost power

	// The tools have forgotten their sessions too.
	gone := &fake{}
	run := func(ctx context.Context, x Turn, sink Sink) (Result, error) {
		if x.Session != "" {
			return Result{}, errGone
		}
		return gone.builds(s.Dir)(ctx, x, sink)
	}
	e = restart(t, e, run)
	if _, err := e.OpenChat(id); err != nil {
		t.Fatal(err)
	}
	if got := types(history(e)); !slices.Equal(got, []string{"clear", "user", "step", "text", "runEnd"}) || last(e).Text != cutShort || last(e).OK {
		t.Error(got, last(e))
	}
	if err := e.Start(s, "go on", Attached{}); err != nil {
		t.Fatal(err)
	}
	finish(t, e)
	if p := gone.turns[0].Prompt; !strings.Contains(p, "that session is no longer available") || !strings.Contains(p, "The user: make a thing") || !strings.Contains(p, "Claude: half a j") || strings.Contains(p, "The user: go on") {
		t.Error(p)
	}
	// The new line starts after the broken one, so nothing else is lost.
	if saved, _ := e.chats.events(id); saved[len(saved)-1].Type != "runEnd" || !slices.ContainsFunc(saved, func(ev Event) bool { return ev.Text == "go on" }) {
		t.Error(types(saved))
	}
}

func TestOldConversationsMakeRoom(t *testing.T) {
	cs := &chatStore{t.TempDir()}
	for i := range keepChats + 3 {
		c := chat{ID: fmt.Sprintf("20260101-000000-a%05d", i), Dir: "x", Updated: int64(i) * 1000}
		cs.save(&c)
	}
	c := cs.begin("dir", Event{Files: []string{"attachments/data.csv"}})
	all := cs.list()
	if len(all) != keepChats || all[0].ID != c.ID || all[0].Title != "data.csv" || all[len(all)-1].Updated != 4000 {
		t.Errorf("%d, first %+v, last %+v", len(all), all[0], all[len(all)-1])
	}
	if titleOf(Event{Text: strings.Repeat("å", 200)}) != strings.Repeat("å", 78)+"…" || titleOf(Event{}) != "Picture" {
		t.Error("titles")
	}
	os.WriteFile(filepath.Join(cs.folder(all[0].ID), "chat.json"), []byte("{"), 0o600)
	if len(cs.list()) != keepChats-1 {
		t.Error("a broken one is still listed")
	}
}

func TestChatsAPI(t *testing.T) {
	e, s := withChats(t, &fake{})
	srv := newServer(e, filepath.Join(t.TempDir(), "s.json"))
	srv.save(s)
	call := func(method, path, body string) string {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Token", srv.token)
		w := httptest.NewRecorder()
		srv.handler().ServeHTTP(w, r)
		return strings.TrimSpace(w.Body.String())
	}
	if got := call("GET", "/api/chats", ""); got != `{"current":"","chats":[],"score":{"claude":0,"codex":0}}` {
		t.Error(got)
	}
	runToEnd(t, e, s)
	id := e.currentChat()
	other := s
	other.Dir = t.TempDir()
	raw, _ := json.Marshal(other)
	call("POST", "/api/settings", string(raw))
	if e.currentChat() != "" {
		t.Error("the conversation went along to another folder")
	}
	if got := call("POST", "/api/chats/open", `{"id":"`+id+`"}`); got != "true" || srv.dir() != s.Dir || e.currentChat() != id {
		t.Error(got, srv.dir())
	}
	if got := call("POST", "/api/chats/open", `{"id":"../x"}`); !strings.Contains(got, "no such conversation") {
		t.Error(got)
	}
	if got := call("POST", "/api/chats/delete", `{"id":"`+id+`"}`); got != "true" || len(e.chats.list()) != 0 {
		t.Error(got)
	}
}

func TestTypingIsNotKept(t *testing.T) {
	step := make(chan bool)
	e := newEngine(func(_ context.Context, x Turn, sink Sink) (Result, error) {
		sink.json("typing", Typing{Text: "Hello\nVERDICT: APP"})
		<-step
		sink.json("typing", Typing{File: filepath.Join(x.Dir, "a.html"), Lines: 3})
		<-step
		sink("text", "Hello")
		<-step
		return Result{Text: "Hello"}, nil
	})
	s := defaultSettings()
	s.Dir, s.Mode, s.Rounds = t.TempDir(), "build", 0
	if err := e.Start(s, "x", Attached{}); err != nil {
		t.Fatal(err)
	}
	now := func(want ...Typing) {
		t.Helper()
		for range 400 {
			if _, got := e.since(0); slices.Equal(got, want) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		_, got := e.since(0)
		t.Fatalf("%+v instead of %+v", got, want)
	}
	now(Typing{Agent: Claude, Text: "Hello"})
	step <- true
	now(Typing{Agent: Claude, File: "a.html", Lines: 3})
	step <- true
	now()
	step <- true
	finish(t, e)
	if got := types(history(e)); !slices.Equal(got, []string{"user", "step", "text", "stepEnd", "runEnd"}) {
		t.Error(got)
	}
}
