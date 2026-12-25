package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// chat is a conversation on this PC: a folder with chat.json, the transcript in
// events.jsonl, and its pictures.
type chat struct {
	ID       string            `json:"id"`
	Title    string            `json:"title"`
	Dir      string            `json:"dir"`
	Updated  int64             `json:"updated"` // milliseconds since 1970
	Sessions map[string]string `json:"sessions,omitempty"`
	Later    []string          `json:"later,omitempty"`
	Page     string            `json:"page,omitempty"`
}

type chatStore struct{ dir string }

const keepChats = 100

var chatID = regexp.MustCompile(`^\d{8}-\d{6}-[a-z0-9]{6}$`)

func (cs *chatStore) folder(id string) string { return filepath.Join(cs.dir, id) }

func (cs *chatStore) list() []chat {
	out := []chat{}
	folders, _ := os.ReadDir(cs.dir)
	for _, f := range folders {
		if c, err := cs.info(f.Name()); err == nil {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b chat) int { return int(b.Updated/1000 - a.Updated/1000) })
	return out
}

func (cs *chatStore) info(id string) (chat, error) {
	var c chat
	if !chatID.MatchString(id) {
		return c, errors.New("There is no such conversation.")
	}
	raw, err := os.ReadFile(filepath.Join(cs.folder(id), "chat.json"))
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil || c.ID != id {
		return c, errors.New("This conversation can no longer be read.")
	}
	return c, nil
}

func (cs *chatStore) save(c *chat) {
	raw, err := json.Marshal(c)
	if err != nil || os.MkdirAll(cs.folder(c.ID), 0o700) != nil {
		return
	}
	file := filepath.Join(cs.folder(c.ID), "chat.json")
	if os.WriteFile(file+".new", raw, 0o600) == nil {
		os.Rename(file+".new", file)
	}
}

func (cs *chatStore) begin(dir string, first Event) *chat {
	now := time.Now()
	c := &chat{ID: now.Format("20060102-150405-") + strings.ToLower(rand.Text()[:6]), Title: titleOf(first), Dir: dir, Updated: now.UnixMilli()}
	cs.save(c)
	if all := cs.list(); len(all) > keepChats {
		for _, old := range all[keepChats:] {
			cs.remove(old.ID)
		}
	}
	return c
}

func titleOf(first Event) string {
	line, _, _ := strings.Cut(strings.TrimSpace(first.Text), "\n")
	r := []rune(strings.Join(strings.Fields(line), " "))
	switch {
	case len(r) > 80:
		return strings.TrimSpace(string(r[:78])) + "…"
	case len(r) > 0:
		return string(r)
	case len(first.Files) > 0:
		return strings.TrimPrefix(first.Files[0], attachmentsDir+"/")
	}
	return "Picture"
}

func (cs *chatStore) add(c *chat, ev Event, pics *pictures) {
	if raw, err := json.Marshal(ev); err == nil {
		if f, err := os.OpenFile(filepath.Join(cs.folder(c.ID), "events.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err == nil {
			// The new line comes first, because the one before may be cut off.
			f.Write(append([]byte{'\n'}, raw...))
			f.Close()
		}
	}
	for _, id := range ev.Pictures {
		if pics != nil {
			pics.keep(id, filepath.Join(cs.folder(c.ID), "pictures"))
		}
	}
}

func (cs *chatStore) events(id string) ([]Event, error) {
	f, err := os.Open(filepath.Join(cs.folder(id), "events.jsonl"))
	if err != nil {
		return nil, errors.New("This conversation can no longer be read.")
	}
	defer f.Close()
	var out []Event
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var ev Event
		// The last line can be cut off, if the PC stopped suddenly.
		if line = bytes.TrimSpace(line); len(line) > 0 && json.Unmarshal(line, &ev) == nil && ev.Type != "" {
			out = append(out, ev)
		}
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			return out, err
		}
	}
}

func (cs *chatStore) remove(id string) error {
	if !chatID.MatchString(id) {
		return errors.New("There is no such conversation.")
	}
	return os.RemoveAll(cs.folder(id))
}

// keep saves an event. A conversation begins with the first message.
func (e *Engine) keep(ev Event) {
	if e.chats == nil || ev.Type == "limit" || e.chat == nil && ev.Type != "user" {
		return
	}
	if e.chat == nil {
		e.chat = e.chats.begin(e.dir, ev)
	}
	e.chats.add(e.chat, ev, e.pictures)
	if ev.Type == "user" || ev.Type == "runEnd" {
		e.chat.Updated = ev.At
		e.keepState()
	}
}

// keepState saves what is needed to go on with the conversation another day.
func (e *Engine) keepState() {
	if e.chats == nil || e.chat == nil {
		return
	}
	e.chat.Sessions, e.chat.Later, e.chat.Page = e.sessions, e.later, e.page
	e.chats.save(e.chat)
}

const cutShort = "Pairwren was closed before this was finished. Any file changes made so far are still in the folder."

// OpenChat shows an earlier conversation, ready to go on.
func (e *Engine) OpenChat(id string) (chat, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.chats == nil {
		return chat{}, errors.New("Conversations are not saved on this PC.")
	}
	if e.cancel != nil || e.undoing {
		return chat{}, errBusy
	}
	c, err := e.chats.info(id)
	if err != nil {
		return c, err
	}
	events, err := e.chats.events(id)
	if err != nil {
		return c, err
	}
	if e.pictures != nil {
		e.pictures.adopt(filepath.Join(e.chats.folder(id), "pictures"))
	}
	e.forget()
	open := Event{}
	end := func() {
		if open.Type != "" {
			e.place(Event{Type: "runEnd", At: open.At, Old: true, Text: cutShort})
		}
	}
	for _, ev := range events {
		switch ev.Type {
		case "user":
			end()
			open = ev
		case "runEnd":
			open = Event{}
		}
		ev.Old = true
		e.place(ev)
	}
	end()
	e.chat, e.dir, e.later, e.page = &c, c.Dir, c.Later, c.Page
	if c.Sessions != nil {
		e.sessions = c.Sessions
	}
	return c, nil
}

// DeleteChat removes a conversation for good. The project's files stay.
func (e *Engine) DeleteChat(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.chats == nil {
		return nil
	}
	if e.chat != nil && e.chat.ID == id {
		if e.cancel != nil || e.undoing {
			return errBusy
		}
		e.forget()
	}
	return e.chats.remove(id)
}

func (e *Engine) currentChat() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.chat == nil {
		return ""
	}
	return e.chat.ID
}

// recap tells an agent what was said before, for when its own session is gone.
func (e *Engine) recap() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	const most = 8000
	end := len(e.history)
	for end > 0 && e.history[end-1].Type != "user" {
		end-- // what belongs to this run is in the prompt already
	}
	var parts []string
	size := 0
	for i := end - 2; i >= 0; i-- {
		ev := e.history[i]
		who := ""
		switch ev.Type {
		case "user", "note", "answer":
			who = "The user"
		case "text":
			who = displayName(ev.Agent)
		}
		text := []rune(strings.TrimSpace(ev.Text))
		if who == "" || len(text) == 0 {
			continue
		}
		if len(text) > 1200 {
			text = append(text[:1200], []rune(" (shortened)")...)
		}
		if size += len(text); size > most {
			break
		}
		parts = append(parts, who+": "+string(text))
	}
	if parts == nil {
		return ""
	}
	slices.Reverse(parts)
	return "You have worked on this project before, but that session is no longer available. This is what was said:" + quote("Earlier", strings.Join(parts, "\n\n"))
}
