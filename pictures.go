package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
	maxPictureBytes   = 10 << 20
	maxPicturesSent   = 6 // with one message from the user
	maxPicturesInStep = 4 // from one step of an agent
)

// pictures holds the images of this session, from the user and the agents, in
// a folder that is deleted when the app closes.
type pictures struct {
	dir string
	mu  sync.Mutex
	ids map[string]string // id to content type

	uploads *uploads // other files
}

func newPictures() (*pictures, error) {
	// Left over from times when Pairwren or the PC stopped suddenly.
	old, _ := filepath.Glob(filepath.Join(os.TempDir(), "pairwren-pictures-*"))
	older, _ := filepath.Glob(filepath.Join(os.TempDir(), "tandem-pictures-*")) // the old name
	for _, d := range append(old, older...) {
		if info, err := os.Lstat(d); err == nil && info.IsDir() && time.Since(info.ModTime()) > 7*24*time.Hour {
			os.RemoveAll(d)
		}
	}
	dir, err := os.MkdirTemp("", "pairwren-pictures-")
	if err != nil {
		return nil, err
	}
	up, err := newUploads(dir)
	return &pictures{dir: dir, ids: map[string]string{}, uploads: up}, err
}

func (p *pictures) close() { os.RemoveAll(p.dir) }

var pictureTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

// add stores an image and returns its id. The type comes from the content, not
// from what a name claims. SVG is only for showing: the models cannot take it.
func (p *pictures) add(data []byte, svg bool) (string, error) {
	kind := http.DetectContentType(data)
	ext := pictureTypes[kind]
	if ext == "" && svg && bytes.Contains(data[:min(len(data), 4096)], []byte("<svg")) {
		kind, ext = "image/svg+xml", ".svg"
	}
	if ext == "" {
		return "", errors.New("This is not a PNG, JPEG, GIF or WebP picture.")
	}
	if len(data) > maxPictureBytes {
		return "", errors.New("The picture is larger than 10 MB.")
	}
	id := strings.ToLower(rand.Text()) + ext
	if err := os.WriteFile(filepath.Join(p.dir, id), data, 0o600); err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ids[id] = kind
	return id, nil
}

// find returns the file and content type of an id that add gave out.
func (p *pictures) find(id string) (string, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	kind, ok := p.ids[id]
	return filepath.Join(p.dir, id), kind, ok
}

// paths checks the ids a message came with.
func (p *pictures) paths(ids []string) ([]string, error) {
	if len(ids) > maxPicturesSent {
		return nil, fmt.Errorf("You can send up to %d pictures at a time.", maxPicturesSent)
	}
	var out []string
	for _, id := range ids {
		file, kind, ok := p.find(id)
		if !ok || kind == "image/svg+xml" {
			return nil, errors.New("One of the pictures is no longer here. Add it again.")
		}
		out = append(out, file)
	}
	return out, nil
}

// claudeInput is a message with images, in the form Claude Code reads.
func claudeInput(prompt string, files []string) (string, error) {
	type source struct {
		Type  string `json:"type"`
		Media string `json:"media_type"`
		Data  string `json:"data"`
	}
	type block struct {
		Type   string  `json:"type"`
		Text   string  `json:"text,omitempty"`
		Source *source `json:"source,omitempty"`
	}
	content := []block{{Type: "text", Text: prompt}}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		content = append(content, block{Type: "image", Source: &source{"base64", http.DetectContentType(data), base64.StdEncoding.EncodeToString(data)}})
	}
	raw, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	return string(raw) + "\n", err
}

// showing is a request from an agent to show the user something.
type showing struct {
	page bool
	path string
}

var showLine = regexp.MustCompile(`(?m)^[ \t*_>-]*SHOW (PICTURE|PAGE):[ \t*_]*(.+?)[ \t*_]*\r?$\n?`)

func splitShowings(text string) (string, []showing) {
	var out []showing
	for _, m := range showLine.FindAllStringSubmatch(text, -1) {
		if p := strings.Trim(m[2], "`\"'<> "); p != "" {
			out = append(out, showing{m[1] == "PAGE", p})
		}
	}
	if out == nil {
		return text, nil
	}
	return strings.TrimSpace(showLine.ReplaceAllString(text, "")), out
}

// inProject opens a file an agent named. It cannot leave the project folder,
// also not through a link.
func inProject(dir, name string) (*os.File, string, error) {
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return nil, "", err
		}
		name = rel
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(name))
	return f, filepath.ToSlash(filepath.Clean(name)), err
}

// show turns a request into a stored picture. It returns the id and a caption.
func (p *pictures) show(ctx context.Context, dir string, s showing) (string, string, error) {
	f, name, err := inProject(dir, s.path)
	if err != nil {
		return "", s.path, errors.New("the file is not in the project folder")
	}
	defer f.Close()
	var data []byte
	if s.page {
		if ext := strings.ToLower(filepath.Ext(name)); ext != ".html" && ext != ".htm" {
			return "", name, errors.New("it is not an HTML page")
		}
		data, err = photograph(ctx, filepath.Join(dir, filepath.FromSlash(name)))
	} else {
		data, err = io.ReadAll(io.LimitReader(f, maxPictureBytes+1))
	}
	if err != nil {
		return "", name, err
	}
	id, err := p.add(data, !s.page)
	return id, name, err
}

// findBrowser looks for a browser that can take a picture of a page. Edge is
// part of Windows.
func findBrowser() string {
	if runtime.GOOS == "windows" {
		for _, base := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
			for _, app := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
				p := filepath.Join(os.Getenv(base), app)
				if _, err := os.Stat(p); err == nil && filepath.IsAbs(p) {
					return p
				}
			}
		}
		return ""
	}
	for _, name := range []string{os.Getenv("PAIRWREN_CHROMIUM"), "chromium", "google-chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func browserArgs(profile, out, page string) []string {
	return []string{
		"--headless", "--screenshot=" + out, "--window-size=1280,800", "--hide-scrollbars",
		"--user-data-dir=" + profile, "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-gpu",
		// Nobody has looked at this page yet, so it gets no network: a page
		// cannot send anything from the project out.
		"--host-resolver-rules=MAP * ~NOTFOUND", "--proxy-server=127.0.0.1:9", "--proxy-bypass-list=<-loopback>",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-background-networking",
		"--virtual-time-budget=4000", page,
	}
}

// photograph opens a page in a hidden browser and returns a picture of it.
func photograph(ctx context.Context, file string) ([]byte, error) {
	browser := findBrowser()
	if browser == "" {
		return nil, errors.New("Microsoft Edge was not found")
	}
	tmp, err := os.MkdirTemp("", "pairwren-page-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	slashed := filepath.ToSlash(file)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed // C:/x becomes /C:/x
	}
	out := filepath.Join(tmp, "page.png")
	cmd := exec.CommandContext(ctx, browser, browserArgs(filepath.Join(tmp, "profile"), out, (&url.URL{Scheme: "file", Path: slashed}).String())...)
	prepare(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 2 * time.Second
	runErr := cmd.Run()
	data, err := os.ReadFile(out)
	if err != nil {
		if runErr != nil {
			return nil, fmt.Errorf("the browser could not take a picture (%w)", runErr)
		}
		return nil, errors.New("the browser could not take a picture")
	}
	return data, nil
}
