package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed ui/index.html
var page []byte

//go:embed ui/app.css
var styles []byte

//go:embed winres/icon.png
var icon []byte

//go:embed ui/app.js
var script []byte

// Server is the private link between the window and the engine. It listens on
// this computer only, and every request needs the token made at startup.
type Server struct {
	engine  *Engine
	token   string
	cfgPath string
	clients atomic.Int32

	mu       sync.Mutex
	settings Settings
}

func newServer(e *Engine, cfgPath string) *Server {
	b := make([]byte, 24)
	rand.Read(b)
	s := &Server{engine: e, token: hex.EncodeToString(b), cfgPath: cfgPath, settings: defaultSettings()}
	if raw, err := os.ReadFile(cfgPath); err == nil {
		saved := defaultSettings()
		if json.Unmarshal(raw, &saved) == nil && saved.validate() == nil {
			s.settings = saved
		}
	}
	return s
}

func (s *Server) save(v Settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings = v
	if raw, err := json.MarshalIndent(v, "", "  "); err == nil {
		os.MkdirAll(filepath.Dir(s.cfgPath), 0o700)
		os.WriteFile(s.cfgPath, raw, 0o600)
	}
}

func (s *Server) dir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.Dir
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	policy := "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; img-src 'self' blob:; frame-ancestors 'none'"
	if s.engine.previews != nil {
		policy += "; frame-src http://*.localhost:" + s.engine.previews.port
	}
	for path, file := range map[string]struct {
		kind string
		body []byte
	}{"/{$}": {"text/html", page}, "/app.css": {"text/css", styles}, "/app.js": {"text/javascript", script}} {
		body := bytes.ReplaceAll(file.body, []byte("{{version}}"), []byte(version))
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", file.kind+"; charset=utf-8")
			w.Header().Set("Content-Security-Policy", policy)
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Cache-Control", "no-cache")
			w.Write(body)
		})
	}
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(icon)
	})
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		reply(w, s.settings, nil)
	})
	mux.HandleFunc("POST /api/settings", func(w http.ResponseWriter, r *http.Request) {
		var in Settings
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in)
		if err == nil {
			err = in.validate()
		}
		if err == nil {
			s.save(in)
			s.engine.Moved(in.Dir)
		}
		reply(w, true, err)
	})
	mux.HandleFunc("POST /api/say", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text string
			Attached
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			reply(w, nil, err)
			return
		}
		if in.Text = strings.TrimSpace(in.Text); in.Text == "" && in.none() {
			reply(w, nil, errors.New("Type a message first."))
			return
		}
		reply(w, true, s.engine.Say(in.Text, in.Attached))
	})
	mux.HandleFunc("POST /api/picture", func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPictureBytes))
		if err != nil {
			reply(w, nil, errors.New("The picture is larger than 10 MB."))
			return
		}
		if s.engine.pictures == nil {
			reply(w, nil, errNoStore)
			return
		}
		id, err := s.engine.pictures.add(data, false)
		reply(w, map[string]string{"id": id}, err)
	})
	mux.HandleFunc("POST /api/file", func(w http.ResponseWriter, r *http.Request) {
		if s.engine.pictures == nil {
			reply(w, nil, errNoStore)
			return
		}
		id, name, err := s.engine.pictures.uploads.add(r.URL.Query().Get("name"), http.MaxBytesReader(w, r.Body, maxFileBytes+1))
		reply(w, map[string]string{"id": id, "name": name}, err)
	})
	mux.HandleFunc("GET /api/picture/{id}", func(w http.ResponseWriter, r *http.Request) {
		if s.engine.pictures == nil {
			http.NotFound(w, r)
			return
		}
		file, kind, ok := s.engine.pictures.find(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		// An agent may have written this file, so it cannot run or load anything.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeFile(w, r, file)
	})
	mux.HandleFunc("GET /api/undo", func(w http.ResponseWriter, r *http.Request) {
		out := struct {
			Available bool   `json:"available"`
			Redo      bool   `json:"redo"`
			Build     string `json:"build"`
		}{}
		if dir := s.dir(); dir != "" && s.engine.undo != nil {
			if c := s.engine.undo.load(dir); c != nil {
				out.Available, out.Redo, out.Build = true, c.Undone, c.ID
			}
		}
		reply(w, out, nil)
	})
	mux.HandleFunc("GET /api/changes", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.engine.Changes(r.Context(), s.dir(), r.URL.Query().Get("build"))
		reply(w, out, err)
	})
	mux.HandleFunc("GET /api/chats", func(w http.ResponseWriter, r *http.Request) {
		out := struct {
			Current string `json:"current"`
			Chats   []chat `json:"chats"`
			Score   Score  `json:"score"`
		}{Current: s.engine.currentChat(), Chats: []chat{}}
		if s.engine.chats != nil {
			out.Chats = s.engine.chats.list()
		}
		if s.engine.races != nil {
			out.Score = s.engine.races.read()
		}
		reply(w, out, nil)
	})
	mux.HandleFunc("POST /api/chats/{action}", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ ID string }
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in)
		switch {
		case err != nil:
		case r.PathValue("action") == "delete":
			err = s.engine.DeleteChat(in.ID)
		default:
			var c chat
			if c, err = s.engine.OpenChat(in.ID); err == nil {
				s.mu.Lock()
				now := s.settings
				s.mu.Unlock()
				now.Dir = c.Dir
				s.save(now)
			}
		}
		reply(w, true, err)
	})
	mux.HandleFunc("GET /api/preview", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.engine.Preview(r.Context(), s.dir(), r.URL.Query().Get("version"))
		reply(w, out, err)
	})
	mux.HandleFunc("GET /api/preview/stamp", func(w http.ResponseWriter, r *http.Request) {
		at, err := s.engine.site(s.dir(), r.URL.Query().Get("version"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, at.stamp(), nil)
	})
	mux.HandleFunc("POST /api/preview/net", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Version string
			On      bool
		}
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in)
		if err == nil {
			err = s.engine.Allow(s.dir(), in.Version, in.On)
		}
		reply(w, true, err)
	})
	mux.HandleFunc("POST /api/open", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Page, Version, URL string }
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&in)
		if err == nil {
			err = s.open(in.Page, in.Version, in.URL)
		}
		reply(w, true, err)
	})
	mux.HandleFunc("POST /api/undo/plan", func(w http.ResponseWriter, r *http.Request) {
		plan, err := s.engine.UndoPlan(r.Context(), s.dir())
		reply(w, plan, err)
	})
	mux.HandleFunc("POST /api/undo", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ ID string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil {
			reply(w, nil, err)
			return
		}
		reply(w, true, s.engine.Undo(s.dir(), in.ID))
	})
	mux.HandleFunc("GET /api/agents", func(w http.ResponseWriter, r *http.Request) { reply(w, agentStatuses(r.Context()), nil) })
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("POST /api/run", s.start)
	mux.HandleFunc("POST /api/stop", func(w http.ResponseWriter, r *http.Request) { s.engine.Stop(); reply(w, true, nil) })
	mux.HandleFunc("POST /api/reset", func(w http.ResponseWriter, r *http.Request) { reply(w, true, s.engine.Reset()) })
	mux.HandleFunc("POST /api/pick", func(w http.ResponseWriter, r *http.Request) {
		dir, err := pickFolder(s.dir())
		reply(w, map[string]string{"dir": dir}, err)
	})
	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Agent, Action string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil {
			reply(w, nil, err)
			return
		}
		command, err := setup(in.Agent, in.Action)
		reply(w, map[string]string{"command": command}, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			got := r.Header.Get("X-Token")
			if got == "" { // EventSource cannot send headers
				got = r.URL.Query().Get("t")
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// open shows something outside of the app: a link in the browser, one of the
// project's pages in the browser, or else the project's folder.
func (s *Server) open(page, version, link string) error {
	if link != "" {
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "mailto" {
			return errors.New("This is not a link to a website.")
		}
		return shellOpen(u.String(), "")
	}
	dir, err := s.engine.previewDir(s.dir(), version)
	if err != nil {
		return err
	}
	if page != "" {
		f, name, err := inProject(dir, page)
		if err != nil || !isPage(name) {
			return errors.New("This page is no longer in the project.")
		}
		f.Close()
		return shellOpen(filepath.Join(dir, filepath.FromSlash(name)), "")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return errors.New("The project folder is no longer there.")
	}
	return shellOpen(dir, "")
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Settings Settings `json:"settings"`
		Task     string   `json:"task"`
		Attached
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		reply(w, nil, err)
		return
	}
	in.Task = strings.TrimSpace(in.Task)
	in.Settings.Dir = strings.TrimSpace(in.Settings.Dir)
	if in.Task == "" && in.none() {
		reply(w, nil, errors.New("Type a message first."))
		return
	}
	if fi, err := os.Stat(in.Settings.Dir); err != nil || !fi.IsDir() || !filepath.IsAbs(in.Settings.Dir) {
		reply(w, nil, errors.New("Choose a project folder first."))
		return
	}
	in.Settings.Dir = filepath.Clean(in.Settings.Dir)
	for _, a := range both {
		if _, err := findAgent(a); err != nil {
			reply(w, nil, fmt.Errorf("%s is not installed yet. Use its Install button.", toolName(a)))
			return
		}
	}
	if err := s.engine.Start(in.Settings, in.Task, in.Attached); err != nil {
		reply(w, nil, err)
		return
	}
	s.save(in.Settings)
	reply(w, true, nil)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	s.clients.Add(1)
	defer s.clients.Add(-1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	seq, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
	wake, stop := s.engine.subscribe()
	defer stop()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	typing, again := "null", seq == 0
	for {
		events, now := s.engine.since(seq)
		for _, ev := range events {
			ev.Old = ev.Old || again
			raw, _ := json.Marshal(ev)
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Seq, raw)
			seq = ev.Seq
		}
		again = false
		// Only the latest state counts here, so it has no number and is not kept.
		if raw, _ := json.Marshal(now); string(raw) != typing {
			typing = string(raw)
			fmt.Fprintf(w, "data: {\"type\":\"typing\",\"now\":%s}\n\n", typing)
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		}
	}
}

type AgentStatus struct {
	Agent string `json:"agent"`
	State string `json:"state"` // missing, signedOut, ready
	Details
}

func agentStatuses(ctx context.Context) []AgentStatus {
	out := []AgentStatus{{Agent: Claude}, {Agent: Codex}}
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := findAgent(out[i].Agent)
			if err != nil {
				out[i].State = "missing"
				return
			}
			args := []string{"auth", "status"}
			if out[i].Agent == Codex {
				args = []string{"login", "status"}
			}
			ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, args...)
			prepare(cmd)
			cmd.Cancel = func() error { return killTree(cmd) }
			cmd.WaitDelay = 2 * time.Second
			out[i].State = "ready"
			if cmd.Run() != nil {
				out[i].State = "signedOut"
				return
			}
			// On an error the menu offers only the default, which always works.
			limit := make(chan *Limit, 1)
			go func() { limit <- readLimit(ctx, out[i].Agent) }()
			out[i].Details, _ = agentDetails(ctx, out[i].Agent, path)
			out[i].Limit = <-limit
		}()
	}
	wg.Wait()
	return out
}

// toolName is the command-line agent, which is separate from the desktop app.
func toolName(agent string) string {
	if agent == Codex {
		return "Codex"
	}
	return "Claude Code"
}

// codexArchLine is how OpenAI's installer reads the processor type. On some
// PCs Windows PowerShell has no such property and the installer stops, so the
// command below swaps it for an environment variable that is always there. If
// OpenAI changes the line, nothing is replaced and their installer runs as is.
const codexArchLine = "[System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture"

func installCommand(agent string) string {
	if agent == Codex {
		return "(irm https://chatgpt.com/codex/install.ps1).Replace('" + codexArchLine + "', " +
			"'$(if ($env:PROCESSOR_ARCHITECTURE -eq ''ARM64'') {''Arm64''} else {''X64''})') | iex"
	}
	return "irm https://claude.ai/install.ps1 | iex"
}

func loginArgs(agent string) string {
	if agent == Codex {
		return "login"
	}
	return "auth login"
}

// setup returns the PowerShell command for the user to run. It does not run
// installers itself: antivirus tools block unsigned apps that start a
// "download and run" command, and they do it without an error we could show.
func setup(agent, action string) (string, error) {
	if agent != Claude && agent != Codex {
		return "", errors.New("unknown agent")
	}
	switch action {
	case "install":
		return installCommand(agent), nil
	case "login":
		path, err := findAgent(agent)
		if err != nil {
			return "", err
		}
		return "& '" + strings.ReplaceAll(path, "'", "''") + "' " + loginArgs(agent), nil
	case "openLogin":
		path, err := findAgent(agent)
		if err != nil {
			return "", err
		}
		return "", shellOpen(path, loginArgs(agent))
	case "openTerminal":
		return "", shellOpen("powershell.exe", "")
	}
	return "", errors.New("unknown action")
}
